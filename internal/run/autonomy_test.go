package run

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
	"reviewloop/internal/store"
)

func TestRouteEscalation(t *testing.T) {
	r := contract.Run{Profile: contract.Profile{LowRisk: true, Route: "fast"}}
	for _, risk := range []string{"Temporal", "goroutine", "permissions", "миграция", "public API", "security"} {
		r.Task = risk
		if route(r, review.Context{}, true) != "deep" {
			t.Fatal(risk)
		}
	}
	r.Task = "docs"
	if route(r, review.Context{Signals: review.Signals{Concurrent: true}}, false) != "deep" {
		t.Fatal("concurrency")
	}
	r.Profile.LowRisk = false
	if route(r, review.Context{}, true) != "deep" {
		t.Fatal("unknown risk")
	}
}
func TestCheckIsolation(t *testing.T) {
	var p contract.Profile
	p.Execution.Mode = "docker"
	p.Execution.Image = "go@sha256:" + strings.Repeat("a", 64)
	p.Execution.Env = map[string]string{"GOWORK": "off"}
	p.GitLab = &contract.GitLab{AuthEnv: "TEST_TOKEN"}
	t.Setenv("TEST_TOKEN", "private")
	args, err := dockerArgs(p, "/tmp/checkout", "id", []string{"go", "test", "./..."})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	for _, flag := range []string{"--network=none", "--read-only", "--cap-drop=ALL", "--pull=never", "--rm", "dst=/work,readonly", "GOWORK=off", "--entrypoint go"} {
		if !strings.Contains(line, flag) {
			t.Fatal(flag)
		}
	}
	if strings.Contains(line, "private") || strings.Contains(line, "TEST_TOKEN") {
		t.Fatal("secret in command")
	}
	p.Execution.SecretEnv = map[string]string{"X": "TEST_TOKEN"}
	if _, err = dockerArgs(p, "/tmp/checkout", "id", args); err == nil {
		t.Fatal("accepted secrets")
	}
}
func TestCIParkBackoff(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := New(db)
	t.Setenv("TOKEN", "local")
	e.Publication.HTTP.Transport = ciTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	deadline := time.Now().Add(time.Minute).UnixMilli()
	r := contract.Run{ID: contract.ID(), Status: "running", Phase: "await_ci", CIDeadline: deadline, Publication: &contract.Publication{}, Profile: contract.Profile{GitLab: &contract.GitLab{BaseURL: "https://example.org", AuthEnv: "TOKEN"}}}
	if _, err = db.Create(ctx, r, contract.ID(), "test", nil); err != nil {
		t.Fatal(err)
	}
	if err = e.waitCI(ctx, r); err != nil {
		t.Fatal(err)
	}
	next, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if next.Status != "queued" || next.NextPoll <= time.Now().UnixMilli() || next.CIDeadline != deadline || next.Backoff != 2 || next.CIRepairs != 0 {
		t.Fatalf("bad poll %+v", next)
	}
}

func TestSourceChangeBlocksPublication(t *testing.T) {
	t.Setenv("SOURCE_TOKEN", "test-token")
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = ciTransport(func(q *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"1","key":"T-1","fields":{"summary":"current","updated":"today"}}`))}, nil
	})
	r := contract.Run{Key: "T-1", Documents: []contract.Document{{ID: "1", URL: "https://jira.example.org/browse/T-1", Hash: contract.Hash([]byte("current")), Updated: "today"}}}
	r.Profile.Sources = &contract.Sources{Jira: contract.Endpoint{URL: "https://jira.example.org", Edition: "dc", TokenEnv: "SOURCE_TOKEN"}}
	if err := checkSources(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	r.Documents[0].Updated = "yesterday"
	if err := checkSources(context.Background(), r); err == nil {
		t.Fatal("stale requirements accepted")
	}
}
