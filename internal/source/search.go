package source

import (
	"context"
	"fmt"
	"log"
	"time"
)

type Throttled struct{ Wait time.Duration }

func (*Throttled) Error() string { return "Jira rate limited" }

type IssueHit struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

// Walk pages without mutating Jira. The admission callback can stop the scan
// when the queue fills. Repeated cursors and excessively broad queries fail.
func (c Client) Search(ctx context.Context, jql string, accept func(IssueHit) error) error {
	cloud := c.Endpoint.Edition == "cloud"
	path := c.API() + "/search"
	if cloud {
		path += "/jql"
	}
	start, cursor := 0, ""
	seen := map[string]bool{}
	for range 100 {
		query := map[string]any{"jql": jql, "fields": []string{"summary"}, "maxResults": 50}
		if cloud {
			if cursor != "" {
				query["nextPageToken"] = cursor
			}
		} else {
			query["startAt"] = start
		}
		var page struct {
			Issues         []IssueHit
			Total, StartAt int
			NextPageToken  string
			IsLast         bool
		}
		if err := c.request(ctx, path, query, &page); err != nil {
			return err
		}
		if !cloud && page.StartAt != start {
			return fmt.Errorf("unexpected search offset")
		}
		for _, hit := range page.Issues {
			if !issueKey.MatchString(hit.Key) || hit.ID == "" {
				log.Print("Skipping malformed Jira search hit")
				continue
			}
			if err := accept(hit); err != nil {
				return err
			}
		}
		if cloud {
			cursor = page.NextPageToken
			if page.IsLast || cursor == "" {
				return nil
			}
			if seen[cursor] {
				return fmt.Errorf("repeated Jira cursor")
			}
			seen[cursor] = true
		} else {
			start += len(page.Issues)
			if start >= page.Total {
				return nil
			}
			if len(page.Issues) == 0 {
				return fmt.Errorf("incomplete Jira page")
			}
		}
	}
	return fmt.Errorf("JQL exceeds 100 pages, narrow the query")
}
