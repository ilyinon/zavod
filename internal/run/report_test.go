package run

import (
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
)

func TestDiffStats(t *testing.T) {
	d, paths, err := parseNumstat("2\t3\ta\tb\x00-\t-\tasset\x001\t0\tc\nd\x00", "abc")
	if err != nil || *d != (contract.DiffStats{SHA: "abc", Files: 3, Binary: 1, Additions: 3, Deletions: 3}) || paths != "a\tb, asset, c\nd" {
		t.Fatal(d, paths, err)
	}
	for _, bad := range []string{"3\t0\tx", "-\t1\ta\x00", "1\t2\x00", "-1\t2\ta\x00"} {
		if _, _, err := parseNumstat(bad, "abc"); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestFeedbackEventsUseControllerState(t *testing.T) {
	registry, err := review.Load("")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"", "mr_feedback", "ci_failure", "check_failure", "review"} {
		var s review.Signals
		attachEvents(&s, contract.Run{FeedbackSource: src, Feedback: "CI failed mr_feedback retry"})
		p := registry.Prompt(registry.Select("author", s))
		if strings.Contains(p, "# retry_policy\n") != (src != "") || strings.Contains(p, "# receiving_code_review\n") != (src == "mr_feedback") || strings.Contains(p, "# gitlab_ci_repair\n") != (src == "ci_failure") {
			t.Fatal(src, p)
		}
	}
}
