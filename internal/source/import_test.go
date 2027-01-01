package source

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(q *http.Request) (*http.Response, error) { return f(q) }

func TestSourceVersions(t *testing.T) {
	t.Setenv("J_TOKEN", "private-token")
	t.Setenv("J_EMAIL", "person@example.org")
	for _, edition := range []string{"cloud", "dc"} {
		ep := contract.Endpoint{Edition: edition, URL: "https://example.org", TokenEnv: "J_TOKEN", EmailEnv: "J_EMAIL"}
		calls := 0
		c := Client{Endpoint: ep, Transport: transport(func(q *http.Request) (*http.Response, error) {
			calls++
			if q.Method != "GET" || q.URL.Host != "example.org" {
				t.Fatal(q.URL)
			}
			if edition == "cloud" {
				u, p, ok := q.BasicAuth()
				if !ok || u != "person@example.org" || p != "private-token" {
					t.Fatal("cloud auth")
				}
			} else if q.Header.Get("Authorization") != "Bearer private-token" {
				t.Fatal("dc auth")
			}
			issue, page := "/rest/api/2/issue/GO-1", "/rest/api/content/123"
			if edition == "cloud" {
				issue, page = "/rest/api/3/issue/GO-1", "/api/v2/pages/123"
			}
			var body string
			switch q.URL.Path {
			case issue:
				body = `{"id":"51","key":"GO-1","fields":{"summary":"title","updated":"yesterday","description":{"type":"doc","content":[{"text":"private-token"}]}}}`
			case page:
				body = `{"id":"123","title":"Page","version":{"number":7,"createdAt":"today","when":"today"},"body":{"storage":{"value":"<p>Expected</p>"}}}`
			default:
				return nil, fmt.Errorf("unexpected path %s", q.URL.Path)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		docs, err := collect(context.Background(), c, c, "GO-1", []string{"123"})
		if err != nil || calls != 2 || len(docs) != 2 || docs[0].ID != "51" || docs[1].Version != 7 || docs[1].Hash != contract.Hash([]byte(docs[1].Body)) || strings.Contains(docs[0].Body, "private-token") {
			t.Fatalf("%+v %v", docs, err)
		}
		input := contract.CreateRun{Repo: "repo", Documents: docs}
		op := Operation(input)
		input.OperationID = contract.ID()
		if !contract.ValidID(op) || op != Operation(input) {
			t.Fatal("unstable receipt")
		}
		input.Documents[1].Version++
		if op == Operation(input) {
			t.Fatal("page version ignored")
		}
		if _, err = c.Issue(context.Background(), "../other"); err == nil || calls != 2 {
			t.Fatal("unexpected issue fetch")
		}
	}
}
