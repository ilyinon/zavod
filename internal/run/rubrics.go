package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
	"reviewloop/internal/workspace"
)

const referenceRules = "Use refs with path (head/..., base/..., artifacts/plan.md, artifacts/task.md or artifacts/diff.patch), a 1-based nonblank line and symbol (an exact Go identifier on that line or an empty string)."
const reviewEvidence = `Cover each listed category once in checks. Give a specific reason and refs even for not_applicable. If evidence is missing, use insufficient_evidence. Set complete=false and list incomplete_reasons for gaps or no applicable checks. Otherwise set complete=true and leave incomplete_reasons empty.
For each failed check provide a finding with the same check name and location exactly path:line from its refs. Explain the reachable scenario, impact, evidence, origin and scope_reason. Include a regression check in suggested_fix. Use major for material failures and minor for limited impact. Return empty findings if none fail. ` + referenceRules
const reviewPlan = "Review the plan against requirements and existing code. Do not flag pending implementation."
const reviewCode = "Review the code. Compare the diff and check results with the task, plan and base behavior."
const judgePrompt = `Return one decision per finding_id. Pair confirmed with major and minor with minor. Explain counterargument and evidence. Cite contrary evidence for disproved and a base/ reference for preexisting_unrelated. Use reproduced only for a controller-confirmed failing assertion on head for this finding. ` + referenceRules + "\nFindings and probes:\n"

func roleInstructions(role string) string {
	if role == "workspace_reviewer" {
		return "Read only. Read workspace.json and inspect each component directory. Use only read, search and list operations. With a Codex shell use only cat, sed, rg or ls. Never modify files, build or run tests."
	}
	if role == "author" {
		return "Edit only the assigned work tree. The controller commits changes and runs required checks. Report unavailable checks in summary. Reserve blockers for decisions that require user input."
	}
	return "Read only. Inspect head/ (candidate), base/ (original) and artifacts/ (task, plan, diff). Use only read, search and list operations. With a Codex shell use only read-only cat, sed, rg or ls. Do not edit, build, run tests or cause side effects."
}

func reviewPrompt(role, target string, plan bool) string {
	stage := reviewCode
	if plan {
		stage = reviewPlan
	}
	return fmt.Sprintf("%s Target version %s.\nCategories %v.\n%s", stage, target, review.Categories[role], reviewEvidence)
}
func pendingNotes(r contract.Run) []contract.Note {
	var pending []contract.Note
	for _, n := range r.Notes {
		if n.Pending {
			pending = append(pending, n)
		}
	}
	return pending
}

func reviewTarget(r contract.Run, plan bool) string {
	var digest string
	if notes := pendingNotes(r); len(notes) > 0 {
		digest = contract.Digest(notes)
	}
	return reviewTargetWithNotes(r, plan, digest)
}

// Closing verified notes changes the pending list, not what was reviewed.
// Only use the recorded digest to verify the same delivered code gate.
func codeReviewCurrent(r contract.Run) bool {
	gate := r.Gates["code"]
	if gate.Target == reviewTarget(r, false) {
		return true
	}
	prior := r.Gates["publication"]
	return r.Member != nil && prior.SHA == r.CandidateSHA && prior.ReviewedNotes != "" &&
		len(pendingNotes(r)) == 0 && gate.Target == reviewTargetWithNotes(r, false, prior.ReviewedNotes)
}

func reviewTargetWithNotes(r contract.Run, plan bool, digest string) string {
	parts := []string{r.InputVersion, r.PlanVersion, r.BaseSHA, r.CandidateSHA, contract.Digest(r.Profile.Models), "review-v6", r.Profile.Route, r.Route, judgePrompt}
	if !plan {
		parts = append(parts, r.Gates["checks"].Target)
		if digest != "" {
			parts = append(parts, digest)
		}
	}
	for _, role := range contract.Reviewers {
		parts = append(parts, role, reviewPrompt(role, "", plan))
	}
	return contract.Digest(parts)
}

type jobPolicy struct {
	jointRoot     string
	checkSnapshot func() error
	redactions    []string
	signals       review.Signals
	validate      func([]byte) error
}

func (e *Engine) changedPaths(ctx context.Context, r contract.Run) ([]string, error) {
	if r.BaseSHA == r.CandidateSHA {
		return nil, nil
	}
	changed, err := workspace.Git(ctx, filepath.Join(e.Store.RunDir(r.ID), "work"), "diff", "--name-only", "--no-renames", "-z", r.BaseSHA, r.CandidateSHA, "--")
	if err != nil || changed == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(changed, "\x00"), "\x00"), nil
}

func (e *Engine) reviewContext(ctx context.Context, r contract.Run, plan bool) (string, review.Context, error) {
	dir := e.Store.RunDir(r.ID)
	paths, err := e.changedPaths(ctx, r)
	if err != nil {
		return "", review.Context{}, err
	}
	root, err := workspace.Snapshot(ctx, dir, r, "validation-"+contract.ID())
	if err != nil {
		return "", review.Context{}, err
	}
	key := contract.Digest([]string{r.Repo, r.BaseSHA, r.CandidateSHA})
	e.indexMu.Lock()
	c, cached := e.indices[key]
	e.indexMu.Unlock()
	if plan || !cached {
		c, err = review.Build(root, paths, plan)
		if !plan && err == nil {
			e.indexMu.Lock()
			if e.indices == nil || len(e.indices) >= 8 {
				e.indices = map[string]review.Context{}
			}
			e.indices[key] = c
			e.indexMu.Unlock()
		}
	}
	if err == nil && plan {
		c.Signals, err = review.Preflight(filepath.Join(root, "head"), fileHints(r), paths)
	}
	if err != nil {
		os.RemoveAll(root)
		return "", c, err
	}
	return root, c, nil
}

// EvaluateCandidate runs one real check/review round on a disposable fixture.
// It never enters implementation, repair or publication.
func (e *Engine) EvaluateCandidate(ctx context.Context, r contract.Run) error {
	if r.Publish || r.Phase != "checks" || r.CheckFailure != "" {
		return fmt.Errorf("invalid evaluation state")
	}
	if err := e.checks(ctx, r); err != nil {
		return err
	}
	checked, err := e.Store.Get(ctx, r.ID)
	if err != nil {
		return err
	}
	if checked.Phase != "code_review" {
		return fmt.Errorf("evaluation check failed: %s", checked.CheckFailure)
	}
	return e.reviews(ctx, checked, false)
}
