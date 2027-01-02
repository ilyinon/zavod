package run

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/workspace"
)

// A note version is a separate claim that the requested change is
// missing. Recheck it on every candidate until delivery, even after an
// earlier candidate satisfied it.
func noteID(n contract.Note) string {
	return fmt.Sprintf("mr-note-%d-%s", n.ID, n.Hash)
}

func checkNoteEvidence(r contract.Run) error {
	for _, n := range r.Notes {
		if !n.Pending {
			continue
		}
		id := noteID(n)
		v := r.Ledger[id]
		if v.LastTarget != r.CandidateSHA || v.Status != "verified_fixed" || v.Decision.FindingID != id || v.Decision.Verdict != "disproved" || v.Evidence == "" || !slices.Contains(r.Gates["code"].Artifacts, v.Evidence) {
			return contract.Fail("evidence_stale", fmt.Sprintf("Missing current decision on MR note %d", n.ID))
		}
	}
	return nil
}

func pending(r contract.Run, stage string) []contract.Finding {
	var out []contract.Finding
	for _, v := range r.Ledger {
		if v.Stage == stage && v.Pending() && v.Finding.Reviewer != "mr_feedback" {
			out = append(out, v.Finding)
		}
	}
	if stage == "code_review" {
		for _, n := range pendingNotes(r) {
			location := fmt.Sprintf("MR !%d note %d", n.MR, n.ID)
			if n.Path != "" && n.Line > 0 {
				location = fmt.Sprintf("%s:%d", n.Path, n.Line)
			}
			out = append(out, contract.Finding{
				ID: noteID(n), Reviewer: "mr_feedback", Severity: "major",
				Title:    fmt.Sprintf("MR note %d remains unaddressed", n.ID),
				Scenario: fmt.Sprintf("Verify the request in the pending MR data for note %d against the current candidate.", n.ID),
				Location: location,
			})
		}
	}
	return out
}

func attempted(r *contract.Run, stage string) {
	for id, v := range r.Ledger {
		if v.Stage == stage && v.Pending() {
			v.Status = "fix_attempted"
			r.Ledger[id] = v
		}
	}
}

// A clean new reviewer report is not a disposition for an earlier finding.
func verifyDisposition(r contract.Run, data []byte) error {
	var report struct {
		Decisions []contract.Decision `json:"decisions"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return err
	}
	for _, d := range report.Decisions {
		item, ok := r.Ledger[d.FindingID]
		if d.Verdict != "disproved" || (!strings.HasPrefix(d.FindingID, "mr-note-") && (!ok || !item.Pending())) {
			continue
		}
		relevant := false
		for _, ref := range d.Refs {
			if strings.HasPrefix(ref.Path, "head/") || ref.Path == "artifacts/diff.patch" || (item.Stage == "plan_review" && ref.Path == "artifacts/plan.md") {
				relevant = true
			}
		}
		if !relevant {
			return fmt.Errorf("reference the current implementation or plan for %s", d.FindingID)
		}
	}
	return nil
}

func disposition(r *contract.Run, f contract.Finding, d contract.Decision, proof string) bool {
	v, old := r.Ledger[f.ID]
	target := r.CandidateSHA
	if r.Phase == "plan_review" {
		target = r.PlanVersion
	}
	block := d.Verdict == "unresolved" || r.ReviewMode.Blocks(f, d)
	note := f.Reviewer == "mr_feedback"
	if (note || old && v.Pending()) && d.Verdict != "disproved" {
		block = true
	}
	if !note && !old && !block && d.Verdict != "minor" {
		return false
	}
	if r.Ledger == nil {
		r.Ledger = map[string]contract.Resolution{}
	}
	if !old {
		for _, previous := range r.Ledger {
			if previous.Stage == r.Phase && previous.Status == "verified_fixed" && previous.LastTarget != target && previous.Finding.Location == f.Location && previous.Finding.Title == f.Title && previous.Finding.Scenario == f.Scenario && block {
				r.Reopened++
				break
			}
		}
		v = contract.Resolution{Finding: f, Stage: r.Phase, FirstTarget: target}
	}
	v.Decision = d
	v.LastTarget = target
	v.Evidence = proof
	switch {
	case block:
		v.Status = "open"
	case note:
		v.Status = "verified_fixed"
	case d.Verdict == "minor":
		v.Status = "accepted_risk"
	case v.FirstTarget == target:
		v.Status = "disproved"
	default:
		v.Status = "verified_fixed"
	}
	r.Ledger[f.ID] = v
	return block
}

// A later commit can restore a defective tree even if the reviewer does
// not report it again. For MR feedback the bad head predates the first
// adjudication, so use the SHA on the request, not the first repair SHA.
func (e *Engine) revertedFixes(ctx context.Context, r contract.Run) ([]string, error) {
	var ids []string
	dir := filepath.Join(e.Store.RunDir(r.ID), "work")
	// A batch of findings often shares the same bad and repaired commits.
	cache := map[[2]string]map[string]bool{}
	changes := func(from, to string) (map[string]bool, error) {
		key := [2]string{from, to}
		if paths := cache[key]; paths != nil {
			return paths, nil
		}
		paths, err := changedFiles(ctx, dir, from, to)
		if err == nil {
			cache[key] = paths
		}
		return paths, err
	}
	for id, v := range r.Ledger {
		if v.Stage != "code_review" || v.LastTarget == r.CandidateSHA || !(v.Status == "verified_fixed" || v.Pending() && v.Decision.Verdict == "disproved") {
			continue
		}
		original := v.FirstTarget
		location := ""
		if n := strings.LastIndexByte(v.Finding.Location, ':'); n > 0 {
			path := v.Finding.Location[:n]
			if strings.HasPrefix(path, "head/") || strings.HasPrefix(path, "base/") {
				location = path[5:]
			}
		}
		if v.Finding.Reviewer == "mr_feedback" {
			for _, note := range r.Notes {
				if noteID(note) == id {
					original, location = note.SHA, note.Path
					break
				}
			}
		}
		if original == "" || original == v.LastTarget {
			continue
		}
		// Compare the original defect with the verified fix and with
		// today's candidate. Unrelated edits must not mask a reversion.
		fixed, err := changes(original, v.LastTarget)
		if err != nil {
			return nil, err
		}
		current, err := changes(original, r.CandidateSHA)
		if err != nil {
			return nil, err
		}
		if fixReverted(location, v.Decision.Refs, fixed, current) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// --no-renames gives exactly one status/path pair per entry. NUL
// delimiters preserve tabs, whitespace and non-ASCII file names.
func changedFiles(ctx context.Context, dir, from, to string) (map[string]bool, error) {
	out, err := workspace.Git(ctx, dir, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-status", "-z", from, to, "--")
	if err != nil {
		return nil, err
	}
	paths := map[string]bool{}
	for out != "" {
		_, rest, ok := strings.Cut(out, "\x00")
		path, next, end := strings.Cut(rest, "\x00")
		if !ok || !end || path == "" {
			return nil, contract.Fail("evidence_stale", "Incomplete Git change list")
		}
		paths[path] = true
		out = next
	}
	return paths, nil
}

func fixReverted(location string, refs []contract.Ref, fixed, current map[string]bool) bool {
	if fixed[location] {
		return !current[location]
	}
	cited := false
	for _, ref := range refs {
		path, ok := strings.CutPrefix(ref.Path, "head/")
		if ok && fixed[path] {
			cited = true
			if current[path] {
				return false
			}
		}
	}
	if cited {
		return true
	}
	// A diff-only decision may refer to a fix in a different file.
	for path := range fixed {
		if current[path] {
			return false
		}
	}
	return len(fixed) > 0 || len(current) == 0
}

// Keep the previous evidence until a new disposition is committed. Only
// one automatic repair is allowed on a repeatedly restored snapshot.
func (e *Engine) reopenFixes(ctx context.Context, r contract.Run, ids []string) error {
	return e.update(ctx, r, func(cur *contract.Run) error {
		if cur.Phase != "code_review" || cur.CandidateSHA != r.CandidateSHA {
			return context.Canceled
		}
		var findings []contract.Finding
		retry := false
		for _, id := range ids {
			v := cur.Ledger[id]
			if !v.Pending() {
				cur.Reopened++
				retry = true
			}
			v.Status = "open"
			cur.Ledger[id] = v
			findings = append(findings, v.Finding)
			for i, n := range cur.Notes {
				if noteID(n) == id {
					cur.Notes[i].Pending = true
				}
			}
		}
		delete(cur.Gates, "code")
		cur.Phase = "implement"
		cur.CodeRound = 0
		data, err := json.Marshal(findings)
		if err != nil {
			return err
		}
		cur.FeedbackSource = "review"
		cur.Feedback = "Previously fixed defects returned. Restore the fixes and cover them with tests.\n" + string(data)
		if !retry {
			cur.Status = "attention_required"
			cur.Stop = &contract.Stop{Category: "clarification_required", Message: "Повторная попытка вернула прежний дефект. Проверьте исправление и уточните задачу."}
		}
		return nil
	})
}
