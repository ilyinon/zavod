package run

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
	"reviewloop/internal/store"
)

type ciTransport func(*http.Request) (*http.Response, error)

func (f ciTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCIFailureRedactedBeforePersistence(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secrets := []string{"gitlab-secret-value", "model-secret-value", "execution-secret-value"}
	t.Setenv("REVIEWLOOP_TEST_GITLAB", secrets[0])
	t.Setenv("REVIEWLOOP_TEST_MODEL", secrets[1])
	t.Setenv("REVIEWLOOP_TEST_EXEC", secrets[2])
	r := contract.Run{ID: contract.ID(), Branch: "reviewloop/test", BaseSHA: "target", CandidateSHA: "candidate", Phase: "await_ci", Status: "running", InputVersion: "inputs", Publication: &contract.Publication{UserID: 7, MRIID: 11, TargetSHA: "target"}}
	r.Profile.GitLab = &contract.GitLab{RequiredJobs: []string{"unit"}, BaseURL: "https://gitlab.fixture", ProjectID: 42, AuthEnv: "REVIEWLOOP_TEST_GITLAB", TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target"}
	r.Profile.Connections = map[string]contract.Connection{"model": {AuthEnv: "REVIEWLOOP_TEST_MODEL"}}
	r.Profile.Execution.SecretEnv = map[string]string{"EXEC": "REVIEWLOOP_TEST_EXEC"}
	r.Profile.Timeouts.CI = 1
	if _, err = db.Create(ctx, r, contract.ID(), "fixture", nil); err != nil {
		t.Fatal(err)
	}
	engine := New(db)
	engine.Publication.HTTP.Transport = ciTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/api/v4/projects/42/merge_requests/11":
			body = `{"iid":11,"source_project_id":42,"target_project_id":42,"project_id":42,"source_branch":"reviewloop/test","target_branch":"main","state":"opened","sha":"candidate","web_url":"https://gitlab.fixture/mr/11","author":{"id":7}}`
		case "/api/v4/projects/42/repository/branches/reviewloop/test":
			body = `{"commit":{"id":"candidate"}}`
		case "/api/v4/projects/42/repository/branches/main":
			body = `{"commit":{"id":"target"}}`
		case "/api/v4/projects/42/merge_requests/11/pipelines":
			body = `[{"id":25,"sha":"candidate","ref":"reviewloop/test","status":"failed"}]`
		case "/api/v4/projects/42/pipelines/25":
			body = `{"id":25,"sha":"candidate","ref":"reviewloop/test","status":"failed"}`
		case "/api/v4/projects/42/pipelines/25/bridges":
			body = "[]"
		case "/api/v4/projects/42/pipelines/25/jobs":
			body = `[{"id":101,"pipeline":{"id":25},"name":"unit","status":"failed"}]`
		case "/api/v4/projects/42/jobs/101/trace":
			body = strings.Join(secrets, " ")
		default:
			return nil, fmt.Errorf("unexpected fixture path %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if err = engine.step(ctx, r); err != nil {
		t.Fatal(err)
	}
	current, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Phase != "checks" || current.FeedbackSource != "ci_failure" || !strings.Contains(current.CheckFailure, "[REDACTED]") {
		t.Fatalf("missing CI feedback %+v", current)
	}
	var failure *contract.Error
	if err := engine.step(ctx, r); !errors.As(err, &failure) || failure.Code != "ci_repeated" {
		t.Fatalf("duplicate repair: %v", err)
	}
	events, err := db.Events(ctx, 0, r.ID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal([]any{current, events})
	for _, secret := range secrets {
		if strings.Contains(string(data), secret) {
			t.Fatalf("secret leaked to state or SSE events: %s", secret)
		}
	}
}
