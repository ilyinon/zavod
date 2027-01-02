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

func TestAcceptanceDocument(t *testing.T) {
	t.Setenv("SRC_TOKEN", "private-token")
	t.Setenv("SRC_EMAIL", "a@example.org")
	s := contract.Sources{Jira: contract.Endpoint{TokenEnv: "SRC_TOKEN", EmailEnv: "SRC_EMAIL", Edition: "cloud", URL: "https://jira.example"}, AcceptanceFields: []string{"customfield_1"}, AcceptanceChecks: map[string]string{"customfield_1": "unit"}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, want string }{
		{`""`, ""},
		{`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[]}]}`, ""},
		{`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"  \u00a0 "},{"type":"hardBreak"}]}]}`, ""},
		{`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"Keep "},{"type":"text","text":"retries","marks":[{"type":"strong"}]}]},{"type":"paragraph","content":[{"type":"text","text":"No duplicates"}]}]}`, "Keep retries\nNo duplicates"},
		{`"preserve retries"`, "preserve retries"},
	} {
		tr := transport(func(r *http.Request) (*http.Response, error) {
			return reply(`{"id":"4","key":"GO-1","fields":{"summary":"Title","updated":"yesterday","customfield_1":` + tc.field + `}}`)
		})
		docs, err := loadContext(context.Background(), s, tr, "GO-1")
		if tc.want == "" {
			if err == nil || !strings.Contains(err.Error(), "missing required Jira field") {
				t.Fatalf("%s: %v", tc.field, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		p := contract.Profile{Sources: &s}
		p.Checks.Required = []contract.Command{{ID: "unit", Argv: []string{"go", "test", "./..."}}}
		if err = p.BindAcceptance(docs[0]); err != nil || len(p.Criteria) != 1 || p.Criteria[0].Expected != tc.want {
			t.Fatal(p.Criteria, err)
		}
	}
}

func TestAcceptanceLinkChange(t *testing.T) {
	t.Setenv("SRC_TOKEN", "fixture-secret")
	t.Setenv("SRC_EMAIL", "fixture@example.org")
	s := contract.Sources{Jira: contract.Endpoint{Edition: "cloud", URL: "https://jira.example", TokenEnv: "SRC_TOKEN", EmailEnv: "SRC_EMAIL"}, Confluence: &contract.Endpoint{Edition: "cloud", URL: "https://wiki.example/wiki", TokenEnv: "SRC_TOKEN", EmailEnv: "SRC_EMAIL"}, Discover: true, AcceptanceFields: []string{"customfield_1"}}
	id := "123"
	plain := false
	reads := 0
	tr := transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/remotelink"):
			return reply("[]")
		case strings.HasSuffix(r.URL.Path, "/GO-1"):
			if plain {
				return reply(`{"key":"GO-1","id":"1","fields":{"summary":"Title","updated":"today","customfield_1":"Implement this specification https://wiki.example/wiki/spaces/DEV/pages/456/Spec"}}`)
			}
			return reply(`{"key":"GO-1","id":"1","fields":{"summary":"Title","updated":"update-` + id + `","customfield_1":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"Implement this specification","marks":[{"type":"link","attrs":{"href":"https://wiki.example/wiki/spaces/DEV/pages/` + id + `/Spec"}}]}]}]}}}`)
		case strings.Contains(r.URL.Path, "/pages/"):
			reads++
			id := strings.TrimPrefix(r.URL.Path, "/wiki/api/v2/pages/")
			return reply(`{"id":"` + id + `","title":"Spec","body":{"storage":{"value":"Spec-` + id + `"}},"version":{"number":3,"createdAt":"today"}}`)
		}
		t.Fatal(r.URL)
		return nil, nil
	})
	before, err := loadContext(context.Background(), s, tr, "GO-1")
	if err != nil {
		t.Fatal(err)
	}
	id = "456"
	after, err := loadContext(context.Background(), s, tr, "GO-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 2 || len(after) != 2 || before[1].ID != "123" || after[1].ID != "456" || reads != 2 || SameContent(before, after) || after[0].Acceptance["customfield_1"] != "Implement this specification" {
		t.Error("lost acceptance link", len(before), len(after), reads)
	}
	t.Run("both_pages_already_pinned", func(t *testing.T) {
		pinned := s
		pinned.Pages = []string{"123", "456"}
		first, err := loadContext(t.Context(), pinned, tr, "GO-1")
		if err != nil {
			t.Fatal(err)
		}
		id = "123"
		second, err := loadContext(t.Context(), pinned, tr, "GO-1")
		id = "456"
		if err != nil || len(first) != 3 || len(second) != 3 || !SameContent(first[1:], second[1:]) || SameContent(first, second) {
			t.Fatal("changed link with identical label and documents", err)
		}
	})
	plain = true
	check, err := loadContext(t.Context(), s, tr, "GO-1")
	if err != nil || len(check) != 2 || check[1].ID != "456" {
		t.Fatal("control", check, err)
	}
}
