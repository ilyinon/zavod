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

type searchFixture struct{ fetched int }

func (f *searchFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"issues":[{"id":"1","key":"TEST-1"},{"id":"1","key":"TEST-1"}],"total":2}`
	if r.Method == "GET" {
		f.fetched++
		body = `{"id":"1","key":"TEST-1","fields":{"summary":"implement","updated":"today"}}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func TestJQLIntake(t *testing.T) {
	t.Run("scheduler", func(t *testing.T) { testIntakeOrder(t, false) })
	t.Run("manual", func(t *testing.T) { testIntakeOrder(t, true) })
}
func testIntakeOrder(t *testing.T, manualFirst bool) {
	ctx := context.Background()
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	fixture := &searchFixture{}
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
