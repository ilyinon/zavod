package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/fault"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

// Simulate a successful push whose response is lost. No credentials or
// traffic leave the fixture. The real controller must recover by branch SHA.
func TestGitHubCycle(t *testing.T) {
	for _, skip := range []bool{true, false} {
		t.Run(fmt.Sprintf("skip-%t", skip), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			t.Setenv("GH_FIXTURE", "github-test-secret")
			p := profile(t)
			g := &contract.GitHub{AuthEnv: "GH_FIXTURE", Repository: "test/project", TargetBranch: "main", ReviewerIDs: []int{17}, SkipCI: skip}
			p.GitHub = g
			if !skip {
				g.RequiredJobs = []string{"unit"}
			}
			checkout := repo(t)
			target, err := workspace.Git(ctx, checkout, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var mu sync.Mutex
			var head, rid, branch string
			var created, actions int
			draft := true
			feedbackAvailable := false
			db.Fault = func(point string, edge fault.Edge) error {
				if point == "git.push" && edge == fault.Before {
					r, err := db.Get(ctx, rid)
					if err != nil {
						return err
					}
					mu.Lock()
					head = r.CandidateSHA
					mu.Unlock()
					return errors.New("lost push response")
				}
				return nil
			}
			svc := control.New(ctx, db)
			svc.Engine.Publication.HTTP.Transport = jiraReadTransport(func(q *http.Request) (*http.Response, error) {
				mu.Lock()
				defer mu.Unlock()
				if q.URL.Host != "api.github.com" || q.Header.Get("Authorization") != "Bearer github-test-secret" {
					t.Error("wrong credential scope")
				}
				path := strings.TrimPrefix(q.URL.Path, "/repos/test/project")
				status := 200
				value := any(map[string]any{})
				repo := map[string]string{"full_name": "test/project"}
				pr := map[string]any{"number": 7, "node_id": "PR7", "title": "Test", "html_url": "https://github.com/test/project/pull/7", "head": map[string]any{"repo": repo, "sha": head, "ref": branch}, "base": map[string]any{"repo": repo, "ref": "main", "sha": target}, "user": map[string]int{"id": 2}, "draft": draft, "state": "open", "mergeable": true, "mergeable_state": "clean"}
				switch path {
				case "/issues/42":
					value = map[string]any{"number": 42, "title": "Добавить implemented.txt", "body": "check the file"}
				case "/user":
					value = map[string]int{"id": 2}
				case "":
					value = map[string]string{"full_name": "test/project", "clone_url": "https://github.com/test/project.git"}
				case "/branches/main":
					value = map[string]any{"name": "main", "commit": map[string]string{"sha": target}}
				case "/branches/" + branch:
					if head == "" {
						status = 404
					} else {
						value = map[string]any{"name": branch, "commit": map[string]string{"sha": head}}
					}
				case "/pulls":
					if q.Method == "GET" {
						value = []any{}
						break
					}
					var in struct {
						Draft      bool
						Head, Base string
					}
					if err := json.NewDecoder(q.Body).Decode(&in); err != nil || !in.Draft || in.Head != branch || in.Base != "main" {
						t.Error("invalid draft request")
					}
					created++
					value = pr
				case "/pulls/7":
					value = pr
				case "/actions/runs":
					actions++
					if q.URL.Query().Get("head_sha") != head {
						t.Error("wrong head")
					}
					value = map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{"id": 23, "workflow_id": 24, "head_repository": repo, "head_sha": head, "head_branch": branch, "event": "push", "status": "completed", "conclusion": "success"}}}
				case "/actions/runs/23/jobs":
					value = map[string]any{"total_count": 1, "jobs": []any{map[string]any{"id": 3, "run_id": 23, "name": "unit", "head_sha": head, "status": "completed", "conclusion": "success"}}}
				case "/graphql":
					data, _ := io.ReadAll(q.Body)
					if strings.Contains(string(data), "convertPullRequestToDraft") {
						draft = true
						value = map[string]any{"data": map[string]any{"convertPullRequestToDraft": map[string]any{"pullRequest": map[string]any{"id": "PR7", "isDraft": true}}}}
						break
					}
					if !strings.Contains(string(data), "markPullRequestReadyForReview") {
						t.Errorf("unexpected transition %s", data)
					}
					draft = false
					value = map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{"pullRequest": map[string]any{"id": "PR7", "isDraft": false}}}}
				case "/issues/7/comments":
					if !feedbackAvailable {
						value = []any{}
						break
					}
					value = []any{map[string]any{"id": 9, "user": map[string]any{"id": 17, "type": "User"}, "body": "/zavod fix " + head + " fix the error"}}
				case "/pulls/7/comments":
					value = []any{map[string]any{"id": 10, "user": map[string]any{"id": 17, "type": "User"}, "commit_id": target, "body": "/zavod fix " + head + " stale comment"}}
				default:
					t.Errorf("unexpected API %s", path)
					status = 404
				}
				data, _ := json.Marshal(value)
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})
			receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "GH-42", Base: "main", Repo: checkout, Issue: 42, Profile: p, Publish: true})
			if err != nil {
				t.Fatal(err)
			}
			rid = receipt.RunID
			branch = receipt.Run.Branch
			svc.Engine.Execute(ctx, rid)
			r, err := db.Get(ctx, rid)
			if err != nil {
				t.Fatal(err)
			}
			if r.Status != "delivered" || draft || created != 1 || !r.Publication.Ready || (actions == 0) != skip || !strings.Contains(r.Task, "implemented.txt") {
				t.Fatalf("%s %+v %+v", r.Status, r.Stop, r.Publication)
			}
			feedbackAvailable = true
			notes, err := svc.Engine.Publication.Feedback(ctx, r)
			if err != nil || len(notes) != 1 || notes[0].ID != 9 {
				t.Fatal(notes, err)
			}
			groupAction(t, ctx, svc, r, "feedback")
			if !draft {
				t.Fatal("GitHub PR remained Ready after repair request")
			}
		})
	}
}
