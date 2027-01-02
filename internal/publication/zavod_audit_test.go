package publication

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reviewloop/internal/contract"
	"strings"
	"testing"
)

func auditReply(t *testing.T, v any) (*http.Response, error) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
}

// All requests use fixtureTransport and local SQLite.
func TestAuditRequiredChildFailure(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	r.Profile.GitLab.RequiredJobs = []string{"integration"}
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/25/bridges"):
			return auditReply(t, []any{map[string]any{"downstream_pipeline": map[string]any{"id": 26, "project_id": 42, "status": "failed"}}})
		case strings.HasSuffix(q.URL.Path, "/26/jobs"):
			return auditReply(t, []any{map[string]any{"id": 102, "name": "integration", "status": "failed", "pipeline": map[string]int{"id": 26}}})
		case strings.HasSuffix(q.URL.Path, "/jobs/102/trace"):
			return auditReply(t, "FAIL child test")
		case strings.HasSuffix(q.URL.Path, "/26/bridges"):
			return auditReply(t, []any{})
		}
		return orig.RoundTrip(q)
	})
	ready, err := c.Observe(context.Background(), r, true)
	t.Logf("ready=%v err=%v root=%s jobs=%v", ready, err, r.Publication.Status, r.Publication.Jobs)
	var typed *contract.Error
	if ready || !errors.As(err, &typed) || typed.Code != "ci_failed" || !strings.Contains(typed.Message, "FAIL child test") || r.Publication.Evidence["integration"].JobID != 102 {
		t.Error("terminal failure treated as pending")
	}
}

func TestAuditTraceTail(t *testing.T) {
	c, r, _, _ := fixtureClient(t, true)
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		if strings.HasSuffix(q.URL.Path, "/101/trace") {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.Repeat("build line\n", 400000) + "FAIL TestUpdate: expected 2, got 1"))}, nil
		}
		return orig.RoundTrip(q)
	})
	_, err := c.Observe(context.Background(), r, false)
	if err == nil {
		t.Fatal("expected CI failure")
	}
	t.Logf("summary bytes=%d, truncated=%v", len(err.Error()), strings.Contains(err.Error(), "[truncated]"))
	if !strings.Contains(err.Error(), "FAIL TestUpdate") {
		t.Error("first and only error lost")
	}
}

func TestAuditReadyReadback(t *testing.T) {
	c, r, _, put := fixtureClient(t, false)
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		if *put && strings.HasSuffix(q.URL.Path, "/branches/main") {
			return auditReply(t, map[string]any{"commit": map[string]string{"id": strings.Repeat("3", 40)}})
		}
		return orig.RoundTrip(q)
	})
	ready, err := c.Observe(context.Background(), r, true)
	var ce *contract.Error
	if !errors.As(err, &ce) || ce.Code != "evidence_stale" || ready {
		t.Fatalf("unexpected status %v %v", ready, err)
	}
	if !*put {
		t.Fatal("expected draft transition")
	}
	mr, err := c.readMR(context.Background(), r, r.Publication)
	if err != nil || !mr.Draft || r.Publication.Ready {
		t.Fatalf("Draft was not restored: %+v %v", mr, err)
	}
}

func TestAuditAmbiguousRequiredName(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/25/bridges"):
			return auditReply(t, []any{map[string]any{"downstream_pipeline": map[string]any{"id": 26, "project_id": 42, "status": "failed"}}})
		case strings.HasSuffix(q.URL.Path, "/26/jobs"):
			return auditReply(t, []any{map[string]any{"id": 102, "name": "unit", "status": "failed", "pipeline": map[string]int{"id": 26}}})
		case strings.HasSuffix(q.URL.Path, "/jobs/102/trace"):
			return auditReply(t, "FAIL child test")
		case strings.HasSuffix(q.URL.Path, "/26/bridges"):
			return auditReply(t, []any{})
		}
		return orig.RoundTrip(q)
	})
	ready, err := c.Observe(context.Background(), r, true)
	t.Logf("ready=%v err=%v jobs=%v", ready, err, r.Publication.Jobs)
	if ready || err == nil || r.Publication.Outcome != "ambiguous" {
		t.Error("unqualified unit counted as unique across linked pipelines")
	}
}

func TestScopesAndFailureClasses(t *testing.T) {
	g := &contract.GitLab{ProjectID: 42, RequiredJobs: []string{"unit"}}
	p := Pipeline{ID: 1, Status: "success"}
	jobs := []contract.JobEvidence{{ProjectID: 42, PipelineID: 1, JobID: 11, Name: "unit", Status: "success"}, {ProjectID: 43, PipelineID: 2, JobID: 12, BridgePath: []string{"next"}, Name: "unit", Status: "failed", Reason: "runner_system_failure"}}
	for _, tc := range []struct {
		scope        contract.JobScope
		status, want string
	}{
		{contract.JobScope{ProjectID: 42, BridgePath: []string{}}, "success", "passed"},
		{contract.JobScope{ProjectID: 43, BridgePath: []string{"next"}}, "success", "runner_unavailable"},
		{contract.JobScope{ProjectID: 42}, "canceled", "cancelled"},
		{contract.JobScope{ProjectID: 43, BridgePath: []string{"wrong"}}, "success", "pending"},
	} {
		g.JobScopes = map[string]contract.JobScope{"unit": tc.scope}
		p.Status = tc.status
		if v := selectJobs(g, p, jobs); v.outcome != tc.want {
			t.Fatalf("%+v got %+v", tc, v)
		}
	}
}
func TestSecondPageAndRetries(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		if strings.HasSuffix(q.URL.Path, "/25/jobs") && q.URL.Query().Get("page") == "1" {
			list := make([]map[string]any, 100)
			for i := range list {
				list[i] = map[string]any{"id": i + 1, "name": "unit", "status": "failed", "retried": true, "pipeline": map[string]int{"id": 25}}
			}
			return auditReply(t, list)
		}
		return orig.RoundTrip(q)
	})
	if ok, err := c.Observe(context.Background(), r, true); err != nil || !ok || r.Publication.Evidence["unit"].JobID != 101 {
		t.Fatalf("second page: %+v %v", r.Publication, err)
	}
}

func TestGitLabPaginationHeaders(t *testing.T) {
	for _, tc := range []struct {
		header, value string
		invalid       bool
	}{
		{"X-Per-Page", "1", false},
		{"X-Next-Page", "2", false},
		{"X-Total-Pages", "2", false},
		{"Link", `<https://elsewhere.invalid/jobs?page=2>; rel="next", <./jobs?page=1>; rel="first"`, false},
		{"Link", `</jobs?page=4>; rel="next"`, true},
		{"X-Total", "2", false},
		{"X-Next-Page", "3", true},
		{"X-Page", "2", true},
		{"X-Total", "0", true},
	} {
		t.Run(tc.header+"="+tc.value, func(t *testing.T) {
			c, r, _, _ := fixtureClient(t, false)
			c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
				if q.URL.Query().Get("page") == "3" && tc.header == "X-Per-Page" {
					return auditReply(t, []int{})
				}
				if q.URL.Query().Get("page") == "2" {
					if q.URL.Host == "elsewhere.invalid" {
						t.Fatal("followed Link URL")
					}
					return auditReply(t, []int{2})
				}
				resp, err := auditReply(t, []int{1})
				resp.Header.Set(tc.header, tc.value)
				return resp, err
			})
			got, err := pages[int](t.Context(), c, r.Profile.GitLab, "/jobs")
			if tc.invalid {
				var fail *contract.Error
				if !errors.As(err, &fail) || fail.Code != "ci_transient" || got != nil {
					t.Fatal("accepted incomplete result", got, err)
				}
			} else if err != nil || len(got) != 2 || got[0] != 1 || got[1] != 2 {
				t.Fatal(got, err)
			}
		})
	}
}

func TestGitLabRejectsShiftingPages(t *testing.T) {
	for _, mode := range []string{"duplicate", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			c, r, _, _ := fixtureClient(t, false)
			c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
				resp, err := auditReply(t, []pipelineJob{{ID: 7, Name: "unit"}})
				resp.Header.Set("X-Total", "2")
				if mode == "conflict" {
					resp.Header.Set("X-Total-Pages", "1")
				}
				return resp, err
			})
			jobs, err := pages[pipelineJob](t.Context(), c, r.Profile.GitLab, "/jobs")
			var failure *contract.Error
			if !errors.As(err, &failure) || failure.Code != "ci_transient" || jobs != nil {
				t.Fatal("accepted unstable page", jobs, err)
			}
		})
	}
}
