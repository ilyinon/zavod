package run

import (
	"encoding/json"
	"fmt"
	"strings"

	"reviewloop/internal/contract"
)

func pending(r contract.Run, stage string) []contract.Finding {
	var out []contract.Finding
	for _, v := range r.Ledger {
		if v.Stage == stage && v.Pending() {
			out = append(out, v.Finding)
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
		if !ok || !item.Pending() || d.Verdict != "disproved" {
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
	block := r.ReviewMode.Blocks(f, d)
	if old && v.Pending() && d.Verdict != "disproved" {
		block = true
	}
	if !old && !block && d.Verdict != "minor" {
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
