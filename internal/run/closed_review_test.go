package run

import (
	"testing"

	"reviewloop/internal/contract"
)

func TestWorkspaceClosedNoteEvidence(t *testing.T) {
	r := contract.Run{Member: &contract.Member{Name: "api"}, CandidateSHA: "candidate", InputVersion: "input", Gates: map[string]contract.Gate{},
		Notes: []contract.Note{{ID: 1, Hash: "version1", Pending: true}}}
	r.Gates["code"] = contract.Gate{SHA: r.CandidateSHA, Target: reviewTarget(r, false)}
	r.Gates["publication"] = contract.Gate{SHA: r.CandidateSHA, ReviewedNotes: contract.Digest(pendingNotes(r))}
	r.Notes[0].Pending = false
	if !codeReviewCurrent(r) {
		t.Fatal("closed notes invalidated unchanged review")
	}
	r.Notes = append(r.Notes, contract.Note{ID: 1, Hash: "version2", Pending: true})
	if codeReviewCurrent(r) {
		t.Fatal("accepted edited note without review")
	}
	r.Notes = r.Notes[:1]
	r.InputVersion = "other"
	if codeReviewCurrent(r) {
		t.Fatal("accepted new input without review")
	}
	r.InputVersion = "input"
	r.CandidateSHA = "other"
	if codeReviewCurrent(r) {
		t.Fatal("accepted new candidate without review")
	}
}
