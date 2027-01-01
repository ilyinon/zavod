package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/publication"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func TestAC05GitLabReadbackAfterLostMRResponse(t *testing.T) {
	for _, tc := range []string{"missing_job", "closed", "deleted", "stale_list", "open"} {
		t.Run(tc, func(t *testing.T) { testRepublish(t, tc) })
	}
}

func testRepublish(t *testing.T, tc string) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	source := repo(t)
	remoteRoot := t.TempDir()
	remote := filepath.Join(remoteRoot, "project.git")
	if _, err := workspace.Git(ctx, remoteRoot, "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Git(ctx, remote, "config", "http.receivepack", "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Git(ctx, source, "push", remote, "main"); err != nil {
		t.Fatal(err)
	}
	execPath, err := workspace.Git(ctx, source, "--exec-path")
	if err != nil {
		t.Fatal(err)
	}
	gitHandler := &cgi.Handler{Path: filepath.Join(execPath, "git-http-backend"), Dir: remoteRoot, Env: []string{"GIT_PROJECT_ROOT=" + remoteRoot, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=oauth2"}}
	var mu sync.Mutex
	var mr *publication.MR
	created := 0
	missingJob := false
	repairing := false
	var origin string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/git/") {
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/git")
			gitHandler.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("PRIVATE-TOKEN") != "gitlab-fixture-secret" {
			t.Error("GitLab credential scope")
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v4")
		switch {
		case path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]int{"id": 7})
		case path == "/projects/42":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "http_url_to_repo": origin + "/git/project.git"})
		case strings.HasPrefix(path, "/projects/42/repository/branches/"):
			branch := strings.TrimPrefix(path, "/projects/42/repository/branches/")
			sha, err := workspace.Git(r.Context(), remote, "rev-parse", "--verify", "refs/heads/"+branch)
			if err != nil {
				w.WriteHeader(404)
				fmt.Fprint(w, `{}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"id": sha}})
		case path == "/projects/42/merge_requests" && r.Method == "GET":
			if repairing && mr != nil && mr.State == "opened" {
				if tc == "closed" || tc == "deleted" {
					if _, e := workspace.Git(ctx, remote, "update-ref", "-d", "refs/heads/"+mr.Source); e != nil {
						t.Error(e)
					}
				}
				if tc == "closed" {
					mr.State = "closed"
				}
			}
			if mr == nil || mr.State != "opened" {
				fmt.Fprint(w, `[]`)
			} else {
				_ = json.NewEncoder(w).Encode([]publication.MR{*mr})
			}
		case path == "/projects/42/merge_requests" && r.Method == "POST":
			var input struct {
				Source string `json:"source_branch"`
				Target string `json:"target_branch"`
				Title  string `json:"title"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			sha, err := workspace.Git(r.Context(), remote, "rev-parse", "refs/heads/"+input.Source)
			if err != nil {
				t.Error(err)
			}
			mr = &publication.MR{IID: 11, SourceProjectID: 42, TargetProjectID: 42, ProjectID: 42, Source: input.Source, Target: input.Target, State: "opened", SHA: sha, URL: origin + "/project/-/merge_requests/11", Title: input.Title, Draft: true, MergeStatus: "draft_status"}
			mr.Author.ID = 7
			created++
			w.WriteHeader(503)
			fmt.Fprint(w, `{"message":"response lost after write"}`)
		case path == "/projects/42/merge_requests/11" && r.Method == "PUT":
			var input struct {
				Title string `json:"title"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			mr.Title = input.Title
			mr.Draft = false
			mr.MergeStatus = "mergeable"
			_ = json.NewEncoder(w).Encode(mr)
		case path == "/projects/42/merge_requests/11":
			if repairing && tc == "stale_list" {
				mr.State = "closed"
			}
			if repairing && tc == "open" {
				sha, e := workspace.Git(ctx, remote, "rev-parse", "refs/heads/"+mr.Source)
				if e != nil {
					t.Error(e)
				}
				mr.SHA = sha
			}
			_ = json.NewEncoder(w).Encode(mr)
		case path == "/projects/42/merge_requests/11/discussions":
			repairing = true
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "abc", "notes": []any{map[string]any{"id": 1, "author": map[string]int{"id": 17}, "body": "/zavod fix " + mr.SHA + " fixture_postreview"}}}})
		case path == "/projects/42/merge_requests/11/pipelines":
			_ = json.NewEncoder(w).Encode([]publication.Pipeline{{ID: 25, SHA: mr.SHA, Ref: mr.Source, Status: "success", Source: "push"}})
		case path == "/projects/42/pipelines/25":
			_ = json.NewEncoder(w).Encode(publication.Pipeline{ID: 25, SHA: mr.SHA, Ref: mr.Source, Status: "success", Source: "push"})
		case path == "/projects/42/pipelines/25/jobs":
			jobs := []map[string]any{{"id": 1, "name": "unit", "status": "success", "pipeline": map[string]int{"id": 25}}}
			if !missingJob {
				jobs = append(jobs, map[string]any{"id": 2, "name": "lint", "status": "success", "pipeline": map[string]int{"id": 25}})
			}
			_ = json.NewEncoder(w).Encode(jobs)
		case path == "/projects/42/pipelines/25/bridges":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	origin = server.URL
	t.Setenv("GITLAB_FIXTURE_TOKEN", "gitlab-fixture-secret")
	p := profile(t)
	p.GitLab = &contract.GitLab{BaseURL: server.URL, ProjectID: 42, AuthEnv: "GITLAB_FIXTURE_TOKEN", TargetBranch: "main", RequiredJobs: []string{"unit", "lint"}, PipelineKind: "branch", TargetPolicy: "require_same_target", ReviewerIDs: []int{17}}
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := control.New(ctx, s)
	receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "PUB-1", Repo: source, Base: "main", Task: "Добавить implemented.txt", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	go svc.Loop()
	defer svc.Shutdown()
	local := waitRun(t, ctx, s, receipt.RunID, "verified_local")
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: local.Revision, Action: "publish"}
	if _, err = svc.Action(ctx, local.ID, a); err != nil {
		t.Fatal(err)
	}
	stopped := waitRun(t, ctx, s, local.ID, "attention_required")
	if !strings.Contains(stopped.Stop.Message, "outcome_unknown") {
		t.Fatalf("wrong stop %+v", stopped.Stop)
	}
	a = contract.Action{OperationID: contract.ID(), ExpectedRevision: stopped.Revision, Action: "resume"}
	a.Params.Reason = "read back lost response"
	if _, err = svc.Action(ctx, local.ID, a); err != nil {
		t.Fatal(err)
	}
	delivered := waitRun(t, ctx, s, local.ID, "delivered")
	mu.Lock()
	count := created
	mu.Unlock()
	if count != 1 || delivered.Publication == nil || !delivered.Publication.Ready {
		t.Fatalf("duplicate or unverified publication count %d", count)
	}
	if tc == "missing_job" {
		mu.Lock()
		missingJob = true
		mu.Unlock()
		ok, err := svc.Engine.Publication.Observe(ctx, delivered, false)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatal("missing required job accepted")
		}
		if delivered.Publication.PipelineID != 25 {
			t.Fatal("wrong pipeline " + strconv.Itoa(delivered.Publication.PipelineID))
		}
		return
	}
	a = contract.Action{OperationID: contract.ID(), ExpectedRevision: delivered.Revision, Action: "feedback"}
	if _, err = svc.Action(ctx, local.ID, a); err != nil {
		t.Fatal(err)
	}
	want := "attention_required"
	if tc == "open" {
		want = "delivered"
	}
	after := waitRun(t, ctx, s, local.ID, want)
	if after.CandidateSHA == delivered.CandidateSHA {
		t.Fatal("expected new candidate")
	}
	sha, e := workspace.Git(ctx, remote, "rev-parse", "--verify", "refs/heads/"+after.Branch)
	switch tc {
	case "closed", "deleted":
		if e == nil || after.Stop.Category != "evidence_stale" {
			t.Fatalf("deleted branch recreated: %s stop=%+v", sha, after.Stop)
		}
	case "stale_list":
		if e != nil || sha != delivered.CandidateSHA {
			t.Fatal("updated closed MR", sha, e)
		}
	case "open":
		if e != nil || sha != after.CandidateSHA || !after.Publication.Ready {
			t.Fatal("repair not delivered", sha, e)
		}
	}
}
