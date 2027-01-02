package control

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/store"
)

func TestJiraProgressSurvivesCancelResume(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(ctx, db)
	defer svc.Shutdown()
	r := contract.Run{ID: contract.ID(), Status: "running", Phase: "implement", Publish: true, JiraRoute: "test", Documents: []contract.Document{{ID: "1"}}}
	receipt, err := db.Create(ctx, r, contract.ID(), "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	action := func(kind string) {
		a := contract.Action{OperationID: contract.ID(), Action: kind, ExpectedRevision: receipt.Revision}
		a.Params.Reason = "user"
		receipt, err = svc.Action(ctx, r.ID, a)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Phase = "checks"; return nil }); err != nil {
		t.Fatal(err)
	}
	current, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Revision = current.Revision
	action("cancel")
	e, err := db.NextJira(ctx)
	if err != nil || e.Kind != "progress" {
		t.Fatal(err, e)
	}
	if err = db.PostingJira(ctx, e, true); err != nil {
		t.Fatal(err)
	}
	if err = svc.writeJira(ctx, e); err != nil {
		t.Fatal(err)
	}
	rows, err := db.JiraStatus(ctx, r.ID)
	if err != nil || len(rows) != 1 || rows[0].State != "skipped" {
		t.Fatal(rows, err)
	}
	action("resume")
	rows, err = db.JiraStatus(ctx, r.ID)
	if err != nil || len(rows) != 1 || rows[0].State != "pending" {
		t.Fatal(rows, err)
	}
	// A late worker seeing the old cancellation must not undo resume.
	if err = db.CancelJiraLease(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Status = "running"; return nil }); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.NextJira(ctx)
	if err != nil || recovered.ID != e.ID || !recovered.Posted {
		t.Fatal("lost progress or post intent", recovered, err)
	}
	if err = db.FinishJira(ctx, recovered, "confirmed", "read back", 0); err != nil {
		t.Fatal(err)
	}
	if err = db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Phase = "implement"; return nil }); err != nil {
		t.Fatal(err)
	}
	rows, err = db.JiraStatus(ctx, r.ID)
	if err != nil || len(rows) != 1 || rows[0].State != "confirmed" {
		t.Fatal(rows, err)
	}
}

func TestRefreshPreservesFeedbackCutoff(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(ctx, db)
	defer svc.Shutdown()
	base := &readbackTransport{allowDraft: true}
	svc.Engine.Publication.HTTP.Transport = jiraTransport(func(q *http.Request) (*http.Response, error) {
		if strings.HasSuffix(q.URL.Path, "/discussions") {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[{"id":"a","notes":[{"id":41,"author":{"id":12},"body":"Fix missing guard","created_at":"2025-01-02T00:00:00Z"}]}]`))}, nil
		}
		return base.RoundTrip(q)
	})
	t.Setenv("TEST_READBACK", "fixture")
	r := contract.Run{ID: contract.ID(), Status: "delivered", Phase: "verify_delivery", BaseSHA: "target", CandidateSHA: "candidate", Branch: "feature", Publish: true,
		Publication: &contract.Publication{ObservedAt: "2025-01-01T00:00:00Z", Ready: true, MRIID: 11, UserID: 7, TargetSHA: "target", CandidateSHA: "candidate", MRURL: "https://gitlab.fixture/mr/11"},
		Gates:       map[string]contract.Gate{"publication": {SHA: "candidate"}, "code": {SHA: "candidate"}}}
	r.Profile.GitLab = &contract.GitLab{ReviewerIDs: []int{12}, Feedback: contract.FeedbackPolicy{Mode: "trusted"}, BaseURL: "https://gitlab.fixture", ProjectID: 42, TargetBranch: "main", PipelineKind: "branch", RequiredJobs: []string{"unit"}, AuthEnv: "TEST_READBACK"}
	r.Gates["checks"] = contract.Gate{SHA: r.CandidateSHA, Target: contract.Digest([]string{r.CandidateSHA, contract.Digest([]any{r.Profile.Checks, r.Profile.Execution, r.InputVersion, svc.Engine.Session})})}
	receipt, err := db.Create(ctx, r, contract.ID(), "create", nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := svc.Engine.Publication.Feedback(ctx, r)
	if err != nil || len(before) != 1 || before[0].Suggestion {
		t.Fatal(before, err)
	}
	_, err = svc.Action(ctx, r.ID, contract.Action{OperationID: contract.ID(), ExpectedRevision: receipt.Revision, Action: "refresh_remote"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Engine.Execute(ctx, r.ID)
	after, err := db.Get(ctx, r.ID)
	if err != nil || !after.Publication.Ready {
		t.Fatal(after.Stop, err)
	}
	a, err := svc.Action(ctx, r.ID, contract.Action{OperationID: contract.ID(), ExpectedRevision: after.Revision, Action: "feedback"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Run.Status != "queued" || len(a.Run.Notes) != 1 || !a.Run.Notes[0].Pending || a.Run.Notes[0].Suggestion || after.Publication.DeliveredAt != r.Publication.ObservedAt {
		t.Fatalf("feedback lost after refresh: %+v", a.Run.Notes)
	}
}
