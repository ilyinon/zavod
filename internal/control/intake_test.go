package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

type searchFixture struct {
	fetched, foreign int
	mixed            bool
}

func (f *searchFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"issues":[{"id":"1","key":"TEST-1"},{"id":"1","key":"TEST-1"}],"total":2}`
	if f.mixed {
		body = `{"issues":[{"id":"2","key":"OTHER-1"},{"id":"1","key":"TEST-1"}],"total":2}`
	}
	if strings.HasSuffix(r.URL.Path, "/OTHER-1") {
		f.foreign++
		body = `{"id":"2","key":"OTHER-1","fields":{"summary":"other","updated":"now"}}`
	} else if r.Method == "GET" {
		f.fetched++
		body = `{"id":"1","key":"TEST-1","fields":{"summary":"implement","updated":"today"}}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func TestJQLIntake(t *testing.T) {
	t.Run("scheduler", func(t *testing.T) { testIntakeOrder(t, false, false) })
	t.Run("manual", func(t *testing.T) { testIntakeOrder(t, true, false) })
	t.Run("missing_route", func(t *testing.T) { testIntakeOrder(t, false, true) })
}
func testIntakeOrder(t *testing.T, manualFirst, mixed bool) {
	ctx := context.Background()
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	fixture := &searchFixture{mixed: mixed}
	http.DefaultTransport = fixture
	t.Setenv("JIRA_FIXTURE", "private")
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(ctx, db)
	defer svc.Shutdown()
	repo := t.TempDir()
	for _, a := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=T", "-c", "user.email=t@localhost", "commit", "--allow-empty", "-m", "base"}} {
		if _, err = workspace.Git(ctx, repo, a...); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile("../../examples/profile.codex.json")
	if err != nil {
		t.Fatal(err)
	}
	p := IntakeProject{JQL: "labels = zavod", Repo: repo, Base: "main"}
	if err = contract.Decode(data, &p.Profile); err != nil {
		t.Fatal(err)
	}
	p.Profile.Sources = &contract.Sources{Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "JIRA_FIXTURE"}}
	if mixed {
		p.Profile.Sources.Writeback = true
		p.Profile.GitLab = &contract.GitLab{BaseURL: "https://gitlab.example", AuthEnv: "GITLAB", ProjectID: 4, TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}}
		svc.Writers = []source.WriteRoute{{Project: "TEST", GitLabURL: "https://gitlab.example", GitLabID: 4, Link: true, Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "JIRA_WRITER"}}}
		if err = svc.Writers[0].Validate(); err != nil {
			t.Fatal(err)
		}
	}
	svc.Intake = &Intake{Daily: 3, MaxQueued: 2, MaxActive: 1, Poll: 60, Projects: []IntakeProject{p}}
	if err = svc.Intake.Validate(); err != nil {
		t.Fatal(err)
	}
	manual := func() error {
		docs, err := source.Load(ctx, *p.Profile.Sources, "TEST-1")
		if err != nil {
			return err
		}
		in := contract.CreateRun{Key: "TEST-1", Repo: p.Repo, Base: p.Base, Task: docs[0].Body, TaskSource: docs[0].URL, Documents: docs, Profile: p.Profile}
		in.OperationID = source.Operation(in)
		_, err = svc.Create(ctx, in)
		return err
	}
	if manualFirst {
		if err = manual(); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err = svc.scan(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if mixed {
		var count int
		if err = db.DB.QueryRow("SELECT count(*) FROM intake_failures WHERE issue_id='2' AND reason='invalid_input' AND retry_at>unixepoch()").Scan(&count); err != nil || count != 1 || fixture.foreign != 1 {
			t.Fatalf("deferred=%d reads=%d err=%v", count, fixture.foreign, err)
		}
	}
	if err = os.WriteFile(filepath.Join(db.Dir, "intake.pause"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !manualFirst {
		svc.schedule()
	}
	items, err := db.Queue(ctx)
	if err != nil || len(items) != 1 || items[0].Run.Scheduled == manualFirst || items[0].Run.Publish || fixture.fetched != 1 || len(svc.active) != 0 {
		t.Fatal(err, items, fixture.fetched)
	}
	if manualFirst {
		if err = manual(); err != nil {
			t.Fatal("idempotent replay", err)
		}
	} else if err = manual(); !errors.Is(err, store.ErrClaimed) {
		t.Fatal("manual duplicate accepted", err)
	}
}
