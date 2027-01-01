package source

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestCloudWriteGuards(t *testing.T) {
	t.Setenv("WRITE", "secret")
	t.Setenv("EMAIL", "user@example.org")
	ep := contract.Endpoint{Edition: "cloud", TokenEnv: "WRITE", EmailEnv: "EMAIL", URL: "https://jira.example"}
	w := WriteRoute{Jira: ep, Project: "T", GitLabURL: "https://git.example", GitLabID: 1, Progress: &Transition{From: []string{"1"}, To: "2"}}
	r := contract.Run{Key: "T-1", Documents: []contract.Document{{ID: "2", URL: "https://jira.example/browse/T-1"}}}
	r.Profile.GitLab = &contract.GitLab{ProjectID: 1, BaseURL: w.GitLabURL}
	r.Profile.Sources = &contract.Sources{Jira: ep, Writeback: true}
	if w.Matches(r) {
		t.Fatal("shared secret binding")
	}
	r.Profile.Sources.Jira.TokenEnv = "READ"
	c := Client{Endpoint: ep, Transport: transport(func(q *http.Request) (*http.Response, error) {
		u, p, _ := q.BasicAuth()
		if u != "user@example.org" || p != "secret" || !strings.HasPrefix(q.URL.Path, "/rest/api/3/") || q.Method != "GET" {
			t.Fatal(q.URL)
		}
		if strings.HasSuffix(q.URL.Path, "/transitions") {
			return reply(`{"transitions":[{"id":"7","to":{"id":"2"},"fields":{"resolution":{"required":true}}}]}`)
		}
		if strings.HasSuffix(q.URL.Path, "/comment") {
			return reply(`{"comments":[]}`)
		}
		return reply(`{"key":"T-1","id":"2","fields":{"status":{"id":"1"}}}`)
	})}
	if _, err := c.Pending(context.Background(), r, w, "progress"); err == nil {
		t.Fatal("missing required fields")
	}
	w.Progress.Fields = map[string]any{"resolution": map[string]string{"id": "3"}}
	m, err := c.Pending(context.Background(), r, w, "progress")
	if err != nil || m.Path != "/rest/api/3/issue/2/transitions" {
		t.Fatal(m, err)
	}
	m, err = c.Pending(context.Background(), r, w, "clarify")
	if err != nil || m.Body.(map[string]any)["body"].(map[string]any)["type"] != "doc" {
		t.Fatal(m, err)
	}
	r.Documents[0].ID = "3"
	if _, err = c.Pending(context.Background(), r, w, "progress"); err == nil {
		t.Fatal("changed issue ID")
	}
}
