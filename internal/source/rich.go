package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
)

func (c Client) API() string {
	if c.Endpoint.Edition == "cloud" {
		return "/rest/api/3"
	}
	return "/rest/api/2"
}

func render(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	b, _ := json.Marshal(v)
	if string(b) == "[]" || string(b) == "{}" {
		return ""
	}
	return string(b)
}

type jiraComment struct {
	ID, Updated string
	Body        any
	Author      struct{ DisplayName string }
}

func (c Client) comments(ctx context.Context, key string, limit int) (string, error) {
	var b strings.Builder
	start, included := 0, 0
	seen := map[string]bool{}
	for included < limit {
		if start > limit+200 {
			return "", fmt.Errorf("excessive clarification comments")
		}
		var page struct {
			StartAt, Total int
			Comments       []jiraComment
		}
		path := fmt.Sprintf("%s/issue/%s/comment?startAt=%d&maxResults=%d&orderBy=-created", c.API(), key, start, limit-included)
		if err := c.get(ctx, path, &page); err != nil {
			return "", err
		}
		if page.StartAt != start || len(page.Comments) == 0 && start < page.Total {
			return "", fmt.Errorf("incomplete comment page")
		}
		for _, n := range page.Comments {
			if n.ID == "" || seen[n.ID] {
				return "", fmt.Errorf("duplicate or missing comment ID")
			}
			seen[n.ID] = true
			if strings.Contains(render(n.Body), clarificationPrefix) {
				start++
				continue
			}
			fmt.Fprintf(&b, "\n\nJira comment %s by %s (%s)\n%s", n.ID, n.Author.DisplayName, n.Updated, render(n.Body))
			start++
			included++
			if included == limit {
				break
			}
		}
		if start >= page.Total {
			break
		}
	}
	return b.String(), nil
}

func loadContext(ctx context.Context, s contract.Sources, transport http.RoundTripper, key string) ([]contract.Document, error) {
	if !issueKey.MatchString(key) {
		return nil, fmt.Errorf("invalid Jira key")
	}
	c := Client{s.Jira, transport}
	fields := append([]string{"summary", "description", "updated", "priority", "issuetype", "components"}, s.AcceptanceFields...)
	if s.Related {
		fields = append(fields, "issuelinks", "parent", "subtasks")
	}
	var x struct {
		ID, Key string
		Fields  map[string]any
	}
	path := c.API() + "/issue/" + key
	if err := c.get(ctx, path+"?fields="+url.QueryEscape(strings.Join(fields, ",")), &x); err != nil {
		return nil, err
	}
	summary, updated := render(x.Fields["summary"]), render(x.Fields["updated"])
	if !strings.EqualFold(x.Key, key) || summary == "" {
		return nil, fmt.Errorf("unexpected Jira issue")
	}
	text := summary + "\n\n" + render(x.Fields["description"])
	for _, name := range []string{"issuetype", "priority", "components"} {
		if value := render(x.Fields[name]); value != "" {
			text += "\n" + name + " " + value
		}
	}
	acceptance := map[string]string{}
	for _, field := range s.AcceptanceFields {
		value := process.Redact(render(x.Fields[field]), []string{os.Getenv(s.Jira.TokenEnv)})
		if value == "" {
			return nil, fmt.Errorf("missing required Jira field %s", field)
		}
		acceptance[field] = value
		text += "\n\nRequired " + field + "\n" + value
	}
	if s.Comments {
		limit := s.MaxComments
		if limit == 0 {
			limit = 50
		}
		comments, err := c.comments(ctx, key, limit)
		if err != nil {
			return nil, err
		}
		text += comments
	}
	issue, err := c.document(x.ID, "/browse/"+x.Key, updated, text, 0)
	if err != nil {
		return nil, err
	}
	if len(acceptance) > 0 {
		issue.Acceptance = acceptance
	}
	issue.Kind = "issue"
	issue.Required = true
	docs := []contract.Document{issue}
	size := len(issue.Body)
	if s.Related {
		linked, err := c.related(ctx, s, x.Key, x.Fields)
		if err != nil {
			return nil, err
		}
		for _, d := range linked {
			size += len(d.Body)
			if size > 1<<20 {
				return nil, fmt.Errorf("source selection exceeds 1 MiB")
			}
			docs = append(docs, d)
			text += "\n" + d.Body
		}
	}
	if s.Confluence == nil {
		return docs, nil
	}
	wiki := Client{*s.Confluence, transport}
	ids := slices.Clone(s.Pages)
	if s.Discover {
		var remote []struct{ Object struct{ URL string } }
		if err := c.get(ctx, path+"/remotelink", &remote); err != nil {
			return nil, err
		}
		for _, r := range remote {
			text += "\n" + r.Object.URL
		}
		limit := s.MaxPages
		if limit == 0 {
			limit = max(10, len(ids))
		}
		ids, err = wiki.discover(ctx, text, ids, limit)
		if err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		page, err := wiki.Page(ctx, id)
		if err != nil {
			return nil, err
		}
		page.Kind = "page"
		page.Required = slices.Contains(s.Pages, id)
		size += len(page.Body)
		if size > 1<<20 {
			return nil, fmt.Errorf("source selection exceeds 1 MiB")
		}
		docs = append(docs, page)
	}
	return docs, nil
}
