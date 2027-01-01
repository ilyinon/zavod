package run

import (
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestReviewRolesAndStageTargets(t *testing.T) {
	seen := map[string]bool{}
	for _, role := range contract.Reviewers {
		focus := reviewFocus[role]
		if focus == "" || seen[focus] {
			t.Fatalf("missing or duplicate rubric for %s", role)
		}
		seen[focus] = true
		for _, plan := range []bool{true, false} {
			prompt := reviewPrompt(role, "target-id", plan)
			if !strings.Contains(prompt, focus) || !strings.Contains(prompt, "target-id") || !strings.Contains(prompt, "evidence") {
				t.Fatal(prompt)
			}
		}
	}
	r := contract.Run{CandidateSHA: "first"}
	plan, code := reviewTarget(r, true), reviewTarget(r, false)
	r.CandidateSHA = "second"
	if plan == code || plan != reviewTarget(r, true) || code == reviewTarget(r, false) {
		t.Fatal("invalid review target scope")
	}
}
