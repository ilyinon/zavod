package run

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"reviewloop/internal/contract"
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
