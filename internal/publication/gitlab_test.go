package publication

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reviewloop/internal/contract"
	"reviewloop/internal/store"
	"strings"
	"testing"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fixtureClient(t *testing.T, failed bool) (*Client, contract.Run, *store.Store, *bool) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	secret := "audit-sensitive-token"
	t.Setenv("AUDIT_GITLAB_TOKEN", secret)
	t.Setenv("AUDIT_EXEC_SECRET", "execution-secret")
	candidate := strings.Repeat("1", 40)
	target := strings.Repeat("2", 40)
	g := &contract.GitLab{BaseURL: "https://gitlab.audit", ProjectID: 42, AuthEnv: "AUDIT_GITLAB_TOKEN", TargetBranch: "main", RequiredJobs: []string{"unit"}, PipelineKind: "branch", TargetPolicy: "require_same_target"}
	r := contract.Run{ID: contract.ID(), Branch: "reviewloop/audit", BaseSHA: target, CandidateSHA: candidate, Status: "running", Profile: contract.Profile{GitLab: g}, Publication: &contract.Publication{UserID: 7, MRIID: 11, CandidateSHA: candidate, TargetSHA: target}}
	r.Profile.Execution.SecretEnv = map[string]string{"SECRET": "AUDIT_EXEC_SECRET"}
	if _, err = db.Create(context.Background(), r, contract.ID(), "audit", nil); err != nil {
		t.Fatal(err)
	}
	client := New(db)
	put := false
	draft := true
	title := "Draft: audit"
	client.HTTP.Transport = fixtureTransport(func(request *http.Request) (*http.Response, error) {
		path := request.URL.Path
		var value any
		status := "success"
		if failed {
			status = "failed"
		}
		pipeline := Pipeline{ID: 25, SHA: candidate, Ref: r.Branch, Status: status, Source: "push"}
		switch {
		case strings.HasSuffix(path, "/merge_requests/11"):
			if request.Method == "PUT" {
				put = true
				var input struct{ Title string }
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
					return nil, err
				}
				title = input.Title
				draft = strings.HasPrefix(title, "Draft:")
			}
			value = map[string]any{"iid": 11, "source_project_id": 42, "target_project_id": 42, "project_id": 42, "source_branch": r.Branch, "target_branch": "main", "state": "opened", "sha": candidate, "web_url": "https://gitlab.audit/project/-/merge_requests/11", "author": map[string]int{"id": 7}, "draft": draft, "title": title, "detailed_merge_status": map[bool]string{true: "draft_status", false: "mergeable"}[draft]}
		case strings.Contains(path, "/repository/branches/"):
			sha := candidate
			if strings.HasSuffix(path, "/main") {
				sha = target
			}
			value = map[string]any{"commit": map[string]string{"id": sha}}
		case strings.HasSuffix(path, "/merge_requests/11/pipelines"):
			value = []Pipeline{pipeline}
		case strings.HasSuffix(path, "/pipelines/25"):
			value = pipeline
		case strings.HasSuffix(path, "/pipelines/25/jobs"):
			value = []map[string]any{{"id": 101, "name": "unit", "status": status, "pipeline": map[string]int{"id": 25}}}
		case strings.HasSuffix(path, "/pipelines/25/bridges"):
			value = []any{}
		case strings.HasSuffix(path, "/jobs/101/trace"):
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("failed deployment token=" + secret + " execution-secret"))}, nil
		default:
			t.Fatalf("unexpected path %s", path)
		}
		data, _ := json.Marshal(value)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})
	return client, r, db, &put
}
func TestFreshDraftBecomesReady(t *testing.T) {
	client, run, _, put := fixtureClient(t, false)
	_, err := client.Observe(context.Background(), run, true)
	if err != nil {
		t.Fatalf("draft could not become ready: %v", err)
	}
	if !*put {
		t.Fatal("ready update was not performed")
	}

}
func TestCIErrorRedactsKnownSecrets(t *testing.T) {
	client, run, db, _ := fixtureClient(t, true)
	_, err := client.Observe(context.Background(), run, false)
	var failure *contract.Error
	if !errors.As(err, &failure) || failure.Code != "ci_failed" {
		t.Fatalf("unexpected repro %v", err)
	}
	if strings.Contains(failure.Message, "audit-sensitive-token") || strings.Contains(failure.Message, "execution-secret") {
		t.Fatal("CI error leaks token")
	}
	artifacts, err := db.Artifacts(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range artifacts {
		if a.Kind != "ci_failure" {
			continue
		}
		_, data, err := db.Artifact(context.Background(), a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "audit-sensitive-token") || strings.Contains(string(data), "execution-secret") {
			t.Fatal("artifact was not redacted")
		}
	}

}

func TestCITraceRedactedBeforeTruncation(t *testing.T) {
	client, run, db, _ := fixtureClient(t, true)
	original := client.HTTP.Transport
	secret := "audit-sensitive-token"
	prefix := secret[:len(secret)-1]
	client.HTTP.Transport = fixtureTransport(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/jobs/101/trace") {
			trace := strings.Repeat("x", (64<<10)-len(secret)+1) + secret + " trailer"
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(trace))}, nil
		}
		return original.RoundTrip(req)
	})
	_, err := client.Observe(context.Background(), run, false)
	if err == nil || strings.Contains(err.Error(), prefix) {
		t.Fatalf("secret fragment leaked in error: %v", err)
	}
	artifacts, err := db.Artifacts(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range artifacts {
		if a.Kind != "ci_failure" {
			continue
		}
		_, data, err := db.Artifact(context.Background(), a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), prefix) {
			t.Fatal("secret fragment leaked in artifact")
		}
	}
}

func TestDeliveryRejectsSamePipelineChanges(t *testing.T) {
	for _, tc := range []string{"retry", "status"} {
		t.Run(tc, func(t *testing.T) {
			c, r, db, _ := fixtureClient(t, false)
			ctx := context.Background()
			if ready, err := c.Observe(ctx, r, true); !ready || err != nil {
				t.Fatalf("initial verification: %v %v", ready, err)
			}
			orig := c.HTTP.Transport
			c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
				if tc == "retry" && strings.HasSuffix(q.URL.Path, "/25/jobs") {
					return auditReply(t, []any{map[string]any{"id": 102, "name": "unit", "status": "success", "pipeline": map[string]int{"id": 25}}})
				}
				if tc == "status" && strings.HasSuffix(q.URL.Path, "/pipelines/25") {
					return auditReply(t, Pipeline{ID: 25, SHA: r.CandidateSHA, Ref: r.Branch, Status: "failed"})
				}
				return orig.RoundTrip(q)
			})
			var failure *contract.Error
			if err := c.ConfirmDelivery(ctx, r); !errors.As(err, &failure) || failure.Code != "evidence_stale" {
				t.Fatalf("unexpected result: %v", err)
			}
			saved, err := db.Get(ctx, r.ID)
			if err != nil || saved.Publication.Ready {
				t.Fatal(saved.Publication, err)
			}
			mr, err := c.readMR(ctx, r, r.Publication)
			if err != nil || !mr.Draft {
				t.Fatal(mr, err)
			}
		})
	}
}

func TestGitLabSkipCIStillRequiresReadiness(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		c, r, _, put := fixtureClient(t, true)
		r.Profile.GitLab.SkipCI = true
		r.Profile.GitLab.RequiredJobs = nil
		orig := c.HTTP.Transport
		c.HTTP.Transport = fixtureTransport(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "/pipelines") {
				t.Fatal("queried disabled CI")
			}
			return orig.RoundTrip(req)
		})
		checked := false
		c.BeforeReady = func(context.Context, contract.Run) error {
			checked = true
			if blocked {
				return errors.New("blocked")
			}
			return nil
		}
		ok, err := c.Observe(context.Background(), r, true)
		if !checked || *put == blocked || ok == blocked || (err != nil) != blocked {
			t.Fatalf("blocked=%t checked=%t put=%t ok=%t err=%v", blocked, checked, *put, ok, err)
		}
	}
}
