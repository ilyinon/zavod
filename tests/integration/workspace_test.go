package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/publication"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func profileFile(t *testing.T, p contract.Profile) string {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func newWorkspace(t *testing.T) contract.WorkspaceRequest {
	file := profileFile(t, profile(t))
	return contract.WorkspaceRequest{OperationID: contract.ID(), Key: "WS-1", Task: "Добавить implemented.txt", Parallelism: 2, Components: []contract.Component{
		{Name: "web", Base: "main", Repo: repo(t), Profile: file, Responsibility: "Consumer", Match: []string{"implemented"}, Depends: []string{"api"}},
		{Name: "api", Base: "main", Repo: repo(t), Profile: file, Responsibility: "Producer", Match: []string{"service"}},
		{Name: "other", Base: "main", Repo: repo(t), Profile: file, Responsibility: "Other", Match: []string{"inactive"}},
	}, Checks: contract.WorkspaceChecks{Review: []string{"git", "-C", "api", "log", "-1"}, Contracts: []string{"cmp", "api/implemented.txt", "web/implemented.txt"}, Integration: []string{"test", "-s", "workspace.json"}}}
}
func startWorkspace(t *testing.T, ctx context.Context, in contract.WorkspaceRequest) (*store.Store, string) {
	svc, id := startGroup(t, ctx, in)
	return svc.Store, id
}
func startGroup(t *testing.T, ctx context.Context, in contract.WorkspaceRequest) (*control.Service, string) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := control.New(ctx, db)
	result, err := svc.CreateWorkspace(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := svc.CreateWorkspace(ctx, in)
	if err != nil || duplicate.BatchID != result.BatchID {
		t.Fatal("replay", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); svc.Loop() }()
	t.Cleanup(func() { svc.Shutdown(); <-done; db.Close() })
	return svc, result.BatchID
}
func awaitGroup(t *testing.T, ctx context.Context, db *store.Store, id string, desired string) (contract.Batch, []contract.Run) {
	t.Helper()
	for {
		b, runs, err := db.Workspace(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Workspace.Status == desired {
			return b, runs
		}
		if b.Paused {
			t.Fatalf("paused %s", b.Workspace.Message)
		}
		for _, r := range runs {
			if r.Stop != nil {
				t.Fatalf("%s stopped %s: %+v", r.Member.Name, r.Phase, r.Stop)
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
}
func jiraGroup(t *testing.T) contract.WorkspaceRequest {
	in := newWorkspace(t)
	in.Checks.Review = nil
	in.Checks.ReviewByModel = true
	in.Task = ""
	in.Sources = &contract.Sources{Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "FIX_JIRA"}, Confluence: &contract.Endpoint{Edition: "dc", URL: "https://wiki.example", TokenEnv: "FIX_WIKI"}, Pages: []string{"123"}}
	t.Setenv("FIX_JIRA", "fixture-jira-token")
	t.Setenv("FIX_WIKI", "fixture-wiki-token")
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = jiraReadTransport(func(q *http.Request) (*http.Response, error) {
		var body string
		switch q.URL.Host {
		case "jira.example":
			body = `{"id":"11","key":"WS-1","fields":{"updated":"today","summary":"Update the interface"}}`
		case "wiki.example":
			body = `{"id":"123","title":"Contract","version":{"number":7,"when":"today"},"body":{"storage":{"value":"<p>Добавить implemented.txt</p>"}}}`
		default:
			return nil, fmt.Errorf("unexpected host %s", q.URL.Host)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return in
}
func TestWorkspaceLocal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	db, id := startWorkspace(t, ctx, jiraGroup(t))
	b, r := awaitGroup(t, ctx, db, id, "verified_local")
	if len(r) != 2 || r[0].Member.Name != "api" || !strings.Contains(r[1].Member.Upstream, r[0].CandidateSHA) || len(b.Workspace.Evidence) != 3 {
		t.Fatalf("unexpected plan %+v", b)
	}
	for _, node := range r {
		if len(node.Documents) != 2 || node.Status != "verified_local" || node.Gates["workspace"].Target != b.Workspace.Verified || len(node.AllowedActions) > 0 {
			t.Fatal(node.Status, node.AllowedActions)
		}
	}
}
func TestWorkspaceRejectsContractMismatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	in := newWorkspace(t)
	in.Checks.Contracts = []string{"false"}
	db, id := startWorkspace(t, ctx, in)
	b, r := awaitGroup(t, ctx, db, id, "attention_required")
	if !b.Paused || !strings.Contains(b.Workspace.Message, "contracts") || len(b.Workspace.Evidence) != 2 {
		t.Fatal(b)
	}
	for _, node := range r {
		if node.Status != "workspace_local" || node.Publication != nil {
			t.Fatal("premature release")
		}
	}
}

// Two independent Git HTTP remotes, each with its own pipeline.
type workspaceRemote struct {
	readNote, finalJobs, changedTarget, retriedJob atomic.Bool
	onFinalJobs                                    func()

	duringFinalJobs, emptyNext                                atomic.Bool
	drift, duringCI, afterReady, shortPage, linkPage, regress atomic.Bool
	readyWrites, secondPage                                   atomic.Int32
	deny, draft, denyDraft, merged, closed, comment           atomic.Bool
	restores, writesAfterMerge, pushes                        atomic.Int32
	trustedAt                                                 atomic.Pointer[time.Time]
}

func fixtureProject(t *testing.T, checkout string, state *workspaceRemote) string {
	var readyDiscussion bool
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "project.git")
	for _, cmd := range [][]string{{root, "init", "--bare", remote}, {remote, "config", "http.receivepack", "true"}, {checkout, "push", remote, "main"}} {
		if _, err := workspace.Git(ctx, cmd[0], cmd[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	execPath, err := workspace.Git(ctx, checkout, "--exec-path")
	if err != nil {
		t.Fatal(err)
	}
	gitHandler := &cgi.Handler{Path: filepath.Join(execPath, "git-http-backend"), Dir: root, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=oauth2"}}
	var mu sync.Mutex
	var mr publication.MR
	var recalculating bool
	var origin, commentSHA string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if state.merged.Load() && r.Method != "GET" {
			state.writesAfterMerge.Add(1)
		}
		if strings.HasPrefix(r.URL.Path, "/project.git") {
			if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
				state.pushes.Add(1)
			}
			gitHandler.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		enc := json.NewEncoder(w)
		path := strings.TrimPrefix(r.URL.Path, "/api/v4")
		if mr.Source != "" {
			if sha, err := workspace.Git(ctx, remote, "rev-parse", "refs/heads/"+mr.Source); err == nil {
				mr.SHA = sha
			}
		}
		pipeline := publication.Pipeline{ID: 1, SHA: mr.SHA, Ref: mr.Source, Status: "success", Source: "push"}
		switch {
		case path == "/user":
			fmt.Fprint(w, `{"id":5}`)
		case path == "/projects/42":
			fmt.Fprintf(w, `{"id":42,"http_url_to_repo":"%s/project.git"}`, origin)
		case strings.HasPrefix(path, "/projects/42/repository/branches/"):
			if state.changedTarget.Load() && strings.HasSuffix(path, "/main") {
				fmt.Fprint(w, `{"commit":{"id":"2222222222222222222222222222222222222222"}}`)
				return
			}
			sha, err := workspace.Git(ctx, remote, "rev-parse", "--verify", "refs/heads/"+strings.TrimPrefix(path, "/projects/42/repository/branches/"))
			if err != nil {
				w.WriteHeader(404)
				return
			}
			fmt.Fprintf(w, `{"commit":{"id":"%s"}}`, sha)
		case path == "/projects/42/merge_requests":
			if r.Method == "GET" {
				if mr.IID == 0 {
					fmt.Fprint(w, "[]")
				} else {
					_ = enc.Encode([]publication.MR{mr})
				}
				return
			}
			if err := json.NewDecoder(r.Body).Decode(&mr); err != nil {
				t.Error(err)
			}
			mr.IID = 7
			mr.SourceProjectID = 42
			mr.TargetProjectID = 42
			mr.ProjectID = 42
			mr.Author.ID = 5
			mr.State = "opened"
			mr.URL = origin + "/mr/7"
			mr.SHA, _ = workspace.Git(ctx, remote, "rev-parse", "refs/heads/"+mr.Source)
			mr.Draft = true
			state.draft.Store(true)
			mr.MergeStatus = "draft_status"
			_ = enc.Encode(mr)
		case path == "/projects/42/merge_requests/7":
			if state.drift.Load() {
				if r.Method != "GET" {
					t.Error("write to mismatched head")
				}
				changed := mr
				changed.SHA = strings.Repeat("9", 40)
				_ = enc.Encode(changed)
				return
			}
			if state.closed.Load() {
				if r.Method != "GET" {
					t.Error("write to closed MR")
				}
				closed := mr
				closed.State = "closed"
				_ = enc.Encode(closed)
				return
			}
			if r.Method == "PUT" {
				var info struct{ Title string }
				_ = json.NewDecoder(r.Body).Decode(&info)
				if strings.HasPrefix(info.Title, "Draft:") {
					state.restores.Add(1)
					if state.denyDraft.Load() {
						w.WriteHeader(503)
						return
					}
				}
				if state.deny.Load() && !strings.HasPrefix(info.Title, "Draft:") {
					w.WriteHeader(503)
					return
				}
				mr.Title = info.Title
				mr.Draft = strings.HasPrefix(mr.Title, "Draft:")
				state.draft.Store(mr.Draft)
				if !mr.Draft {
					state.readyWrites.Add(1)
					if state.afterReady.Load() {
						state.comment.Store(true)
					}
				}
				recalculating = !mr.Draft
				mr.MergeStatus = "mergeable"
				if mr.Draft {
					mr.MergeStatus = "draft_status"
				}
			}
			if state.merged.Load() {
				merged := mr
				merged.State = "merged"
				_ = enc.Encode(merged)
				return
			}
			if recalculating && r.Method == "GET" {
				temp := mr
				temp.MergeStatus = "checking"
				_ = enc.Encode(temp)
				recalculating = false
				return
			}
			_ = enc.Encode(mr)
		case path == "/projects/42/merge_requests/7/discussions":
			readyDiscussion = !mr.Draft
			if created := state.trustedAt.Load(); created != nil {
				fmt.Fprintf(w, `[{"id":"api-comment","notes":[{"id":45,"author":{"id":17},"created_at":%q,"body":"fix validation of empty requests"}]}]`, created.UTC().Format(time.RFC3339Nano))
			} else if state.comment.Load() {
				state.readNote.Store(true)
				// Existing comments do not retarget themselves after a push.
				if commentSHA == "" {
					commentSHA = mr.SHA
				}
				request := "fixture_postreview"
				if state.regress.Load() {
					request = "fixture_reintroduce_bad"
				}
				fmt.Fprintf(w, `[{"id":"thread","notes":[{"id":11,"author":{"id":17},"body":"/zavod fix %s %s"}]}]`, commentSHA, request)
			} else {
				fmt.Fprint(w, "[]")
			}
		case path == "/projects/42/merge_requests/7/pipelines":
			if state.duringCI.Load() {
				state.comment.Store(true)
			}
			_ = enc.Encode([]publication.Pipeline{pipeline})
		case path == "/projects/42/pipelines/1":
			_ = enc.Encode(pipeline)
		case path == "/projects/42/pipelines/1/jobs":
			if readyDiscussion && !state.finalJobs.Swap(true) && state.onFinalJobs != nil {
				state.onFinalJobs()
			}
			if state.retriedJob.Load() {
				fmt.Fprint(w, `[{"id":9,"name":"unit","status":"success","pipeline":{"id":1}}]`)
				return
			}
			if readyDiscussion && state.duringFinalJobs.Load() {
				state.comment.Store(true)
			}
			if state.emptyNext.Load() {
				if r.URL.Query().Get("page") == "2" {
					state.secondPage.Add(1)
					fmt.Fprint(w, "[]")
					return
				}
				w.Header().Set("X-Next-Page", "2")
			}
			if state.shortPage.Load() {
				if state.linkPage.Load() {
					w.Header().Set("X-Total-Pages", "2")
				} else {
					w.Header().Set("X-Total", "2")
					w.Header().Set("X-Per-Page", "1")
				}
				if r.URL.Query().Get("page") == "2" {
					state.secondPage.Add(1)
					fmt.Fprint(w, `[{"id":2,"name":"unit","status":"success","pipeline":{"id":1}}]`)
					return
				}
				if state.linkPage.Load() {
					w.Header().Set("Link", "<"+origin+r.URL.Path+"?page=2>; rel=\"next\"")
				} else {
					w.Header().Set("X-Next-Page", "2")
				}
			}
			fmt.Fprint(w, `[{"id":1,"name":"unit","status":"success","pipeline":{"id":1}}]`)
		case path == "/projects/42/pipelines/1/bridges":
			fmt.Fprint(w, "[]")
		default:
			t.Errorf("unexpected %s", path)
			w.WriteHeader(404)
		}
	}))
	origin = server.URL
	t.Cleanup(server.Close)
	return origin
}
func TestWorkspaceReleaseCompensatesPartialReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	t.Setenv("WS_TOKEN", "workspace-test-secret")
	in := newWorkspace(t)
	in.Publish = true
	var servers [2]workspaceRemote
	servers[0].deny.Store(true)
	for i := range 2 {
		p := profile(t)
		p.GitLab = &contract.GitLab{BaseURL: fixtureProject(t, in.Components[i].Repo, &servers[i]), ProjectID: 42, AuthEnv: "WS_TOKEN", TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}}
		in.Components[i].Profile = profileFile(t, p)
	}
	db, id := startWorkspace(t, ctx, in)
	b, r := awaitGroup(t, ctx, db, id, "attention_required")
	if !servers[0].draft.Load() || !servers[1].draft.Load() || !b.Paused || !strings.Contains(b.Workspace.Message, "503") {
		t.Fatalf("not compensated %s", b.Workspace.Message)
	}
	for _, node := range r {
		if node.Status == "delivered" || node.Publication.Ready {
			t.Fatal("premature delivery")
		}
	}
	servers[0].deny.Store(false)
	if _, err := db.ApplyBatch(ctx, id, contract.Action{OperationID: contract.ID(), ExpectedRevision: b.Revision, Action: "resume"}); err != nil {
		t.Fatal(err)
	}
	_, r = awaitGroup(t, ctx, db, id, "delivered")
	for i, node := range r {
		if servers[i].draft.Load() || node.Status != "delivered" || !node.Publication.Ready || node.Publication.ReadyPending {
			t.Fatal(node.Status, node.Publication)
		}
	}
}

func TestWorkspaceBlockingReview(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	in := newWorkspace(t)
	in.Checks.Review = nil
	in.Checks.ReviewByModel = true
	in.Task += " fixture_incompatible"
	db, id := startWorkspace(t, ctx, in)
	b, _ := awaitGroup(t, ctx, db, id, "attention_required")
	if !b.Paused || !strings.Contains(b.Workspace.Message, "review blocked") || len(b.Workspace.Evidence) != 1 {
		t.Fatal(b.Workspace)
	}
	if _, err := db.ApplyBatch(ctx, id, contract.Action{OperationID: contract.ID(), ExpectedRevision: b.Revision, Action: "resume"}); err != nil {
		t.Fatal(err)
	}
	retry, _ := awaitGroup(t, ctx, db, id, "attention_required")
	if !strings.Contains(retry.Workspace.Message, "unchanged commits") || retry.Workspace.Evidence[0] != b.Workspace.Evidence[0] {
		t.Fatal("lost workspace blocker", retry.Workspace)
	}
}
