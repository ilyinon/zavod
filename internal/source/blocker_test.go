package source

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestForeignBlockerRequiresPermission(t *testing.T) {
	t.Setenv("SOURCE", "token")
	s := contract.Sources{Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "SOURCE"}, Related: true}
	reads := 0
	tr := transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/A-1") {
			return reply(`{"id":"1","key":"A-1","fields":{"summary":"primary","updated":"now","issuelinks":[{"type":{"inward":"is blocked by"},"inwardIssue":{"key":"DB-2","fields":{"status":{"statusCategory":{"key":"new"}}}}}]}}`)
		}
		if strings.HasSuffix(r.URL.Path, "/DB-2") {
			reads++
			return reply(`{"id":"2","key":"DB-2","fields":{"summary":"base","updated":"now","status":{"statusCategory":{"key":"new"}}}}`)
		}
		t.Fatal("unexpected path", r.URL)
		return nil, nil
	})
	for _, projects := range [][]string{nil, {"DB"}} {
		s.RelatedProjects = projects
		_, err := loadContext(context.Background(), s, tr, "A-1")
		want := "dependency_unverified"
		if len(projects) > 0 {
			want = "dependency_blocked"
		}
		var failure *contract.Error
		if !errors.As(err, &failure) || failure.Code != want || reads != len(projects) {
			t.Fatalf("projects=%v reads=%d err=%v", projects, reads, err)
		}
	}
}
