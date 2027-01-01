package source

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestRelatedDirectionAndScope(t *testing.T) {
	t.Setenv("SOURCE", "token")
	s := contract.Sources{Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "SOURCE"}, Related: true}
	state := "new"
	tr := transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/A-1"):
			return reply(`{"id":"1","key":"A-1","fields":{"summary":"primary","updated":"now","parent":{"key":"A-2"},"subtasks":[{"key":"A-3"},{"key":"A-1"}],"issuelinks":[{"type":{"inward":"is blocked by"},"inwardIssue":{"key":"A-2"}},{"type":{"outward":"blocks"},"outwardIssue":{"key":"A-3"}},{"outwardIssue":{"key":"OTHER-1"}}]}}`)
		case strings.HasSuffix(r.URL.Path, "/A-2"):
			return reply(`{"id":"2","key":"A-2","fields":{"summary":"base","updated":"old","status":{"statusCategory":{"key":"` + state + `"}}}}`)
		case strings.HasSuffix(r.URL.Path, "/A-3"):
			return reply(`{"id":"3","key":"A-3","fields":{"summary":"child","updated":"now"}}`)
		default:
			t.Fatalf("followed unapproved project or recursive link: %v", r.URL)
			return nil, nil
		}
	})
	if _, err := loadContext(context.Background(), s, tr, "A-1"); err == nil || !strings.Contains(err.Error(), "A-2") {
		t.Fatal(err)
	}
	state = "done"
	docs, err := loadContext(context.Background(), s, tr, "A-1")
	if err != nil || len(docs) != 3 || !docs[1].Required || docs[1].Relation != "is blocked by, parent" || docs[2].Relation != "blocks, subtask" {
		t.Fatal(docs, err)
	}
	old := docs[0]
	docs[0].Updated = "later"
	if !SameContent(docs[:1], []contract.Document{old}) {
		t.Fatal("status update triggered replan")
	}
	docs[0].Hash = "different"
	if SameContent(docs[:1], []contract.Document{old}) {
		t.Fatal("missed content change")
	}
	s.MaxRelated = 1
	if _, err := loadContext(context.Background(), s, tr, "A-1"); err == nil {
		t.Fatal("excessive scope")
	}
}
