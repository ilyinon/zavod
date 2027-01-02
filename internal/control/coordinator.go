package control

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/publication"
)

// One coordinator per workspace. A separate bounded pool leaves member
// workers free and lets independent groups advance during a slow check.
func (s *Service) workspaceLoop() {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, max(2, s.MaxRuns))
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
			ids, err := s.Store.WorkspaceIDs(s.ctx)
			if err != nil {
				log.Printf("workspace lookup: %v", err)
				continue
			}
			for _, id := range ids {
				s.mu.Lock()
				_, busy := s.joint[id]
				s.mu.Unlock()
				if busy {
					continue
				}
				select {
				case slots <- struct{}{}:
				case <-s.ctx.Done():
					return
				}
				ctx, cancel := context.WithCancel(s.ctx)
				task := active{cancel: cancel, done: make(chan struct{})}
				s.mu.Lock()
				s.joint[id] = task
				s.mu.Unlock()
				wg.Go(func() {
					defer func() {
						cancel()
						s.mu.Lock()
						delete(s.joint, id)
						close(task.done)
						s.mu.Unlock()
						<-slots
					}()
					if err := s.coordinate(ctx, id); err != nil && ctx.Err() == nil {
						log.Printf("workspace %s: %v", id, err)
					}
				})
			}
		}
	}
}

func (s *Service) coordinate(ctx context.Context, id string) error {
	b, runs, err := s.Store.Workspace(ctx, id)
	if err != nil {
		return err
	}
	w := b.Workspace
	if w.Status == "cancelled" || w.Status == "delivered" || w.Status == "verified_local" {
		return nil
	}
	// Recover outstanding intents even while paused.
	if pending, err := s.reconcilePeers(ctx, b, runs); pending {
		return err
	}
	if b.Paused {
		return nil
	}
	if w.Status == "reopening" || w.Status == "releasing" {
		w.Status = "building"
		for i, r := range runs {
			if r.Status == "workspace_local" && !r.Member.Merged && !s.Engine.ChecksCurrent(r) {
				runs[i].Phase = "checks"
				runs[i].Status = "queued"
				runs[i].CheckCycle = 0
				delete(r.Gates, "checks")
				delete(r.Gates, "code")
			}
			if r.Status == "workspace_ci" && !r.Member.Merged {
				runs[i].Status = "queued"
				runs[i].Phase = "await_ci"
			}
		}
		return s.Store.SaveWorkspace(ctx, b, runs)
	}
	// Runs are topologically ordered. A refreshed dependency becomes
	// queued immediately, so its own consumers wait for its new candidate.
	byName := map[string]*contract.Run{}
	for i := range runs {
		byName[runs[i].Member.Name] = &runs[i]
	}
	change, all, ci := false, true, true
	for i, r := range runs {
		if r.Status != "workspace_ci" {
			ci = false
		}
		if r.Status != "workspace_local" && r.Status != "workspace_ci" {
			all = false
		}
		if len(r.Member.Depends) == 0 || r.Member.Merged || (r.Status != "workspace_blocked" && r.Status != "workspace_local" && r.Status != "workspace_ci") {
			continue
		}
		// Avoid repeated Git reads while waiting for other pipelines.
		var versions []string
		for _, dep := range r.Member.Depends {
			prev := byName[dep]
			if prev == nil {
				return contract.Fail("evidence_stale", "unknown workspace dependency")
			}
			if prev.Status != "workspace_local" && prev.Status != "workspace_ci" {
				versions = nil
				break
			}
			versions = append(versions, dep, prev.BaseSHA, prev.CandidateSHA)
		}
		if len(versions) == 0 {
			continue
		}
		version := contract.Digest(versions)
		if r.Member.UpstreamVersion == version {
			continue
		}
		var refs strings.Builder
		for _, dep := range r.Member.Depends {
			prev := byName[dep]
			if refs.Len() >= 48000 {
				fmt.Fprintf(&refs, "%s %s\n", dep, prev.CandidateSHA)
				continue
			}
			patch, err := s.Engine.Upstream(ctx, *prev)
			if err != nil {
				return err
			}
			refs.WriteString(patch)
		}
		// Existing workspaces may have only a patch, without the version.
		change = true
		runs[i].Member.UpstreamVersion = version
		if r.Member.Upstream != refs.String() || r.Status == "workspace_blocked" {
			s.Engine.BindUpstream(&runs[i], refs.String())
			w.Verified = ""
			w.Evidence = nil
		}
	}
	if change {
		return s.Store.SaveWorkspace(ctx, b, runs)
	}
	if !all {
		return nil
	}
	stop := func(cause error) error {
		b.Paused = true
		w.Status = "attention_required"
		w.Message = cause.Error()
		return s.Store.SaveWorkspace(ctx, b, runs)
	}
	if w.Verified != s.Engine.WorkspaceVersion(runs) || !ci {
		if w.Status != "validating" {
			w.Status = "validating"
			w.Message = ""
			w.Verified = ""
			return s.Store.SaveWorkspace(ctx, b, runs)
		}
		if err = s.Engine.VerifyWorkspace(ctx, b, runs); err != nil {
			return stop(err)
		}
		for i := range runs {
			r := &runs[i]
			r.Gates["workspace"] = contract.Gate{Kind: "workspace", SHA: r.CandidateSHA, Target: w.Verified, Artifacts: w.Evidence, ObservedAt: contract.Now()}
			if !r.Publish {
				r.Status = "verified_local"
				continue
			}
			if r.Status == "workspace_local" {
				r.Member.Approved = s.Engine.MemberVersion(*r)
				r.Status = "queued"
				r.Phase = "publish"
			}
		}
		w.Status = "verified_local"
		if runs[0].Publish {
			w.Status = "publishing"
		}
		return s.Store.SaveWorkspace(ctx, b, runs)
	}
	// The group is not locally delivered until every remote readback passes.
	poll, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err = s.Engine.CheckWorkspace(poll, b, runs); err != nil {
		if queueWorkspaceFeedback(err, &b, runs) {
			return s.Store.SaveWorkspace(ctx, b, runs)
		}
		for i := range runs {
			if runs[i].Member.Merged {
				continue
			}
			runs[i].Status = "queued"
			runs[i].Phase = "await_ci"
		}
		return stop(err)
	}
	w.Status = "releasing"
	if err = s.Store.SaveWorkspace(ctx, b, runs); err != nil {
		return err
	}
	b.Revision++
	if err = s.release(poll, b, runs); err == nil {
		return nil
	}
	// If the commit succeeded but its response was lost, leave the delivered
	// set untouched. Otherwise compensate every durable Ready intent.
	fresh, peers, readErr := s.Store.Workspace(ctx, b.ID)
	if readErr != nil {
		return readErr
	}
	if fresh.Workspace.Status == "delivered" {
		return nil
	}
	// The release barrier also blocks queued repairs across a restart.
	// Persist the request before any remote Draft write, even if that
	// write later fails or the original discussion disappears.
	captured := fresh.Workspace.Status == "releasing" && queueWorkspaceFeedback(err, &fresh, peers)
	if captured {
		fresh.Workspace.Status = "releasing"
		if saveErr := s.Store.SaveWorkspace(ctx, fresh, peers); saveErr != nil {
			return saveErr
		}
		fresh, peers, readErr = s.Store.Workspace(ctx, b.ID)
		if readErr != nil {
			return readErr
		}
	}
	_, cleanup := s.reconcilePeers(ctx, fresh, peers)
	fresh, peers, readErr = s.Store.Workspace(ctx, b.ID)
	if readErr != nil {
		return readErr
	}
	if fresh.Workspace.Status == "cancelled" {
		return cleanup
	}
	if cleanup == nil && fresh.Workspace.Status == "releasing" && captured {
		fresh.Workspace.Status = "building"
		return s.Store.SaveWorkspace(ctx, fresh, peers)
	}
	fresh.Workspace.Status = "attention_required"
	fresh.Paused = true
	fresh.Workspace.Message = errors.Join(err, cleanup).Error()
	for i, r := range peers {
		if r.Status == "workspace_ci" && !r.Member.Merged {
			peers[i].Status = "queued"
			peers[i].Phase = "await_ci"
		}
	}
	return s.Store.SaveWorkspace(ctx, fresh, peers)
}

// Only the affected member re-enters implementation. Invalidate the joint
// verdict atomically while preserving every outstanding Draft intent.
func queueWorkspaceFeedback(cause error, b *contract.Batch, runs []contract.Run) bool {
	var late *publication.FeedbackChanged
	if !errors.As(cause, &late) {
		return false
	}
	for i := range runs {
		r := &runs[i]
		if r.ID != late.RunID || r.Status != "workspace_ci" || r.Member.Merged {
			continue
		}
		b.Workspace.Status = "building"
		b.Workspace.Verified = ""
		r.Status, r.Phase, r.NextPoll = "queued", "await_ci", late.RetryAt
		r.Publication.Ready = false
		if len(late.Notes) > 0 {
			publication.ApplyFeedback(r, late.Notes)
		}
		if r.Phase == "implement" {
			r.Member.Approved = ""
		}
		return true
	}
	return false
}

// Each pending intent is durable. Failure on one forge must not prevent
// compensation on another. Only a previously delivered peer may be frozen.
func (s *Service) reconcilePeers(ctx context.Context, b contract.Batch, runs []contract.Run) (bool, error) {
	pending := false
	blocked := map[string]string{}
	var failures []error
	for _, r := range runs {
		if r.Publication == nil || !r.Publication.ReadyPending {
			continue
		}
		pending = true
		if b.Workspace.RecoveryBlocked(r.Member.Name) {
			continue
		}
		if err := s.reconcilePeer(ctx, b, r); err != nil {
			var failure *contract.Error
			if b.Workspace.Recovering() && errors.As(err, &failure) && (failure.Code == "closed_mr" || failure.Code == "merged_target" || failure.Code == "evidence_stale") {
				blocked[r.Member.Name] = failure.Code
				continue
			}
			failures = append(failures, fmt.Errorf("%s: %w", r.Member.Name, err))
		}
	}
	// Other peers may have committed their Draft readbacks. Keep their
	// revisions and park only the peers requiring operator intervention.
	if len(blocked) > 0 {
		fresh, peers, err := s.Store.Workspace(ctx, b.ID)
		if err != nil {
			return true, err
		}
		if fresh.Revision != b.Revision {
			return true, contract.Fail("revision_conflict", "workspace changed during recovery")
		}
		w := fresh.Workspace
		if w.RecoveryBlocks == nil {
			w.RecoveryBlocks = map[string]string{}
		}
		maps.Copy(w.RecoveryBlocks, blocked)
		for i, peer := range peers {
			if blocked[peer.Member.Name] == "merged_target" {
				// The exact MR has merged. There is no Draft to restore, but
				// its unprocessed requests must never be marked as delivered.
				peers[i].Publication.ReadyPending = false
			}
		}
		fresh.Paused = true
		w.Status = "attention_required"
		var messages []string
		for _, name := range slices.Sorted(maps.Keys(w.RecoveryBlocks)) {
			reason := "Проверьте MR и восстановите ожидаемый SHA перед продолжением."
			switch w.RecoveryBlocks[name] {
			case "closed_mr":
				reason = "Откройте закрытый без слияния MR и продолжите Workspace."
			case "merged_target":
				reason = "MR уже слит. Отмените Workspace и перенесите замечание в новую задачу."
			}
			messages = append(messages, name+" — "+reason)
		}
		w.Message = strings.Join(messages, " ")
		if err := s.Store.SaveWorkspace(ctx, fresh, peers); err != nil {
			return true, err
		}
	}
	return pending, errors.Join(failures...)
}

// If a repair target merged during cancellation, finalize the cancellation
// receipt but retain its requests and prevent a resume against that target.
func (s *Service) finishMergedCancellation(ctx context.Context, b contract.Batch, r contract.Run) error {
	fresh, peers, err := s.Store.Workspace(ctx, b.ID)
	if err != nil {
		return err
	}
	if fresh.Workspace.Status != "cancelled" || fresh.Revision != b.Revision {
		return contract.Fail("revision_conflict", "workspace changed during cancellation")
	}
	for i, peer := range peers {
		if peer.ID != r.ID || peer.Revision != r.Revision {
			continue
		}
		if fresh.Workspace.RecoveryBlocks == nil {
			fresh.Workspace.RecoveryBlocks = map[string]string{}
		}
		fresh.Workspace.RecoveryBlocks[r.Member.Name] = "merged_target"
		fresh.Workspace.Message = r.Member.Name + " — MR уже слит. Перенесите замечание в новую задачу."
		peers[i].Publication.ReadyPending = false
		return s.Store.SaveWorkspace(ctx, fresh, peers)
	}
	return contract.Fail("revision_conflict", "workspace member changed during cancellation")
}

func (s *Service) reconcilePeer(ctx context.Context, b contract.Batch, r contract.Run) error {
	// A cancellation may win the race with the first merge readback.
	// Classify the suspended peer without resuming any work.
	suspended := r.Status == "cancelled" && r.Member.Suspended != nil
	if b.Workspace.Recovering() {
		mr, err := s.Engine.Publication.CheckMerge(ctx, r)
		if err != nil {
			return err
		}
		if mr.State == "closed" {
			return contract.Fail("closed_mr", "MR closed without merge")
		}
		if mr.State == "merged" {
			if r.Status != "workspace_local" && !(suspended && r.Member.Suspended.Status == "workspace_local") {
				if suspended {
					return s.finishMergedCancellation(ctx, b, r)
				}
				return contract.Fail("merged_target", "MR merged with pending feedback")
			}
			return s.Store.Update(ctx, r.ID, func(cur *contract.Run) error {
				if cur.Revision != r.Revision || cur.Publication.DeliveredAt == "" {
					return contract.Fail("evidence_stale", "previous delivery changed")
				}
				cur.Member.Merged = true
				if suspended {
					cur.Member.Suspended.Status = "workspace_ci"
				} else {
					cur.Status = "workspace_ci"
				}
				cur.Phase = "verify_delivery"
				cur.Publication.ReadyPending = false
				cur.Publication.Ready = true
				return nil
			})
		}
	}
	return s.Engine.Publication.ReconcileDraft(ctx, r.ID)
}

func (s *Service) release(ctx context.Context, b contract.Batch, runs []contract.Run) error {
	read := func() ([]contract.Run, error) {
		current, peers, err := s.Store.Workspace(ctx, b.ID)
		if err != nil {
			return nil, err
		}
		if current.Paused || current.Revision != b.Revision || s.Engine.WorkspaceVersion(peers) != b.Workspace.Verified {
			return nil, fmt.Errorf("workspace changed during release")
		}
		for _, peer := range peers {
			if peer.Status != "workspace_ci" || peer.Publication == nil {
				return nil, fmt.Errorf("release interrupted")
			}
		}
		return peers, nil
	}
	for i, r := range runs {
		if r.Member.Merged {
			continue
		}
		for first := true; ; first = false {
			peers, err := read()
			if err != nil {
				return err
			}
			cur := peers[i]
			if first && cur.Revision != r.Revision {
				return fmt.Errorf("release interrupted")
			}
			ok, err := s.Engine.Publication.Observe(ctx, cur, true)
			if err != nil {
				return err
			}
			if ok {
				break
			}
			// GitLab can recalculate mergeability asynchronously after Ready.
			// A reverted Draft needs a new gate.
			if !cur.Publication.ReadyPending && cur.Publication.MergeStatus != "checking" {
				return fmt.Errorf("check merge status of %s before resuming", r.Member.Name)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	peers, err := read()
	if err != nil {
		return err
	}
	for _, r := range peers {
		if (!r.Member.Merged && !r.Publication.ReadyPending) || !r.Publication.Ready {
			return fmt.Errorf("incomplete release")
		}
	}
	return s.Engine.FinishWorkspace(ctx, b, peers)
}
