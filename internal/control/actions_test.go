package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/store"
)

func TestCancelReplayDoesNotStopLaterAttempt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(ctx, db)
	defer s.Shutdown()
	r := contract.Run{ID: contract.ID(), Status: "running"}
	res, err := db.Create(ctx, r, contract.ID(), "original", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := contract.Action{OperationID: contract.ID(), Action: "cancel", ExpectedRevision: res.Revision}
	a.Params.Reason = "first"
	orig, err := s.Action(ctx, r.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Update(ctx, r.ID, func(current *contract.Run) error { current.Status = "running"; current.Stop = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	worker, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	s.active[r.ID] = active{run: r, cancel: stop, done: done}
	defer close(done)
	defer stop()
	dup, err := s.Action(ctx, r.ID, a)
	if err != nil || dup.Revision != orig.Revision || worker.Err() != nil {
		t.Fatalf("cancel replay affected later attempt: %v %v", err, worker.Err())
	}
}

type readbackTransport struct {
	calls             int
	draft, allowDraft bool
}

func (rt *readbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.calls++
	if rt.allowDraft && req.Method == "PUT" && strings.HasSuffix(req.URL.Path, "/merge_requests/11") {
		rt.draft = true
	} else if req.Method != http.MethodGet {
		return nil, errors.New("unexpected write")
	}
	body := `{"iid":11,"source_project_id":42,"target_project_id":42,"project_id":42,"source_branch":"feature","target_branch":"main","state":"opened","sha":"candidate","web_url":"https://gitlab.fixture/mr/11","author":{"id":7},"detailed_merge_status":"mergeable"}`
	body = strings.Replace(body, `"iid":11`, fmt.Sprintf(`"iid":11,"title":"Fix","draft":%t`, rt.draft), 1)
	switch {
	case strings.HasSuffix(req.URL.Path, "/discussions"):
		body = `[{"id":"a","notes":[{"id":1,"author":{"id":12},"body":"/zavod fix candidate handle nil input"}]}]`
	case strings.Contains(req.URL.Path, "/branches/main"):
		body = `{"commit":{"id":"target"}}`
	case strings.Contains(req.URL.Path, "/branches/feature"):
		body = `{"commit":{"id":"candidate"}}`
	case strings.HasSuffix(req.URL.Path, "/pipelines"):
		body = `[{"id":25,"sha":"candidate","ref":"feature","status":"success"}]`
	case strings.HasSuffix(req.URL.Path, "/pipelines/25"):
		body = `{"id":25,"sha":"candidate","ref":"feature","status":"success"}`
	case strings.HasSuffix(req.URL.Path, "/bridges"):
		body = "[]"
	case strings.HasSuffix(req.URL.Path, "/jobs"):
		body = `[{"name":"unit","id":1,"status":"success","pipeline":{"id":25}}]`
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestRemoteRefreshKeepsEvidenceAndBudgets(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(ctx, db)
	defer s.Shutdown()
	rt := &readbackTransport{}
	s.Engine.Publication.HTTP.Transport = rt
	t.Setenv("TEST_READBACK", "fixture")
	r := contract.Run{ID: contract.ID(), Status: "delivered", Phase: "verify_delivery", BaseSHA: "target", CandidateSHA: "candidate", Branch: "feature", Publish: true,
		Publication: &contract.Publication{CandidateSHA: "candidate", Ready: true, MRIID: 11, UserID: 7, TargetSHA: "target"},
		Gates:       map[string]contract.Gate{"checks": {Target: "previous-session", SHA: "candidate"}, "code": {SHA: "candidate"}, "publication": {SHA: "candidate"}},
		Budgets:     map[string]contract.Budget{"code_rounds": {Consumed: 2, Limit: 3}}}
	r.Profile.GitLab = &contract.GitLab{BaseURL: "https://gitlab.fixture", ProjectID: 42, TargetBranch: "main", PipelineKind: "branch", RequiredJobs: []string{"unit"}, AuthEnv: "TEST_READBACK"}
	res, err := db.Create(ctx, r, contract.ID(), "original", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: res.Revision, Action: "refresh_remote"}
	if _, err = s.Action(ctx, r.ID, a); err != nil {
		t.Fatal(err)
	}
	s.Engine.Execute(ctx, r.ID)
	after, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rt.calls != 12 || after.Publication.PipelineID != 25 || after.Status != "delivered" || after.Publication.Ready || after.Publication.StaleReason == "" || after.RefreshOnly || len(after.Gates) != 3 || after.Budgets["code_rounds"].Consumed != 2 {
		t.Fatalf("unexpected readback: %+v calls=%d", after, rt.calls)
	}
	a = contract.Action{OperationID: contract.ID(), ExpectedRevision: after.Revision, Action: "re_review"}
	if _, err = s.Action(ctx, r.ID, a); err == nil {
		t.Fatal("stale checks accepted")
	}
	a.OperationID = contract.ID()
	a.Action = "revalidate"
	accepted, err := s.Action(ctx, r.ID, a)
	if err != nil || accepted.Run.Phase != "checks" || accepted.Run.Status != "queued" || len(accepted.Run.Gates) > 0 {
		t.Fatalf("expected explicit checks: %+v %v", accepted, err)
	}
}

func TestFeedbackReopensOnce(t *testing.T) {
	t.Run("manual", func(t *testing.T) { feedbackFixture(t, false, "commands") })
	t.Run("watcher", func(t *testing.T) { feedbackFixture(t, true, "commands") })
	t.Run("suggest", func(t *testing.T) { feedbackFixture(t, true, "suggest") })
	t.Run("limited", func(t *testing.T) { feedbackFixture(t, true, "trusted") })
}
func feedbackFixture(t *testing.T, auto bool, mode string) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(ctx, db)
	defer s.Shutdown()
	rt := &readbackTransport{allowDraft: true}
	s.Engine.Publication.HTTP.Transport = rt
	t.Setenv("TEST_READBACK", "fixture")
	r := contract.Run{ID: contract.ID(), Status: "delivered", Phase: "verify_delivery", BaseSHA: "target", CandidateSHA: "candidate", Branch: "feature", Publish: true,
		Publication: &contract.Publication{CandidateSHA: "candidate", Ready: true, MRIID: 11, UserID: 7, TargetSHA: "target"},
		Gates:       map[string]contract.Gate{"checks": {}, "code": {}, "publication": {}, "plan": {}}}
	r.Profile.GitLab = &contract.GitLab{BaseURL: "https://gitlab.fixture", ProjectID: 42, TargetBranch: "main", AuthEnv: "TEST_READBACK", ReviewerIDs: []int{12}, WatchSeconds: 15, Feedback: contract.FeedbackPolicy{Mode: mode}}
	if mode == "trusted" {
		r.FeedbackRounds = 4
	}
	res, err := db.Create(ctx, r, contract.ID(), "original", nil)
	if err != nil {
		t.Fatal(err)
	}
	if auto {
		next := map[string]time.Time{}
		for range 2 {
			if err := s.pollFeedback(ctx, time.Now(), next); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		a := contract.Action{OperationID: contract.ID(), ExpectedRevision: res.Revision, Action: "feedback"}
		for range 2 {
			if _, err = s.Action(ctx, r.ID, a); err != nil {
				t.Fatal(err)
			}
		}
	}
	after, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "commands" {
		if len(after.Notes) != 1 || !after.Notes[0].Suggestion || !after.Publication.Ready || after.Status != "delivered" || len(after.Gates) != 4 {
			t.Fatal(after)
		}
		return
	}
	if rt.calls != 6 || !rt.draft || after.FeedbackOperation != "" || after.Status != "queued" || after.Phase != "implement" || after.FeedbackSource != "mr_feedback" || len(after.Notes) != 1 || !strings.Contains(after.Feedback, "nil input") || after.Publication.Ready || len(after.Gates) != 1 || after.Publication.MRIID != 11 {
		t.Fatalf("invalid feedback transition: %+v", after)
	}
}

func TestRecoverPendingDraft(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Setenv("DRAFT_TEST", "fixture")
	r := contract.Run{ID: contract.ID(), Status: "running", Phase: "verify_delivery", Publish: true, CandidateSHA: "candidate", Branch: "feature",
		Publication: &contract.Publication{MRIID: 11, UserID: 7, CandidateSHA: "candidate", Ready: true, ReadyPending: true}}
	r.Profile.GitLab = &contract.GitLab{BaseURL: "https://gitlab.fixture", AuthEnv: "DRAFT_TEST", ProjectID: 42, TargetBranch: "main"}
	if _, err = db.Create(ctx, r, contract.ID(), "seed", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	s := New(ctx, db)
	defer s.Shutdown()
	title := "test"
	puts := 0
	s.Engine.Publication.HTTP.Transport = jiraTransport(func(q *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(q.URL.Path, "/merge_requests/11") {
			t.Fatal(q.URL)
		}
		if q.Method == "PUT" {
			var input struct{ Title string }
			if err := json.NewDecoder(q.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			title = input.Title
			puts++
		}
		b, _ := json.Marshal(map[string]any{"iid": 11, "source_project_id": 42, "target_project_id": 42, "project_id": 42, "source_branch": "feature", "target_branch": "main", "state": "opened", "sha": "candidate", "web_url": "https://gitlab.fixture/mr/11", "author": map[string]int{"id": 7}, "title": title, "draft": strings.HasPrefix(title, "Draft:")})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})
	s.recoverDrafts()
	s.recoverDrafts()
	got, err := db.Get(ctx, r.ID)
	if err != nil || got.Status != "interrupted" || got.Publication.Ready || got.Publication.ReadyPending || title != "Draft: test" || puts != 1 {
		t.Fatalf("recovery: %v status=%s publication=%+v title=%s puts=%d", err, got.Status, got.Publication, title, puts)
	}
}

func TestDeliveryScanWithoutWatch(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := contract.Run{ID: contract.ID(), Status: "running", Phase: "verify_delivery", CandidateSHA: "candidate", Branch: "feature", Publish: true,
		Publication: &contract.Publication{CandidateSHA: "candidate", Ready: true, MRIID: 11, UserID: 7, TargetSHA: "target"}}
	r.Profile.GitLab = &contract.GitLab{BaseURL: "https://gitlab.fixture", ProjectID: 42, TargetBranch: "main", AuthEnv: "TEST_READBACK", ReviewerIDs: []int{12}, Feedback: contract.FeedbackPolicy{Mode: "suggest"}}
	t.Setenv("TEST_READBACK", "fixture")
	if _, err = db.Create(ctx, r, contract.ID(), "original", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.Complete(ctx, r.ID, func(cur *contract.Run) error { cur.Status = "delivered"; return nil }, nil); err != nil {
		t.Fatal(err)
	}
	rt := &readbackTransport{}
	for range 2 {
		svc := New(ctx, db)
		svc.Engine.Publication.HTTP.Transport = rt
		err = svc.pollFeedback(ctx, time.Now(), map[string]time.Time{})
		svc.Shutdown()
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.Get(ctx, r.ID)
	if err != nil || got.Status != "delivered" || len(got.Notes) != 1 || !got.Notes[0].Suggestion || rt.calls != 3 {
		t.Fatal("expected one readback across restarts", got.Status, got.Notes, rt.calls, err)
	}
}
