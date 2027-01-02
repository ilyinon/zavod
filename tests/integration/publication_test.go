package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"path/filepath"
	"reviewloop/internal/fault"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/publication"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

type jiraReadTransport func(*http.Request) (*http.Response, error)

func (f jiraReadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAC05GitLabReadbackAfterLostMRResponse(t *testing.T) {
	for _, tc := range []string{"missing_job", "closed", "deleted", "stale_list", "open", "stale_source", "stale_before", "noop", "draft_rejected", "replaced_ci", "missing_after_put", "partial_response", "requirements", "requirements_after_put"} {
		t.Run(tc, func(t *testing.T) { testRepublish(t, tc) })
	}
}

func TestPendingDelivery(t *testing.T) {
	for _, tc := range []string{"late_source", "requirements_late", "timeout", "cancel_pending", "cancel_lost", "cancel_retry", "cancel_background", "requirements_child_retry", "late_edit", "late_extra"} {
		t.Run(tc, func(t *testing.T) { testRepublish(t, tc) })
	}
}

func TestReadinessBoundaries(t *testing.T) {
	for _, boundary := range []string{"local", "ready", "delivered"} {
		t.Run(boundary, func(t *testing.T) { testRepublish(t, "blocker/"+boundary) })
	}
}

func TestPublicationFaults(t *testing.T) {
	for _, point := range []string{"git.push", "gitlab.create", "gitlab.ready", "db.complete"} {
		for _, edge := range []fault.Edge{fault.Before, fault.After} {
			name := point + "/" + string(edge)
			t.Run(name, func(t *testing.T) { testRepublish(t, name) })
		}
	}
}

func testRepublish(t *testing.T, tc string) {
	point, edge, inject := strings.Cut(tc, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	checkout := repo(t)
	remoteRoot := t.TempDir()
	remote := filepath.Join(remoteRoot, "project.git")
	if _, err := workspace.Git(ctx, remoteRoot, "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Git(ctx, remote, "config", "http.receivepack", "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Git(ctx, checkout, "push", remote, "main"); err != nil {
		t.Fatal(err)
	}
	execPath, err := workspace.Git(ctx, checkout, "--exec-path")
	if err != nil {
		t.Fatal(err)
	}
	gitHandler := &cgi.Handler{Path: filepath.Join(execPath, "git-http-backend"), Dir: remoteRoot, Env: []string{"GIT_PROJECT_ROOT=" + remoteRoot, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=oauth2"}}
	var mu sync.Mutex
	var mr *publication.MR
	created := 0
	missingJob := false
	repairing := false
	repairListRead := false
	feedbackAvailable := false
	exposed := false
	changed := false
	graphReads := 0
	readyWrites := 0
	cancelCase := strings.HasPrefix(tc, "cancel_")
	lateCase := strings.HasPrefix(tc, "late_") && tc != "late_source"
	var lateHead string
	pending := tc == "late_source" || tc == "requirements_late" || tc == "timeout" || cancelCase
	child := tc == "requirements_child_retry"
	requestText := "fixture_postreview"
	if tc == "noop" {
		requestText = "add missing.txt"
	}
	pipelineID := 25
	currentCI := "success"
	requirement := "Добавить implemented.txt"
	advanceHead := func() {
		head, e := workspace.Git(ctx, remote, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit-tree", "refs/heads/main^{tree}", "-p", mr.SHA, "-m", "follow-up")
		if e != nil {
			t.Error(e)
		}
		if _, e = workspace.Git(ctx, remote, "update-ref", "refs/heads/"+mr.Source, head, mr.SHA); e != nil {
			t.Error(e)
		}
		mr.SHA = head
		changed = true
	}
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
		pipelinePath := "/projects/42/pipelines/" + strconv.Itoa(pipelineID)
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
				// Change the MR after the initial Draft readback, when the
				// controller lists it again immediately before republishing.
				repairListRead = true
				if tc == "draft_rejected" {
					mr.Draft = false
					mr.Title = "Ready again"
				}
				// A reviewer updates a request while the previous repair is running.
				if lateCase && lateHead == "" {
					lateHead = mr.SHA
					if tc == "late_edit" {
						requestText = "/zavod fix " + lateHead + " fixture_late_missing"
					}
				}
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
			if inject {
				_ = json.NewEncoder(w).Encode(mr)
				return
			}
			w.WriteHeader(503)
			fmt.Fprint(w, `{"message":"response lost after write"}`)
		case path == "/projects/42/merge_requests/11" && r.Method == "PUT":
			var input struct {
				Title string `json:"title"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			if repairListRead && tc == "draft_rejected" {
				_ = json.NewEncoder(w).Encode(mr)
				return
			}
			mr.Title = input.Title
			mr.Draft = strings.HasPrefix(input.Title, "Draft:")
			mr.MergeStatus = "draft_status"
			if !mr.Draft {
				readyWrites++
				if tc == "missing_after_put" {
					missingJob = true
					pipelineID = 26
				}
				mr.MergeStatus = "mergeable"
				if pending {
					mr.MergeStatus = "checking"
				}
			}
			_ = json.NewEncoder(w).Encode(mr)
		case path == "/projects/42/merge_requests/11":
			if repairListRead && tc == "stale_list" {
				mr.State = "closed"
			}
			if repairing && (tc == "open" || tc == "partial_response") {
				sha, e := workspace.Git(ctx, remote, "rev-parse", "refs/heads/"+mr.Source)
				if e != nil {
					t.Error(e)
				}
				if mr.SHA != sha {
					exposed = !mr.Draft
					pipelineID = 26
				}
				mr.SHA = sha
			}
			_ = json.NewEncoder(w).Encode(mr)
		case path == "/projects/42/merge_requests/11/discussions":
			if !feedbackAvailable {
				fmt.Fprint(w, "[]")
				return
			}
			if !repairing {
				requestText = "/zavod fix " + mr.SHA + " " + requestText
				repairing = true
			}
			notes := []any{map[string]any{"id": 1, "author": map[string]int{"id": 17}, "body": requestText}}
			if tc == "late_extra" && lateHead != "" {
				notes = append(notes, map[string]any{"id": 2, "author": map[string]int{"id": 17}, "body": "/zavod fix " + lateHead + " fixture_late_missing"})
			}
			if tc == "partial_response" {
				notes = append(notes, map[string]any{"id": 2, "author": map[string]int{"id": 17}, "body": "/zavod fix " + mr.SHA + " add missing.txt"})
			}
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "abc", "notes": notes}})
		case path == "/projects/42/merge_requests/11/pipelines":
			_ = json.NewEncoder(w).Encode([]publication.Pipeline{{ID: pipelineID, SHA: mr.SHA, Ref: mr.Source, Status: currentCI, Source: "push"}})
		case path == pipelinePath:
			_ = json.NewEncoder(w).Encode(publication.Pipeline{ID: pipelineID, SHA: mr.SHA, Ref: mr.Source, Status: currentCI, Source: "push"})
		case path == pipelinePath+"/jobs":
			jobs := []map[string]any{{"id": 1, "name": "unit", "status": currentCI, "pipeline": map[string]int{"id": pipelineID}}}
			if !missingJob && !child {
				jobs = append(jobs, map[string]any{"id": 2, "name": "lint", "status": "success", "pipeline": map[string]int{"id": pipelineID}})
			}
			_ = json.NewEncoder(w).Encode(jobs)
		case child && path == "/projects/42/pipelines/31/jobs":
			id, status := 2, "success"
			if changed {
				id, status = 55, "failed"
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": id, "name": "lint", "status": status, "pipeline": map[string]int{"id": 31}}})
		case child && path == "/projects/42/pipelines/31/bridges":
			fmt.Fprint(w, "[]")
		case child && path == pipelinePath+"/bridges":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "child", "status": "success", "downstream_pipeline": map[string]int{"id": 31, "project_id": 42}}})
		case path == pipelinePath+"/bridges":
			graphReads++
			if tc == "requirements" && graphReads == 2 || tc == "requirements_after_put" && !mr.Draft {
				requirement = "Добавить implemented.txt и обязательный missing.txt"
			}
			if tc == "replaced_ci" && !mr.Draft && pipelineID == 25 {
				pipelineID = 26
				currentCI = "failed"
			}
			if (tc == "stale_source" && !mr.Draft || tc == "stale_before" && graphReads == 2) && !changed {
				// Simulate a concurrent contributor appending a commit during final CI graph read.
				advanceHead()
			}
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
	var draftAttempts atomic.Int32
	var armed, hit atomic.Bool
	if inject && point != "blocker" {
		s.Fault = func(p string, e fault.Edge) error {
			if armed.Load() && p == point && string(e) == edge && hit.CompareAndSwap(false, true) {
				return errors.New("interrupted write")
			}
			return nil
		}
	}
	if tc == "cancel_retry" || tc == "cancel_background" || tc == "cancel_lost" {
		failAt := fault.Before
		if tc == "cancel_lost" {
			failAt = fault.After
		}
		s.Fault = func(point string, edge fault.Edge) error {
			if point == "gitlab.draft" && edge == failAt {
				if draftAttempts.Add(1) == 1 {
					return errors.New("temporarily unavailable")
				}
			}
			return nil
		}
	}
	svc := control.New(ctx, s)
	in := contract.CreateRun{OperationID: contract.ID(), Key: "PUB-1", Repo: checkout, Base: "main", Task: requirement, Profile: p}
	if strings.HasPrefix(tc, "requirements") {
		t.Setenv("FIX_JIRA", "my-test-jira-token")
		orig := http.DefaultTransport
		defer func() { http.DefaultTransport = orig }()
		http.DefaultTransport = jiraReadTransport(func(q *http.Request) (*http.Response, error) {
			if q.URL.Host != "jira.example" {
				return orig.RoundTrip(q)
			}
			mu.Lock()
			defer mu.Unlock()
			// Retry the child during the last Jira read, keeping the parent green.
			if child && mr != nil && !mr.Draft {
				changed = true
			}
			b, _ := json.Marshal(map[string]any{"id": "11", "key": "PUB-1", "fields": map[string]string{"updated": requirement, "summary": requirement}})
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
		})
		in.Profile.Sources = &contract.Sources{Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "FIX_JIRA"}}
		in.Documents, err = source.Load(ctx, *in.Profile.Sources, in.Key)
		if err != nil {
			t.Fatal(err)
		}
	}
	receipt, err := svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	insertBlocker := func(id string) error {
		return s.Update(ctx, id, func(r *contract.Run) error {
			r.Ledger = map[string]contract.Resolution{"major": {Finding: contract.Finding{ID: "major"}, Decision: contract.Decision{FindingID: "major", Verdict: "confirmed"}, Stage: "code_review", Status: "open"}}
			return nil
		})
	}
	if inject {
		svc.Engine.Execute(ctx, receipt.RunID)
	} else {
		go svc.Loop()
	}
	defer svc.Shutdown()
	local := waitRun(t, ctx, s, receipt.RunID, "verified_local")
	if point == "blocker" {
		if edge == "local" {
			if err := insertBlocker(local.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.Update(ctx, local.ID, func(r *contract.Run) error { r.Status = "queued"; r.VerifiedAt = ""; return nil }); err != nil {
				t.Fatal(err)
			}
			svc.Engine.Execute(ctx, local.ID)
			r, err := s.Get(ctx, local.ID)
			if err != nil || r.Status != "attention_required" || r.Stop == nil || r.Stop.Category != "evidence_stale" || r.VerifiedAt != "" || !r.Ledger["major"].Pending() {
				t.Fatalf("local accepted blocker: %s %+v %v", r.Status, r.Stop, err)
			}
			return
		}
		verify := svc.Engine.Publication.BeforeReady
		svc.Engine.Publication.BeforeReady = func(ctx context.Context, r contract.Run) error {
			if (edge == "delivered") == r.Publication.Ready && hit.CompareAndSwap(false, true) {
				if err := insertBlocker(r.ID); err != nil {
					return err
				}
			}
			return verify(ctx, r)
		}
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: local.Revision, Action: "publish"}
	if _, err = svc.Action(ctx, local.ID, a); err != nil {
		t.Fatal(err)
	}
	if inject {
		armed.Store(true)
		execute := func() contract.Run {
			svc.Engine.Execute(ctx, local.ID)
			r, err := s.Get(ctx, local.ID)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		r := execute()
		if !hit.Load() {
			t.Fatalf("missed %s %s: %s %+v", point, edge, r.Status, r.Stop)
		}
		if point == "blocker" {
			mu.Lock()
			defer mu.Unlock()
			if r.Status != "attention_required" || r.Stop == nil || r.Stop.Category != "evidence_stale" || !r.Ledger["major"].Pending() || mr == nil || !mr.Draft || r.Publication.Ready || readyWrites != map[string]int{"ready": 0, "delivered": 1}[edge] || r.Gates["publication"].SHA != "" {
				t.Fatalf("unsafe %s: status=%s stop=%+v writes=%d MR=%+v", edge, r.Status, r.Stop, readyWrites, mr)
			}
			return
		}
		if r.Status != "delivered" {
			mu.Lock()
			exposed := mr != nil && !mr.Draft
			mu.Unlock()
			if exposed || r.Status != "attention_required" {
				t.Fatalf("unsafe stop: %s exposed=%t %+v", r.Status, exposed, r.Stop)
			}
			a := contract.Action{OperationID: contract.ID(), ExpectedRevision: r.Revision, Action: "resume"}
			a.Params.Reason = "retry after fault"
			if _, err := svc.Action(ctx, r.ID, a); err != nil {
				t.Fatal(err)
			}
			r = execute()
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Status != "delivered" || created != 1 || mr == nil || mr.Draft || mr.SHA != r.CandidateSHA || !r.Publication.Ready || r.Publication.ReadyPending || r.Gates["publication"].SHA != mr.SHA {
			t.Fatalf("recovery %s %+v created=%d MR=%+v", r.Status, r.Stop, created, mr)
		}
		return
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
	if pending {
		// Wait for a persisted poll boundary, not a particular sequence of GETs.
		var parked contract.Run
		for {
			parked, err = s.Get(ctx, local.ID)
			if err != nil {
				t.Fatal(err)
			}
			if parked.Status == "queued" && parked.NextPoll > 0 && parked.Publication.ReadyPending {
				break
			}
			if parked.Status == "attention_required" || parked.Status == "delivered" {
				t.Fatalf("expected pending delivery, got %s %+v", parked.Status, parked.Stop)
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		if tc == "late_source" {
			advanceHead()
		} else if tc == "requirements_late" {
			requirement = "Добавить implemented.txt и обязательный missing.txt"
		}
		mr.MergeStatus = "mergeable"
		mu.Unlock()
		if cancelCase {
			a = contract.Action{OperationID: contract.ID(), ExpectedRevision: parked.Revision, Action: "cancel"}
			a.Params.Reason = "stop waiting"
			receipt, err := svc.Action(ctx, local.ID, a)
			if tc == "cancel_retry" || tc == "cancel_background" {
				if err == nil {
					t.Fatal("missing failed compensation")
				}
				if tc == "cancel_background" {
					for {
						cur, err := s.Get(ctx, local.ID)
						if err != nil {
							t.Fatal(err)
						}
						if !cur.Publication.ReadyPending {
							break
						}
						time.Sleep(20 * time.Millisecond)
					}
				}
				receipt, err = svc.Action(ctx, local.ID, a)
			}
			if err != nil {
				t.Fatal(err)
			}
			cur, err := s.Get(ctx, local.ID)
			if err != nil || cur.Revision != receipt.Revision || receipt.Run.Publication.ReadyPending || draftAttempts.Load() != map[string]int32{"cancel_retry": 2, "cancel_background": 2, "cancel_lost": 1}[tc] {
				t.Fatalf("cancel receipt=%d state=%d draft attempts=%d error=%v", receipt.Revision, cur.Revision, draftAttempts.Load(), err)
			}
		} else if err = s.Update(ctx, local.ID, func(cur *contract.Run) error {
			cur.NextPoll = time.Now().UnixMilli()
			if tc == "timeout" {
				cur.CIDeadline = cur.NextPoll - 1
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if pending || child {
		want := "attention_required"
		if cancelCase {
			want = "cancelled"
		}
		halted := waitRun(t, ctx, s, local.ID, want)
		mu.Lock()
		defer mu.Unlock()
		category := map[string]string{"late_source": "evidence_stale", "requirements_late": "requirements_changed", "timeout": "ci_timeout", "cancel_pending": "cancelled", "cancel_lost": "cancelled", "cancel_background": "cancelled", "cancel_retry": "cancelled", "requirements_child_retry": "evidence_stale"}[tc]
		if halted.Stop == nil || halted.Stop.Category != category || halted.Publication.Ready || halted.Publication.ReadyPending || !mr.Draft || readyWrites != 1 || halted.Gates["publication"].SHA != "" {
			t.Fatalf("unsafe delivery: stop=%+v draft=%t writes=%d publication=%+v", halted.Stop, mr.Draft, readyWrites, halted.Publication)
		}
		if child && (!changed || currentCI != "success" || !strings.Contains(halted.Stop.Message, "Required CI jobs changed")) {
			t.Fatalf("wrong CI failure: %+v", halted.Stop)
		}
		if cancelCase {
			resume := contract.Action{OperationID: contract.ID(), ExpectedRevision: halted.Revision, Action: "resume"}
			resume.Params.Reason = "continue after recovery"
			if _, err = svc.Action(ctx, local.ID, resume); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	if strings.HasPrefix(tc, "requirements") {
		halted := waitRun(t, ctx, s, local.ID, "attention_required")
		mu.Lock()
		defer mu.Unlock()
		expectedWrites := 0
		if tc == "requirements_after_put" {
			expectedWrites = 1
		}
		if requirement == halted.Task || halted.Stop == nil || halted.Stop.Category != "requirements_changed" || halted.Publication.Ready || !mr.Draft || readyWrites != expectedWrites || halted.Gates["publication"].SHA != "" {
			t.Fatalf("obsolete requirements accepted: %v draft=%t writes=%d stop=%+v", halted.Status, mr.Draft, readyWrites, halted.Stop)
		}
		return
	}
	if tc == "replaced_ci" || tc == "missing_after_put" {
		halted := waitRun(t, ctx, s, local.ID, "attention_required")
		mu.Lock()
		defer mu.Unlock()
		reason := "evidence_stale"
		if tc == "missing_after_put" {
			reason = "ci_required_job_missing"
		}
		if halted.Stop == nil || halted.Stop.Category != reason || !mr.Draft || halted.Publication.Ready || halted.CandidateSHA != mr.SHA || pipelineID != 26 || readyWrites != 1 || halted.Gates["publication"].SHA != "" {
			t.Fatalf("unsafe pipeline change: stop=%+v draft=%t writes=%d publication=%+v", halted.Stop, mr.Draft, readyWrites, halted.Publication)
		}
		return
	}
	if tc == "stale_before" || tc == "stale_source" {
		halted := waitRun(t, ctx, s, local.ID, "attention_required")
		mu.Lock()
		defer mu.Unlock()
		if tc == "stale_before" && readyWrites != 0 || tc == "stale_source" && readyWrites != 1 {
			t.Fatalf("unexpected ready transitions: %d", readyWrites)
		}
		if !changed || !mr.Draft || halted.CandidateSHA == mr.SHA || halted.Stop == nil || halted.Stop.Category != "evidence_stale" || halted.Publication.Ready {
			t.Fatalf("status=%s candidate=%s actual=%s draft=%t reason=%+v", halted.Status, halted.CandidateSHA, mr.SHA, mr.Draft, halted.Stop)
		}
		return
	}
	delivered := waitRun(t, ctx, s, local.ID, "delivered")
	mu.Lock()
	feedbackAvailable = true
	count := created
	mu.Unlock()
	if count != 1 || delivered.Publication == nil || !delivered.Publication.Ready || delivered.Publication.ReadyPending {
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
	if lateCase {
		mu.Lock()
		defer mu.Unlock()
		head, err := workspace.Git(ctx, remote, "rev-parse", "refs/heads/"+after.Branch)
		if err != nil || head != delivered.CandidateSHA || lateHead != head || after.Stop == nil || after.Stop.Category != "clarification_required" || !mr.Draft || after.Publication.Ready || len(after.Notes) != 2 || !after.Notes[1].Pending || !strings.Contains(after.Notes[1].Text, "fixture_late_missing") || after.FeedbackRounds != 2 {
			t.Fatalf("lost late feedback: head=%s err=%v stop=%+v notes=%+v", head, err, after.Stop, after.Notes)
		}
		return
	}
	if tc == "noop" {
		if after.CandidateSHA != delivered.CandidateSHA || after.Stop == nil || after.Stop.Category != "clarification_required" || after.Publication.Ready || len(after.Notes) != 1 || !after.Notes[0].Pending {
			t.Fatalf("unchanged repair lost: %+v %+v", after.Stop, after.Notes)
		}
		return
	}
	if after.CandidateSHA == delivered.CandidateSHA {
		t.Fatal("expected new candidate")
	}
	sha, e := workspace.Git(ctx, remote, "rev-parse", "--verify", "refs/heads/"+after.Branch)
	switch tc {
	case "partial_response":
		if e != nil || sha != delivered.CandidateSHA || after.Stop == nil || after.Stop.Category != "clarification_required" || after.Publication.Ready || len(after.Notes) != 2 || !after.Notes[1].Pending || after.Gates["publication"].SHA != "" {
			t.Fatalf("partial repair accepted: sha=%s stop=%+v notes=%+v", sha, after.Stop, after.Notes)
		}
	case "closed", "deleted":
		if e == nil || after.Stop.Category != "evidence_stale" {
			t.Fatalf("deleted branch recreated: %s stop=%+v", sha, after.Stop)
		}
	case "draft_rejected":
		if e != nil || sha != delivered.CandidateSHA || after.Stop == nil || after.Stop.Category != "evidence_stale" {
			t.Fatalf("push without confirmed draft: %s %v %+v", sha, e, after.Stop)
		}
	case "stale_list":
		if e != nil || sha != delivered.CandidateSHA {
			t.Fatal("updated closed MR", sha, e)
		}
	case "open":
		mu.Lock()
		defer mu.Unlock()
		if len(after.Notes) != 1 {
			t.Fatal(after.Notes)
		}
		decision := after.Ledger["mr-note-1-"+after.Notes[0].Hash]
		if decision.LastTarget != after.CandidateSHA || decision.Status != "verified_fixed" || decision.Evidence == "" {
			t.Fatalf("missing MR verification: %+v", decision)
		}
		if exposed || after.Publication.PipelineID != 26 || len(after.Notes) != 1 || after.Notes[0].Pending {
			t.Fatalf("unverified repair: exposed=%v notes=%+v", exposed, after.Notes)
		}
		if e != nil || sha != after.CandidateSHA || !after.Publication.Ready {
			t.Fatal("repair not delivered", sha, e)
		}
	}
}
