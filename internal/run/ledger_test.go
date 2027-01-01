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
