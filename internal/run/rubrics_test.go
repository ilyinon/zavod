package run

import (
	"slices"
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/provider"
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
			prompt := skills.Prompt(skills.Select(role, review.Signals{})) + reviewPrompt(role, "target-id", plan)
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

func TestPromptFieldsStayWithinRole(t *testing.T) {
	for _, role := range append(slices.Clone(contract.Roles), "test_generator") {
		instructions := roleInstructions(role)
		if strings.HasPrefix(role, "review_") {
			instructions += reviewPrompt(role, "target", false)
		}
		if role == "adjudicator" {
			instructions += judgePrompt
		}
		props := provider.Schema(role)["properties"].(map[string]any)
		for _, field := range []string{"complete", "blockers", "summary", "incomplete_reasons"} {
			if _, ok := props[field]; !ok && strings.Contains(instructions, field) {
				t.Errorf("%s got %s", role, field)
			}
		}
		if strings.HasPrefix(role, "review_") && (!strings.Contains(instructions, "complete=false") || !strings.Contains(instructions, "regression check in suggested_fix")) {
			t.Fatalf("missing evidence contract: %s", instructions)
		}
		if strings.Contains(instructions, "Read only.") != (role != "author") {
			t.Error(role)
		}
	}
}
