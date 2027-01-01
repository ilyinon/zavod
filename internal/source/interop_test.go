package source

import (
	"context"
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
	pages, err := c.discover(context.Background(), "https://example.org/wiki/display/DEV/Some+Page", nil, 10)
	if err != nil || len(pages) != 1 || pages[0] != "44" {
		t.Fatal(pages, err)
	}
	c.Endpoint.URL = "https://example.org"
	comments, err := c.comments(context.Background(), "A-1", 1)
	if err != nil || !strings.Contains(comments, "existing user requirement") || strings.Contains(comments, clarificationPrefix) {
		t.Fatal(comments, err)
	}
}
