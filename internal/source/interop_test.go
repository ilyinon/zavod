package source

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestCloudLookupAndOwnComment(t *testing.T) {
	t.Setenv("E", "email")
	t.Setenv("T", "token")
	c := Client{Endpoint: contract.Endpoint{Edition: "cloud", URL: "https://example.org/wiki", TokenEnv: "T", EmailEnv: "E"}}
	c.Transport = transport(func(q *http.Request) (*http.Response, error) {
		switch q.URL.Path {
		case "/wiki/api/v2/spaces":
			if q.URL.Query().Get("keys") != "DEV" {
				t.Fatal(q.URL)
			}
			return reply(`{"results":[{"id":"22"}]}`)
		case "/wiki/api/v2/pages":
			if q.URL.Query().Get("space-id") != "22" || q.URL.Query().Get("title") != "Some Page" {
				t.Fatal(q.URL)
			}
			return reply(`{"results":[{"id":"44"}]}`)
		case "/rest/api/3/issue/A-1/comment":
			if q.URL.Query().Get("startAt") == "0" {
				return reply(`{"total":2,"comments":[{"id":"20","body":"` + clarificationPrefix + `test]"}]}`)
			}
			return reply(`{"total":2,"startAt":1,"comments":[{"id":"10","body":"existing user requirement"}]}`)
		default:
			t.Fatal(q.URL)
			return nil, nil
		}
	})
	pages, err := c.discover(context.Background(), "https://example.org/wiki/display/DEV/Some+Page", nil, 10, nil)
	if err != nil || len(pages) != 1 || pages[0] != "44" {
		t.Fatal(pages, err)
	}
	c.Endpoint.URL = "https://example.org"
	comments, err := c.comments(context.Background(), "A-1", 1)
	if err != nil || !strings.Contains(comments, "existing user requirement") || strings.Contains(comments, clarificationPrefix) {
		t.Fatal(comments, err)
	}
}

func TestQuotedClarificationChangesRequirements(t *testing.T) {
	t.Setenv("JT", "jira-read-only")
	s := contract.Sources{Jira: contract.Endpoint{URL: "https://jira.example", TokenEnv: "JT", Edition: "dc"}, Comments: true}
	withReply := false
	tr := transport(func(q *http.Request) (*http.Response, error) {
		marker := clarificationPrefix + "0bb22f6d-286e-4345-b0a7-75cf05995af0:abc]"
		if strings.HasSuffix(q.URL.Path, "/comment") {
			list := []map[string]string{{"id": "12", "body": marker}}
			if withReply {
				list = append([]map[string]string{{"id": "13", "body": "> " + marker + "\nAnswer from reviewer: Please enforce retries <= 3"}}, list...)
			}
			b, _ := json.Marshal(map[string]any{"startAt": 0, "total": len(list), "comments": list})
			return reply(string(b))
		}
		updated := "previous"
		if withReply {
			updated = "current"
		}
		return reply(`{"key":"A-1","id":"11","fields":{"updated":"` + updated + `","summary":"Add retries"}}`)
	})
	docs, err := loadContext(context.Background(), s, tr, "A-1")
	if err != nil {
		t.Fatal(err)
	}
	withReply = true
	after, err := loadContext(context.Background(), s, tr, "A-1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(docs[0].Body, clarificationPrefix) {
		t.Fatal("own marker imported")
	}
	if !strings.Contains(after[0].Body, "retries <= 3") || SameContent(docs, after) {
		t.Error("user reply lost")
	}
}

func TestCloudClarificationMustBeStandalone(t *testing.T) {
	marker := clarificationPrefix + "abc:123]"
	paragraph := func(s string) any {
		return map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": s}}}
	}
	doc := map[string]any{"type": "doc", "content": []any{paragraph(marker)}}
	if clarificationMarker(doc) != marker {
		t.Fatal("standalone ADF marker missed")
	}
	doc["content"] = []any{paragraph(marker), paragraph("Keep three retries")}
	if clarificationMarker(doc) != "" {
		t.Fatal("quoted ADF response skipped")
	}
}
