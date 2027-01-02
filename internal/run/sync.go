package run

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func resetInputs(r *contract.Run, version string) {
	r.Revisions++
	invalidatePlan(r, version)
}

func invalidatePlan(r *contract.Run, version string) {
	r.InputVersion = version
	r.Phase = "plan"
	r.Plan = ""
	r.PlanVersion = ""
	r.PlannerArtifact = ""
	r.AuthorArtifact = ""
	r.CheckRetainedChanges = false
	r.RecheckPlan = false
	r.CheckFailure = ""
	r.CodeRound = 0
	r.PlanRound = 0
	r.CheckCycle = 0
	r.CIDeadline = 0
	r.LastReviewFingerprint = ""
	r.UnchangedReviews = 0
	r.Gates = map[string]contract.Gate{}
	r.DiffStats = nil
	r.Route = "deep"
	if r.Publication != nil {
		r.Publication.Ready = false
	}
	if r.RegressionProof != "" {
		r.Probes = slices.DeleteFunc(r.Probes, func(p contract.Probe) bool { return p.Artifact == r.RegressionProof })
		r.RegressionProof = ""
	}
}

func (e *Engine) refreshInputs(ctx context.Context, r contract.Run) (bool, error) {
	if r.Profile.RefreshSources && len(r.Documents) > 0 {
		if r.Profile.Sources == nil {
			return false, contract.Fail("evidence_stale", "missing source config")
		}
		docs, err := source.Load(ctx, *r.Profile.Sources, r.Key)
		if err != nil {
			return false, err
		}
		return e.refreshDocuments(ctx, r, docs)
	}
	return false, checkSources(ctx, r)
}

func (e *Engine) refreshDocuments(ctx context.Context, r contract.Run, docs []contract.Document) (bool, error) {
	dynamic := r.Profile.Sources != nil && (r.Profile.Sources.Related || r.Profile.Sources.Discover)
	if len(docs) == 0 || len(r.Documents) == 0 || docs[0].URL != r.Documents[0].URL || (!dynamic && len(docs) != len(r.Documents)) {
		return false, contract.Fail("requirements_changed", "document selection changed")
	}
	priorDocs := map[string]contract.Document{}
	for _, d := range r.Documents {
		priorDocs[d.URL] = d
	}
	meta := slices.Clone(docs)
	seen := map[string]bool{}
	for i, d := range docs {
		prev, exists := priorDocs[d.URL]
		if seen[d.URL] || !exists && !dynamic || exists && (d.ID != prev.ID || d.Version < prev.Version) || d.Hash != contract.Hash([]byte(d.Body)) {
			return false, contract.Fail("requirements_changed", "document identity, hash or version mismatch")
		}
		seen[d.URL] = true
		meta[i].Body = ""
	}
	if source.SameContent(meta, r.Documents) {
		return false, nil
	}
	if r.Revisions >= 3 {
		return false, contract.Fail("requirements_changed", "input refresh limit reached")
	}
	ids := slices.Clone(r.InputArtifacts)
	byKind := map[string]int{}
	for i, id := range ids {
		a, _, err := e.Store.Artifact(ctx, id)
		if err != nil {
			return false, err
		}
		byKind[a.Kind] = i
	}
	body := docs[0].Body
	key := "source:" + docs[0].URL
	i, ok := byKind[key]
	if !ok {
		return false, contract.Fail("evidence_stale", "missing issue artifact")
	}
	_, data, err := e.Store.Artifact(ctx, ids[i])
	if err != nil {
		return false, err
	}
	var prior contract.Document
	if json.Unmarshal(data, &prior) != nil || !strings.HasPrefix(r.Task, prior.Body) {
		return false, contract.Fail("evidence_stale", "issue changed outside import")
	}
	body += strings.TrimPrefix(r.Task, prior.Body)
	if len(body) > 1<<20 {
		return false, fmt.Errorf("updated task exceeds 1 MiB")
	}
	replace := func(kind string, data []byte) error {
		i, ok := byKind[kind]
		if !ok && (!dynamic || !strings.HasPrefix(kind, "source:")) {
			return fmt.Errorf("missing frozen input %s", kind)
		}
		if !ok {
			i = len(ids)
			ids = append(ids, "")
		}
		art, err := e.Store.File(r.ID, "", kind, data, nil)
		if err != nil {
			return err
		}
		if err = e.Store.Register(ctx, art); err != nil {
			return err
		}
		ids[i] = art.ID
		return nil
	}
	for _, d := range docs {
		data, _ := json.Marshal(d)
		if err = replace("source:"+d.URL, data); err != nil {
			return false, err
		}
	}
	for url := range priorDocs {
		if !seen[url] {
			i, ok := byKind["source:"+url]
			if !ok {
				return false, fmt.Errorf("missing source snapshot")
			}
			ids[i] = ""
		}
	}

	if err = replace("task", []byte(body)); err != nil {
		return false, err
	}
	return true, e.update(ctx, r, func(cur *contract.Run) error {
		if err := cur.Profile.BindAcceptance(docs[0]); err != nil {
			return err
		}
		cur.Documents = meta
		cur.Task = body
		cur.InputArtifacts = slices.DeleteFunc(ids, func(s string) bool { return s == "" })
		resetInputs(cur, contract.Digest([]any{r.InputVersion, meta}))
		return nil
	})
}

// Build a merge object before touching the worktree. Persist both SHAs before
// fast-forwarding so restart after checkout can finish the same transition.
func (e *Engine) stageSync(ctx context.Context, r contract.Run, target string) error {
	if r.Revisions >= 3 {
		return contract.Fail("evidence_stale", "input refresh limit reached")
	}
	work := filepath.Join(e.Store.RunDir(r.ID), "work")
	if err := workspace.Clean(ctx, work, r.CandidateSHA, r.Branch); err != nil {
		return err
	}
	if _, err := workspace.Git(ctx, work, "merge-base", "--is-ancestor", r.BaseSHA, target); err != nil {
		return contract.Fail("evidence_stale", "target history diverged")
	}
	candidate := target
	if _, err := workspace.Git(ctx, work, "merge-base", "--is-ancestor", r.CandidateSHA, target); err != nil {
		tree, err := workspace.Git(ctx, work, "merge-tree", "--write-tree", r.CandidateSHA, target)
		if err != nil {
			return contract.Fail("sync_conflict", "target merge requires manual resolution")
		}
		message := r.Key + " merge target for revalidation"
		if err = workspace.ValidateMessage(r, message); err != nil {
			return err
		}
		candidate, err = workspace.Git(ctx, work, "-c", "user.name=ReviewLoop", "-c", "user.email=reviewloop@localhost", "-c", "commit.gpgsign=false", "commit-tree", tree, "-p", r.CandidateSHA, "-p", target, "-m", message)
		if err != nil {
			return err
		}
	}
	if err := workspace.ValidateTree(ctx, work, candidate); err != nil {
		return err
	}
	return e.update(ctx, r, func(cur *contract.Run) error {
		cur.Sync = &contract.Sync{Base: target, Candidate: candidate}
		return nil
	})
}
func (e *Engine) finishSync(ctx context.Context, r contract.Run) error {
	work := filepath.Join(e.Store.RunDir(r.ID), "work")
	head, err := workspace.Git(ctx, work, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != r.Sync.Candidate {
		if err := workspace.Clean(ctx, work, r.CandidateSHA, r.Branch); err != nil {
			return err
		}
		if _, err = workspace.Git(ctx, work, "merge", "--ff-only", "--no-edit", r.Sync.Candidate); err != nil {
			return err
		}
	}
	if err := workspace.Clean(ctx, work, r.Sync.Candidate, r.Branch); err != nil {
		return err
	}
	// Revalidate frozen dependencies against the new tree before replanning.
	ids := slices.Clone(r.InputArtifacts)
	for i, id := range ids {
		a, data, err := e.Store.Artifact(ctx, id)
		if err != nil {
			return err
		}
		if a.Kind != "memory" {
			continue
		}
		var facts []store.Fact
		if err = json.Unmarshal(data, &facts); err != nil {
			return err
		}
		next := r
		next.Repo = work
		next.BaseSHA = r.Sync.Base
		filtered := slices.DeleteFunc(facts, func(f store.Fact) bool { return !store.CurrentFact(ctx, next, f) })
		if len(filtered) == len(facts) {
			continue
		}
		encoded, err := json.Marshal(filtered)
		if err != nil {
			return err
		}
		updated, err := e.Store.File(r.ID, "", "memory", encoded, nil)
		if err != nil {
			return err
		}
		if err = e.Store.Register(ctx, updated); err != nil {
			return err
		}
		ids[i] = updated.ID
	}
	return e.update(ctx, r, func(cur *contract.Run) error {
		cur.InputArtifacts = ids
		cur.BaseSHA = r.Sync.Base
		cur.CandidateSHA = r.Sync.Candidate
		cur.Sync = nil
		if cur.Publication != nil {
			cur.Publication.TargetSHA = cur.BaseSHA
		}
		resetInputs(cur, contract.Digest([]string{r.InputVersion, cur.BaseSHA, cur.CandidateSHA}))
		return nil
	})
}
