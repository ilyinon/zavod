package publication

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestGitHubActionsEvidence(t *testing.T) {
	for _, tc := range []struct{ scenario, want string }{
		{"waiting", "pending"}, {"arrived", "ambiguous"}, {"pinned", "passed"}, {"missing_scope", "pending"},
		{"partial_runs", "pending"}, {"partial_jobs", "pending"},
		{"workflow_cancelled", "cancelled"}, {"workflow_failed", "workflow_failed"}, {"success", "passed"}, {"failure", "code_failure"}, {"other_repo", "pending"}, {"other_pr", "pending"}, {"wrong_base", "pending"}, {"old_target", "pending"}, {"unbound", "pending"},
		{"old_sha", "error"}, {"duplicate", "ambiguous"}, {"rerun", "pending"}, {"skipped", "pending"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			c, r, db, _ := fixtureClient(t, false)
			r.Profile.GitLab = nil
			r.Profile.GitHub = &contract.GitHub{Repository: "owner/test", TargetBranch: "main", AuthEnv: "AUDIT_GITLAB_TOKEN", RequiredJobs: []string{"unit"}}
			if tc.scenario == "pinned" {
				r.Profile.GitHub.WorkflowIDs = map[string]int{"unit": 42}
			}
			if tc.scenario == "missing_scope" {
				r.Profile.GitHub.WorkflowIDs = map[string]int{"unit": 43}
			}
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
				if tc.scenario == "workflow_cancelled" {
					run["conclusion"] = "cancelled"
				}
				if tc.scenario == "workflow_failed" {
					run["conclusion"] = "failure"
					lint := maps.Clone(job)
					lint["id"], lint["name"], lint["conclusion"] = 24, "lint", "failure"
					jobs = append(jobs, lint)
				}
				if tc.scenario == "duplicate" {
					copyJob := maps.Clone(job)
					copyJob["id"] = 24
					jobs = append(jobs, copyJob)
				}
				var data []byte
				switch req.URL.Path {
				case "/repos/owner/test/actions/runs":
					runs := []any{run}
					switch tc.scenario {
					case "waiting", "arrived", "pinned":
						other := maps.Clone(run)
						other["workflow_id"], other["id"], other["status"], other["conclusion"] = 43, 25, "queued", nil
						runs = append(runs, other)
					}
					total := len(runs)
					if tc.scenario == "partial_runs" {
						total++
					}
					data, _ = json.Marshal(map[string]any{"total_count": total, "workflow_runs": runs})
				case "/repos/owner/test/actions/runs/25/jobs":
					jobs = []any{}
					if tc.scenario == "arrived" {
						job["run_id"], job["id"], job["status"], job["conclusion"] = 25, 26, "queued", nil
						jobs = []any{job}
					}
					data, _ = json.Marshal(map[string]any{"total_count": len(jobs), "jobs": jobs})
				case "/repos/owner/test/actions/runs/22/jobs":
					total := len(jobs)
					if tc.scenario == "partial_jobs" {
						total++
					}
					data, _ = json.Marshal(map[string]any{"total_count": total, "jobs": jobs})
				default:
					t.Fatal(req.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})
			ctx := context.Background()
			p := r.Publication
			err := c.actions(ctx, r, p)
			if tc.scenario == "workflow_failed" && (p.Status != "failed" || p.Jobs["unit"] != "success") {
				t.Fatal(p.Status, p.Jobs)
			}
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
