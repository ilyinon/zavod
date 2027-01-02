package publication

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestGitHubActionsEvidence(t *testing.T) {
	for _, tc := range []struct{ scenario, want string }{
		{"success", "passed"}, {"failure", "code_failure"}, {"other_repo", "pending"}, {"other_pr", "pending"}, {"wrong_base", "pending"}, {"old_target", "pending"}, {"unbound", "pending"}, {"old_sha", "error"}, {"duplicate", "ambiguous"}, {"rerun", "pending"}, {"skipped", "pending"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			c, r, db, _ := fixtureClient(t, false)
			r.Profile.GitLab = nil
			r.Profile.GitHub = &contract.GitHub{Repository: "owner/test", TargetBranch: "main", AuthEnv: "AUDIT_GITLAB_TOKEN", RequiredJobs: []string{"unit"}}
			c.HTTP.Transport = fixtureTransport(func(req *http.Request) (*http.Response, error) {
				repo := "owner/test"
				if tc.scenario == "other_repo" {
					repo = "other/test"
				}
				run := map[string]any{"workflow_id": 42, "id": 22, "head_repository": map[string]string{"full_name": repo}, "head_sha": r.CandidateSHA, "head_branch": r.Branch, "event": "pull_request", "status": "completed", "conclusion": "success"}
				pr := map[string]any{"number": r.Publication.MRIID, "head": map[string]string{"sha": r.CandidateSHA, "ref": r.Branch}, "base": map[string]string{"sha": r.Publication.TargetSHA, "ref": "main"}}
				switch tc.scenario {
				case "other_pr":
					pr["number"] = 99
				case "wrong_base":
					pr["base"].(map[string]string)["ref"] = "release"
				case "old_target":
					pr["base"].(map[string]string)["sha"] = "stale"
				}
				if tc.scenario != "unbound" {
					run["pull_requests"] = []any{pr}
				}
				if tc.scenario == "rerun" {
					run["status"] = "queued"
				}
				sha := r.CandidateSHA
				if tc.scenario == "old_sha" {
					sha = r.BaseSHA
				}
				job := map[string]any{"id": 23, "run_id": 22, "name": "unit", "head_sha": sha, "status": "completed", "conclusion": "success"}
				if tc.scenario == "failure" {
					job["conclusion"] = "failure"
					job["steps"] = []map[string]string{{"name": "tests audit-sensitive-token", "conclusion": "failure"}}
				}
				if tc.scenario == "skipped" {
					job["conclusion"] = "skipped"
				}
				jobs := []any{job}
				if tc.scenario == "duplicate" {
					jobs = append(jobs, job)
				}
				var data []byte
				switch req.URL.Path {
				case "/repos/owner/test/actions/runs":
					data, _ = json.Marshal(map[string]any{"total_count": 1, "workflow_runs": []any{run}})
				case "/repos/owner/test/actions/runs/22/jobs":
					data, _ = json.Marshal(map[string]any{"total_count": len(jobs), "jobs": jobs})
				default:
					t.Fatal(req.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})
			ctx := context.Background()
			p := r.Publication
			err := c.actions(ctx, r, p)
			if tc.want == "error" {
				if err == nil {
					t.Fatal("accepted stale job")
				}
				return
			}
			if err != nil || p.Outcome != tc.want {
				t.Fatalf("%+v %v", p, err)
			}
			if tc.scenario == "failure" {
				var failure *contract.Error
				if !errors.As(c.githubFailure(ctx, r, p), &failure) || failure.Code != "ci_failed" {
					t.Fatal(failure)
				}
				_, data, err := db.Artifact(ctx, failure.Details.(string))
				if err != nil || !strings.Contains(string(data), "tests") || strings.Contains(string(data), "audit-sensitive-token") {
					t.Fatal("failure diagnostics", err)
				}
			}
		})
	}
}
