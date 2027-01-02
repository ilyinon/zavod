package control

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"reviewloop/internal/contract"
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
			if r.Status == "workspace_ci" && !r.Member.Merged {
				runs[i].Status = "queued"
				runs[i].Phase = "await_ci"
			}
		}
		return s.Store.SaveWorkspace(ctx, b, runs)
	}
	byName := map[string]contract.Run{}
	for _, r := range runs {
		byName[r.Member.Name] = r
	}
	change, all, ci := false, true, true
	for i, r := range runs {
		if r.Status != "workspace_ci" {
			ci = false
		}
		if r.Status != "workspace_local" && r.Status != "workspace_ci" {
			all = false
		}
		if r.Status != "workspace_blocked" {
			continue
		}
		var refs strings.Builder
		ready := true
		for _, dep := range r.Member.Depends {
			prev := byName[dep]
			if prev.Status != "workspace_local" {
				ready = false
				break
			}
			patch, err := s.Engine.Upstream(ctx, prev)
			if err != nil {
				return err
			}
			if refs.Len() < 48000 {
				refs.WriteString(patch)
			}
		}
		if ready {
			runs[i].Member.Upstream = refs.String()
			runs[i].InputVersion = contract.Digest([]string{r.InputVersion, refs.String()})
			runs[i].Status = "queued"
			change = true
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
	_, cleanup := s.reconcilePeers(ctx, fresh, peers)
	fresh, peers, readErr = s.Store.Workspace(ctx, b.ID)
	if readErr != nil {
		return readErr
	}
	if fresh.Workspace.Status == "cancelled" {
		return cleanup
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

// Each pending intent is durable. Failure on one forge must not prevent
// compensation on another. Only a previously delivered peer may be frozen.
func (s *Service) reconcilePeers(ctx context.Context, b contract.Batch, runs []contract.Run) (bool, error) {
	pending := false
	var failures []error
	for _, r := range runs {
		if r.Publication == nil || !r.Publication.ReadyPending {
			continue
		}
		pending = true
		if err := s.reconcilePeer(ctx, b, r); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", r.Member.Name, err))
		}
	}
	return pending, errors.Join(failures...)
}

func (s *Service) reconcilePeer(ctx context.Context, b contract.Batch, r contract.Run) error {
	if b.Workspace.Status == "reopening" && r.Status == "workspace_local" {
		mr, err := s.Engine.Publication.CheckMerge(ctx, r)
		if err != nil {
			return err
		}
		if mr.State == "merged" {
			return s.Store.Update(ctx, r.ID, func(cur *contract.Run) error {
				if cur.Revision != r.Revision || cur.Publication.DeliveredAt == "" {
					return contract.Fail("evidence_stale", "previous delivery changed")
				}
				cur.Member.Merged = true
				cur.Status = "workspace_ci"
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
