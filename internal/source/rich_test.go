package source

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func reply(body string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func TestRichImport(t *testing.T) {
	t.Setenv("SRC_TOKEN", "private-token")
	ep := contract.Endpoint{TokenEnv: "SRC_TOKEN", Edition: "dc", URL: "https://jira.example"}
	wiki := ep
	wiki.URL = "https://wiki.example/wiki"
	s := contract.Sources{Jira: ep, Confluence: &wiki, Comments: true, Discover: true, AcceptanceFields: []string{"customfield_1"}}
	count := 0
	tr := transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host + r.URL.Path {
		case "jira.example/rest/api/2/issue/GO-1":
			if !strings.Contains(r.URL.Query().Get("fields"), "customfield_1") {
				t.Fatal(r.URL)
			}
			return reply(`{"id":"4","key":"GO-1","fields":{"updated":"yesterday","summary":"Title","description":{"content":[{"attrs":{"href":"https://wiki.example/wiki/spaces/ENG/pages/123/Page"}}]},"customfield_1":"preserve retries"}}`)
		case "jira.example/rest/api/2/issue/GO-1/comment":
			if r.URL.Query().Get("startAt") == "0" {
				return reply(`{"total":2,"comments":[{"id":"a","body":"https://wiki.example.evil/wiki/pages/viewpage.action?pageId=666 private-token"}]}`)
			}
			return reply(`{"startAt":1,"total":2,"comments":[{"id":"b","body":"second https://wiki.example/wiki/display/ENG/Test+Page"}]}`)
		case "jira.example/rest/api/2/issue/GO-1/remotelink":
			return reply(`[{"object":{"url":"https://wiki.example/wiki/pages/viewpage.action?pageId=123"}}]`)
		case "wiki.example/wiki/rest/api/content":
			if r.URL.Query().Get("title") != "Test Page" {
				t.Fatal(r.URL)
			}
			return reply(`{"results":[{"id":"123"}]}`)
		case "wiki.example/wiki/rest/api/content/123":
			count++
			return reply(`{"id":"123","title":"Test","version":{"number":1,"when":"today"},"body":{"storage":{"value":"https://wiki.example/wiki/pages/viewpage.action?pageId=999"}}}`)
		default:
			t.Fatalf("unexpected external fetch: %s", r.URL)
			return nil, nil
		}
	})
	docs, err := loadContext(context.Background(), s, tr, "GO-1")
	if err != nil || count != 1 || len(docs) != 2 || !strings.Contains(docs[0].Body, "second") || strings.Contains(docs[0].Body, "private-token") {
		t.Fatal(docs, count, err)
	}
	p := contract.Profile{Sources: &s}
	if err = p.BindAcceptance(docs[0]); err != nil || !p.Criteria[0].Manual {
		t.Fatal(err)
	}
	s.AcceptanceChecks = map[string]string{"customfield_1": "unit"}
	if p.BindAcceptance(docs[0]) == nil {
		t.Fatal("unconfigured check accepted")
	}
	p.Checks.Required = []contract.Command{{ID: "unit"}}
	if err = p.BindAcceptance(docs[0]); err != nil || len(p.Criteria) != 1 || p.Criteria[0].Check != "unit" || p.Criteria[0].Expected != "preserve retries" {
		t.Fatal(p.Criteria, err)
	}
	s.AcceptanceFields = []string{"customfield_2"}
	if _, err = loadContext(context.Background(), s, transport(func(*http.Request) (*http.Response, error) {
		return reply(`{"id":"4","key":"GO-1","fields":{"summary":"missing"}}`)
	}), "GO-1"); err == nil {
		t.Fatal("missing field allowed")
	}
}
