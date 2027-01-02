package publication

import (
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/workspace"
)

func TestReviewedBase(t *testing.T) {
	ctx := t.Context()
	c, r, db, _ := fixtureClient(t, false)
	work := filepath.Join(db.RunDir(r.ID), "work")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		out, err := workspace.Git(ctx, work, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	commit := func(name string) string {
		git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", name)
		return git("rev-parse", "HEAD")
	}
	git("init", "-b", "main")
	older := commit("older")
	r.BaseSHA = commit("reviewed base")
	git("checkout", "-b", "candidate")
	r.CandidateSHA = commit("candidate")
	git("checkout", "main")
	newer := commit("target advance")

	for _, tc := range []struct {
		name, target           string
		github, refresh, allow bool
	}{
		{"github unchanged", r.BaseSHA, true, false, true},
		{"github unreviewed commits", older, true, false, false},
		{"gitlab unchanged", r.BaseSHA, false, false, true},
		{"strict target moved", newer, false, false, false},
		{"refresh accepts unchanged merge base", newer, false, true, true},
		{"refresh rejects local-only commits", older, false, true, false},
		{"refresh rejects candidate already on target", r.CandidateSHA, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := r
			g := *r.Profile.GitLab
			run.Profile.GitLab = &g
			if tc.refresh {
				g.TargetPolicy = "refresh_mergeability"
			}
			if tc.github {
				run.Profile.GitLab = nil
				run.Profile.GitHub = &contract.GitHub{Repository: "test/project", TargetBranch: "main"}
			}
			if err := c.reviewedBase(ctx, run, tc.target); (err == nil) != tc.allow {
				t.Fatalf("allow=%t, err=%v", tc.allow, err)
			}
		})
	}
}
