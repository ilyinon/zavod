package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

func (e *Engine) MemberVersion(r contract.Run) string {
	return contract.Digest([]any{r.ID, r.CandidateSHA, r.InputVersion, e.environment(r), r.PlanVersion, r.Gates["code"], r.Gates["checks"]})
}
func (e *Engine) WorkspaceVersion(runs []contract.Run) string {
	var versions []string
	for _, r := range runs {
		versions = append(versions, e.MemberVersion(r))
	}
	return contract.Digest(versions)
}

// BindUpstream invalidates approvals when a dependency changes. Keep
// the worktree and outstanding review obligations.
func (e *Engine) BindUpstream(r *contract.Run, patch string) {
	version := contract.Digest([]string{r.InputVersion, patch})
	if r.Status == "workspace_blocked" {
		r.InputVersion = version
	} else {
		invalidatePlan(r, version)
	}
	r.Member.Upstream = patch
	r.Member.Approved = ""
	r.Status = "queued"
}

func (e *Engine) Upstream(ctx context.Context, r contract.Run) (string, error) {
	repo := filepath.Join(e.Store.RunDir(r.ID), "work")
	patch, err := workspace.Git(ctx, repo, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--unified=1", r.BaseSHA, r.CandidateSHA, "--")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s %s\n%.12000s\n", r.Member.Name, r.CandidateSHA, process.Redact(patch, e.secrets(r))), nil
}

// Previously merged components are immutable inputs. Verify the original
// delivery and remote identity, then include them in all joint checks.
func (e *Engine) workspaceReady(ctx context.Context, r contract.Run) error {
	if !r.Member.Merged {
		return e.readiness(ctx, r)
	}
	if r.Publication == nil || !r.Publication.Ready || r.Publication.DeliveredAt == "" || r.Gates["publication"].SHA != r.CandidateSHA {
		return contract.Fail("evidence_stale", "missing merged delivery")
	}
	if err := checkSources(ctx, r); err != nil {
		return err
	}
	mr, err := e.Publication.CheckMerge(ctx, r)
	if err != nil {
		return err
	}
	if mr.State != "merged" {
		return contract.Fail("evidence_stale", "peer no longer merged")
	}
	return workspace.Clean(ctx, filepath.Join(e.Store.RunDir(r.ID), "work"), r.CandidateSHA, r.Branch)
}

// Run the operator's review, contract and integration commands against
// disposable clones, never the author's worktrees. Store evidence per SHA set.
func (e *Engine) VerifyWorkspace(ctx context.Context, b contract.Batch, runs []contract.Run) error {
	w := b.Workspace
	w.Evidence = nil
	root, err := os.MkdirTemp(e.Store.Dir, "joint-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(e.Store.RunDir(runs[0].ID), "workspace-execution")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := process.Settle(ctx, dir); err != nil {
		return err
	}
	var secrets []string
	refs := map[string]map[string]string{}
	for _, r := range runs {
		if err := e.workspaceReady(ctx, r); err != nil {
			return fmt.Errorf("%s: %w", r.Member.Name, err)
		}
		name := r.Member.Name
		secrets = append(secrets, e.secrets(r)...)
		from := filepath.Join(e.Store.RunDir(r.ID), "work")
		if _, err = workspace.Git(ctx, root, "clone", "--no-local", "--no-checkout", "--", from, name); err != nil {
			return err
		}
		if _, err = workspace.Git(ctx, filepath.Join(root, name), "checkout", "--detach", r.CandidateSHA); err != nil {
			return err
		}
		refs[name] = map[string]string{"base": r.BaseSHA, "candidate": r.CandidateSHA}
	}
	raw, _ := json.Marshal(map[string]any{"key": w.Key, "plan": w.Plan, "components": refs})
	if err = os.WriteFile(filepath.Join(root, "workspace.json"), raw, 0600); err != nil {
		return err
	}
	version := e.WorkspaceVersion(runs)
	checks := []struct {
		name string
		argv []string
	}{{"review", w.Checks.Review}, {"contracts", w.Checks.Contracts}, {"integration", w.Checks.Integration}}
	for _, check := range checks {
		current, peers, err := e.Store.Workspace(ctx, b.ID)
		if err != nil {
			return err
		}
		if current.Paused || current.Revision != b.Revision || len(peers) != len(runs) {
			return contract.Fail("revision_conflict", "workspace changed before check")
		}
		for i, r := range peers {
			if r.ID != runs[i].ID || r.Revision != runs[i].Revision {
				return contract.Fail("revision_conflict", "workspace member changed before check")
			}
		}
		if err := checkManifest(root, raw); err != nil {
			return err
		}
		if check.name == "review" && w.Checks.ReviewByModel {
			// An operator clarification, restart or refreshed local checks
			// must not erase a confirmed defect on the same commits.
			key := contract.Digest(refs)
			if previous := w.BlockedSets[key]; previous != "" {
				w.Evidence = append(w.Evidence, previous)
				return fmt.Errorf("workspace review blocked for unchanged commits, artifact %s", previous)
			}
			id, err := e.reviewWorkspace(ctx, root, runs, version, secrets, raw)
			var failure *contract.Error
			if errors.As(err, &failure) && failure.Code == "budget_exhausted" {
				lead := &runs[0]
				stop := &contract.Stop{Category: failure.Code, Message: failure.Message}
				switch detail := failure.Details.(type) {
				case string:
					stop.Budget, stop.JobID = "provider_attempts", detail
				case limitStop:
					stop.Budget = detail.Key
					if lead.Budgets == nil {
						lead.Budgets = map[string]contract.Budget{}
					}
					lead.Budgets[detail.Key] = detail.Value
				}
				lead.Stop = stop
			}
			if _, blocked := err.(*blockedReview); blocked {
				if w.BlockedSets == nil {
					w.BlockedSets = map[string]string{}
				}
				w.BlockedSets[key] = id
			}
			if id != "" {
				w.Evidence = append(w.Evidence, id)
			}
			if err != nil {
				return err
			}
		} else {
			result, runErr := process.Execute(ctx, dir, process.Request{ID: contract.ID(), Dir: root, Argv: check.argv, Env: process.Env(nil), Timeout: 15 * time.Minute, Limit: 1 << 20, Redactions: secrets})
			data, _ := json.Marshal(map[string]any{"set": version, "refs": refs, "argv": check.argv, "result": result})
			a, err := e.Store.File(runs[0].ID, "", "workspace_"+check.name, data, secrets)
			if err != nil {
				return err
			}
			if err = e.Store.Register(ctx, a); err != nil {
				return err
			}
			w.Evidence = append(w.Evidence, a.ID)
			if runErr != nil || result.ExitCode != 0 {
				return fmt.Errorf("%s failed (%d), artifact %s", check.name, result.ExitCode, a.ID)
			}
		}
		if err := cleanWorkspace(ctx, root, runs, check.name, raw); err != nil {
			return err
		}
	}
	for _, r := range runs {
		if err := e.workspaceReady(ctx, r); err != nil {
			return err
		}
	}
	w.Verified = version
	return nil
}

func checkManifest(root string, expected []byte) error {
	path := filepath.Join(root, "workspace.json")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Size() == int64(len(expected)) {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Equal(data, expected) {
			return nil
		}
	}
	return contract.Fail("evidence_stale", "workspace.json changed during verification")
}

func cleanWorkspace(ctx context.Context, root string, runs []contract.Run, check string, manifest []byte) error {
	if err := checkManifest(root, manifest); err != nil {
		return fmt.Errorf("%s: %w", check, err)
	}
	for _, r := range runs {
		path := filepath.Join(root, r.Member.Name)
		if err := workspace.Clean(ctx, path, r.CandidateSHA, ""); err != nil {
			return fmt.Errorf("%s changed %s: %w", check, r.Member.Name, err)
		}
	}
	return nil
}

func (e *Engine) CheckWorkspace(ctx context.Context, b contract.Batch, runs []contract.Run) error {
	if b.Workspace.Verified != e.WorkspaceVersion(runs) || len(b.Workspace.Evidence) != 3 {
		return contract.Fail("evidence_stale", "workspace changed")
	}
	for _, id := range b.Workspace.Evidence {
		a, _, err := e.Store.Artifact(ctx, id)
		if err != nil {
			return err
		}
		if a.RunID != runs[0].ID {
			return contract.Fail("evidence_stale", "incorrect workspace evidence")
		}
	}
	for _, r := range runs {
		if err := e.workspaceReady(ctx, r); err != nil {
			return err
		}
		if r.Member.Merged {
			continue
		}
		if err := checkNoteEvidence(r); err != nil {
			return err
		}
		if err := e.Publication.CheckDraftCI(ctx, r); err != nil {
			return fmt.Errorf("%s: %w", r.Member.Name, err)
		}
	}
	return nil
}

func (e *Engine) FinishWorkspace(ctx context.Context, b contract.Batch, runs []contract.Run) error {
	for _, r := range runs {
		if r.Member.Merged {
			continue
		}
		if err := e.Publication.ConfirmDelivery(ctx, r); err != nil {
			return err
		}
	}
	for i := range runs {
		r := &runs[i]
		if err := e.workspaceReady(ctx, *r); err != nil {
			return err
		}
		if r.Member.Merged {
			r.Status = "delivered"
			continue
		}
		r.Publication.ReadyPending = false
		// DeliveredAt is the feedback boundary for this SHA, not the
		// time when an unrelated peer completed its latest repair.
		if r.Publication.DeliveredAt == "" {
			r.Publication.DeliveredAt = contract.Now()
		}
		data, _ := json.Marshal(r.Publication)
		a, err := e.Store.File(r.ID, "", "delivery_evidence", data, e.secrets(*r))
		if err != nil {
			return err
		}
		if err = e.Store.Register(ctx, a); err != nil {
			return err
		}
		var reviewed string
		if notes := pendingNotes(*r); len(notes) > 0 {
			reviewed = contract.Digest(notes)
		} else if prev := r.Gates["publication"]; prev.SHA == r.CandidateSHA && r.Gates["code"].Target != reviewTarget(*r, false) {
			reviewed = prev.ReviewedNotes
		}
		r.Gates["publication"] = contract.Gate{ReviewedNotes: reviewed, Kind: "publication", SHA: r.CandidateSHA, Target: r.CandidateSHA, Artifacts: []string{a.ID}, ObservedAt: contract.Now()}
		for j := range r.Notes {
			r.Notes[j].Pending = false
		}
		r.Status = "delivered"
	}
	// A peer may have received feedback while the others were being
	// verified. Check all live discussions at the group commit boundary.
	for _, r := range runs {
		if !r.Member.Merged {
			if err := e.Publication.CheckFeedback(ctx, r); err != nil {
				return err
			}
		}
	}
	b.Workspace.Status = "delivered"
	return e.Store.SaveWorkspace(ctx, b, runs)
}
