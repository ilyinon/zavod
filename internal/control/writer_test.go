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

	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
)

type jiraTransport func(*http.Request) (*http.Response, error)

func (f jiraTransport) RoundTrip(q *http.Request) (*http.Response, error) { return f(q) }
func TestJiraOutbox(t *testing.T) {
	testJiraOutbox(t, "", false)
}
func TestJiraReopenedSameHead(t *testing.T) { testJiraOutbox(t, "reopened", false) }
func TestJiraMergedBeforeRefresh(t *testing.T) {
	for _, mode := range []string{"merged_before_refresh", "legacy_skipped"} {
		t.Run(mode, func(t *testing.T) { testJiraOutbox(t, mode, false) })
	}
}
func TestJiraWriteFaults(t *testing.T) {
	testJiraOutbox(t, "", true)
}

func TestJiraDoneRequiresCurrentRun(t *testing.T) {
	for _, when := range []string{"before_merge", "during_transition_lookup"} {
		t.Run(when, func(t *testing.T) { testJiraOutbox(t, when, false) })
	}
}

func testJiraOutbox(t *testing.T, requeue string, inject bool) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Reject the first write before dispatch, lose the next response and
	// require readback before any subsequent POST for the same kind.
	stages := map[string]int{}
	if inject {
		db.Fault = func(p string, e fault.Edge) error {
			kind, ok := strings.CutPrefix(p, "jira.")
			if !ok {
				return nil
			}
			switch {
			case stages[kind] == 0 && e == fault.Before:
				stages[kind]++
				return &source.Throttled{}
			case stages[kind] == 1 && e == fault.After:
				stages[kind]++
				return errors.New("lost response")
			case stages[kind] >= 2:
				t.Fatal("blind retry", kind)
			}
			return nil
		}
	}
	svc := New(ctx, db)
	defer svc.Shutdown()
	ep := contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "JIRA_WRITER"}
	route := source.WriteRoute{Jira: ep, Project: "A", GitLabURL: "https://gitlab.example", GitLabID: 4, Link: true, Clarify: true,
		Progress: &source.Transition{From: []string{"1"}, To: "2"}, Review: &source.Transition{From: []string{"2"}, To: "3"}, Done: &source.Transition{From: []string{"3"}, To: "4"}}
	if err = route.Validate(); err != nil {
		t.Fatal(err)
	}
	svc.Writers = []source.WriteRoute{route}
	t.Setenv(ep.TokenEnv, "write-only")
	t.Setenv("GL_TEST", "gl")
	ep.TokenEnv = "READ"
	r := contract.Run{ID: contract.ID(), Key: "A-1", JiraRoute: contract.Digest(route), Documents: []contract.Document{{ID: "42", URL: "https://jira.example/browse/A-1"}}, Phase: "implement", Status: "running", InputVersion: "v1", Publish: true, Branch: "feature", CandidateSHA: "sha"}
	r.Profile.Sources = &contract.Sources{Jira: ep, Writeback: true}
	r.Profile.GitLab = &contract.GitLab{ProjectID: 4, BaseURL: route.GitLabURL, AuthEnv: "GL_TEST", TargetBranch: "main"}
	nextID := contract.ID()
	startNext := func() {
		next := r
		next.ID, next.Branch, next.CandidateSHA = nextID, "feature2", "newsha"
		next.Phase, next.InputVersion = "checks", "v2"
		claim := &store.Claim{Source: ep.URL, Issue: "42", Generation: 1, Daily: 10, Queued: 5}
		if _, err := db.CreateWithClaim(ctx, next, contract.ID(), "next", nil, claim); err != nil {
			t.Fatal(err)
		}
	}
	status := 1
	posts := 0
	state := "opened"
	draft, changeDuringLookup := false, false
	links := []any{}
	comments := []any{}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	tr := jiraTransport(func(q *http.Request) (*http.Response, error) {
		response := func(v any) (*http.Response, error) {
			b, _ := json.Marshal(v)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
		}
		if q.URL.Host == "gitlab.example" {
			if q.Method != "GET" || q.Header.Get("PRIVATE-TOKEN") != "gl" {
				t.Fatal(q.URL)
			}
			return response(map[string]any{"iid": 7, "author": map[string]int{"id": 5}, "source_project_id": 4, "target_project_id": 4, "project_id": 4, "source_branch": "feature", "target_branch": "main", "draft": draft, "detailed_merge_status": map[bool]string{true: "draft_status", false: "mergeable"}[draft], "state": state, "sha": "sha", "web_url": "https://gitlab.example/mr/7"})
		}
		if q.URL.Host != "jira.example" || q.Header.Get("Authorization") != "Bearer write-only" {
			t.Fatal(q.URL)
		}
		if q.Method == "POST" {
			var body map[string]any
			if err := json.NewDecoder(q.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			posts++
			switch {
			case strings.HasSuffix(q.URL.Path, "/transitions"):
				if body["transition"].(map[string]any)["id"] != fmt.Sprint(status+10) {
					t.Fatal(body)
				}
				status++
			case strings.HasSuffix(q.URL.Path, "/remotelink"):
				links = append(links, body)
			case strings.HasSuffix(q.URL.Path, "/comment"):
				comments = append(comments, body)
			default:
				t.Fatal(q.URL)
			}
			if inject {
				return response(map[string]any{})
			}
			// Jira applied the operation but the response never reached us.
			return nil, errors.New("lost response")
		}
		switch q.URL.Path {
		case "/rest/api/2/issue/A-1":
			return response(map[string]any{"key": "A-1", "id": "42", "fields": map[string]any{"status": map[string]string{"id": fmt.Sprint(status)}}})
		case "/rest/api/2/issue/42/transitions":
			if status == 3 && requeue == "during_transition_lookup" {
				startNext()
			}
			if changeDuringLookup {
				draft = true
			}
			return response(map[string]any{"transitions": []any{map[string]any{"id": fmt.Sprint(status + 10), "to": map[string]string{"id": fmt.Sprint(status + 1)}}}})
		case "/rest/api/2/issue/42/remotelink":
			return response(links)
		case "/rest/api/2/issue/42/comment":
			return response(map[string]any{"comments": comments})
		}
		t.Fatal(q.URL)
		return nil, nil
	})
	http.DefaultTransport = tr
	svc.Engine.Publication.HTTP.Transport = tr
	if _, err = db.Create(ctx, r, contract.ID(), "create", nil); err != nil {
		t.Fatal(err)
	}
	doWork := func(t *testing.T, kind string) {
		t.Helper()
		if _, err = db.DB.Exec("UPDATE jira_outbox SET next_at=0"); err != nil {
			t.Fatal(err)
		}
		e, err := db.NextJira(ctx)
		if err != nil || e.Kind != kind {
			t.Fatal(e, err)
		}
		if err = svc.writeJira(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	work := func(kind string) {
		t.Helper()
		before := posts
		stage := stages[kind]
		doWork(t, kind)
		if stage == 0 && stages[kind] == 1 {
			if before != posts {
				t.Fatal("write despite pre-dispatch failure", kind)
			}
			doWork(t, kind)
			if posts != before+1 || stages[kind] != 2 {
				t.Fatal("write not applied once", kind)
			}
		}
	}
	work("progress")
	work("progress")
	if status != 2 || posts != 1 {
		t.Fatal(status, posts)
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error {
		cur.Status = "attention_required"
		cur.Stop = &contract.Stop{Category: "clarification_required"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	work("clarify")
	work("clarify")
	if len(comments) != 1 {
		t.Fatal(comments)
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error {
		cur.Stop = nil
		cur.Status = "delivered"
		cur.Phase = "verify_delivery"
		cur.Gates = map[string]contract.Gate{"publication": {SHA: "sha"}}
		cur.Publication = &contract.Publication{MRIID: 7, UserID: 5, CandidateSHA: "sha", Ready: true, MRURL: "https://gitlab.example/mr/7"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	work("link")
	work("link")
	delivered, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Action(ctx, r.ID, contract.Action{OperationID: contract.ID(), ExpectedRevision: delivered.Revision, Action: "refresh_remote"}); err != nil {
		t.Fatal(err)
	}
	work("review")
	eventsDuringRefresh, err := db.JiraStatus(ctx, r.ID)
	if err != nil || len(eventsDuringRefresh) != 5 || eventsDuringRefresh[3].State != "pending" || eventsDuringRefresh[4].State != "pending" || status != 2 {
		t.Fatal(eventsDuringRefresh, status, err)
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Status = "delivered"; cur.RefreshOnly = false; return nil }); err != nil {
		t.Fatal(err)
	}
	t.Run("draft_blocks_review", func(t *testing.T) {
		before := posts
		changeDuringLookup = true
		doWork(t, "review")
		if !draft {
			t.Fatal("MR did not change during Jira lookup")
		}
		changeDuringLookup = false
		doWork(t, "review")
		rows, e := db.JiraStatus(ctx, r.ID)
		if e != nil || rows[3].State != "pending" || rows[3].Failures != 0 || posts != before || status != 2 {
			t.Fatalf("Review sent for Draft: %d %+v %v", status, rows, e)
		}
		draft = false
	})
	work("review")
	work("review")
	work("done")
	if len(links) != 1 || status != 3 || posts != 4 {
		t.Fatal(status, links, posts)
	}
	if requeue == "merged_before_refresh" || requeue == "legacy_skipped" {
		state = "closed"
		doWork(t, "done")
		if requeue == "legacy_skipped" {
			if _, err = db.DB.Exec("UPDATE jira_outbox SET state='skipped' WHERE kind='done' AND detail='closed without merge'"); err != nil {
				t.Fatal(err)
			}
		}
		state = "merged"
		rr, err := db.Get(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = svc.Action(ctx, r.ID, contract.Action{OperationID: contract.ID(), Action: "refresh_remote", ExpectedRevision: rr.Revision}); err != nil {
			t.Fatal(err)
		}
		svc.Engine.Execute(ctx, r.ID)
		current, err := db.Get(ctx, r.ID)
		if err != nil || current.Status != "delivered" || current.Publication.Ready {
			t.Fatal("unexpected merged readback", current.Status, err)
		}
		work("done")
		work("done")
		rows, err := db.JiraStatus(ctx, r.ID)
		if err != nil || status != 4 || posts != 5 || rows[4].State != "confirmed" {
			t.Fatal("missing or duplicate Done", rows, err)
		}
		return
	}
	if requeue == "reopened" {
		state = "closed"
		doWork(t, "done")
		state = "opened"
		if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Status = "queued"; cur.RefreshOnly = true; return nil }); err != nil {
			t.Fatal(err)
		}
		if err = db.Update(ctx, r.ID, func(cur *contract.Run) error {
			cur.Status = "delivered"
			cur.RefreshOnly = false
			cur.Publication.Ready = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		rows, e := db.JiraStatus(ctx, r.ID)
		if e != nil || len(rows) != 5 || rows[4].State != "pending" || rows[3].State != "confirmed" || posts != 4 {
			t.Fatal("missing Done after reopening", rows, e)
		}
		requeue = ""
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Publication.Ready = false; return nil }); err != nil {
		t.Fatal(err)
	}
	work("done")
	if status != 3 {
		t.Fatal("unmerged issue closed")
	}
	if requeue == "before_merge" {
		startNext()
	}
	state = "merged"
	work("done")
	if requeue != "" {
		newer, err := db.Get(ctx, nextID)
		if err != nil || newer.Status != "running" || !newer.Scheduled {
			t.Fatalf("missing requeue: %v %s", err, newer.Status)
		}
		rows, err := db.JiraStatus(ctx, r.ID)
		if err != nil || len(rows) != 5 || rows[4].State != "skipped" || rows[4].Detail != "newer issue run" || status != 3 || posts != 4 {
			t.Fatalf("superseded Done: status=%d posts=%d rows=%+v err=%v", status, posts, rows, err)
		}
		return
	}
	work("done")
	events, err := db.JiraStatus(ctx, r.ID)
	if err != nil || len(events) != 5 || status != 4 || posts != 5 {
		t.Fatal(events, err, status, posts)
	}
	for _, e := range events {
		if inject && stages[e.Kind] != 2 {
			t.Fatal("missing Jira fault", e.Kind)
		}
		if e.State != "confirmed" {
			t.Fatal(events)
		}
	}
}

func TestOutboxRollbackAndDisabled(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	r := contract.Run{ID: contract.ID(), Phase: "implement", Status: "running", Documents: []contract.Document{{ID: "5"}}, Publish: true}
	if _, err = db.Create(ctx, r, contract.ID(), "first", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.JiraRoute = "test"; return errors.New("rollback") }); err == nil {
		t.Fatal("expected rollback")
	}
	if rows, err := db.JiraStatus(ctx, r.ID); err != nil || len(rows) > 0 {
		t.Fatal(rows, err)
	}
}
