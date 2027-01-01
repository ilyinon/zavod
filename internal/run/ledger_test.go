package run

import (
	"testing"

	"reviewloop/internal/contract"
)

func TestDispositionAndReopening(t *testing.T) {
	r := contract.Run{Phase: "code_review", CandidateSHA: "first", ReviewMode: contract.ReviewStrict}
	f := contract.Finding{ID: "f", Location: "head/foo.go:3", Title: "lost update", Scenario: "concurrent writer"}
	d := contract.Decision{FindingID: "f", Verdict: "confirmed", Severity: "major"}
	if !disposition(&r, f, d, "initial") {
		t.Fatal("not blocked")
	}
	attempted(&r, r.Phase)
	if r.Ledger["f"].Status != "fix_attempted" {
		t.Fatal(r.Ledger)
	}
	if verifyDisposition(r, []byte(`{"decisions":[{"finding_id":"f","verdict":"disproved","refs":[{"path":"base/foo.go"}]}]}`)) == nil {
		t.Fatal("base alone closed finding")
	}
	if verifyDisposition(r, []byte(`{"decisions":[{"finding_id":"f","verdict":"disproved","refs":[{"path":"head/foo.go"}]}]}`)) != nil {
		t.Fatal("current ref rejected")
	}
	r.CandidateSHA = "second"
	d.Verdict = "disproved"
	if disposition(&r, f, d, "judge") || r.Ledger["f"].Status != "verified_fixed" {
		t.Fatal(r.Ledger)
	}
	r.CandidateSHA = "third"
	d.Verdict = "confirmed"
	f.ID = "g"
	d.FindingID = "g"
	if !disposition(&r, f, d, "reopened") || r.Reopened != 1 {
		t.Fatal(r.Ledger, r.Reopened)
	}
}

func TestEachPendingNoteNeedsCurrentCodeEvidence(t *testing.T) {
	r := contract.Run{Phase: "code_review", ReviewMode: contract.ReviewStandard, CandidateSHA: "head", Notes: []contract.Note{
		{ID: 7, Hash: "a", Pending: true}, {ID: 8, Hash: "b", Pending: true}, {ID: 9, Suggestion: true},
	}, Gates: map[string]contract.Gate{"code": {SHA: "head", Artifacts: []string{"judge"}}}}
	claims := pending(r, r.Phase)
	if len(claims) != 2 {
		t.Fatal(claims)
	}
	if verifyDisposition(r, []byte(`{"decisions":[{"finding_id":"mr-note-7-a","verdict":"disproved","refs":[{"path":"artifacts/task.md"}]}]}`)) == nil {
		t.Fatal("task-only evidence accepted")
	}
	for i, f := range claims {
		if checkNoteEvidence(r) == nil {
			t.Fatalf("missing decision %d accepted", i)
		}
		if !disposition(&r, f, contract.Decision{FindingID: f.ID, Verdict: "minor", Severity: "minor"}, "judge") {
			t.Fatal("unmet request dismissed in standard mode")
		}
		if disposition(&r, f, contract.Decision{FindingID: f.ID, Verdict: "disproved", Refs: []contract.Ref{{Path: "head/foo.go", Line: 1}}}, "judge") {
			t.Fatal("verified request still blocking")
		}
	}
	if err := checkNoteEvidence(r); err != nil {
		t.Fatal(err)
	}
	r.CandidateSHA = "new"
	if checkNoteEvidence(r) == nil || len(pending(r, r.Phase)) != 2 {
		t.Fatal("reused evidence on another commit")
	}
}
