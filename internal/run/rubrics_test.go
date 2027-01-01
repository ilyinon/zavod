package run

import (
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
)

func TestReviewRolesAndStageTargets(t *testing.T) {
	skills, err := review.Load("")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, role := range contract.Reviewers {
		focus := skills[role]
		if focus == "" || seen[focus] {
			t.Fatalf("missing or duplicate rubric for %s", role)
		}
		seen[focus] = true
		for _, plan := range []bool{true, false} {
			prompt := skills.Prompt(role, "") + reviewPrompt(role, "target-id", plan)
			if !strings.Contains(prompt, focus) || !strings.Contains(prompt, "target-id") || !strings.Contains(prompt, "evidence") {
				t.Fatal(prompt)
			}
		}
	}
	r := contract.Run{CandidateSHA: "first"}
	plan, code := reviewTarget(r, true), reviewTarget(r, false)
	r.CandidateSHA = "second"
	if plan == code || plan == reviewTarget(r, true) || code == reviewTarget(r, false) {
		t.Fatal("invalid review target scope")
	}
}

func TestUnverifiedReproductionRejected(t *testing.T) {
	ps := probeSet{}
	if ps.validate([]byte(`{"decisions":[{"finding_id":"bad","evidence_level":"reproduced"}]}`)) == nil {
		t.Fatal("accepted reproduction without a failed test")
	}
}
