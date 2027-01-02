package publication

import (
	"context"
	"net/url"
	"reviewloop/internal/contract"
	"strconv"
	"strings"
)

// A forge owns the remote identity and draft primitives. The engine owns
// leases, push intent, readback, cancellation and final evidence.
type forge interface {
	identity(context.Context, *contract.GitLab) (int, string, error)
	branch(context.Context, *contract.GitLab, string) (string, error)
	list(context.Context, *contract.GitLab, string, string, *[]MR) error
	create(context.Context, *contract.GitLab, contract.Run, string, *MR) error
	get(context.Context, *contract.GitLab, int, *MR) error
	draft(context.Context, *contract.GitLab, MR, bool) error
	threads(context.Context, *contract.GitLab, int) ([]discussion, error)
}

func (c *Client) backend(g *contract.GitLab) forge {
	if g.GitHub != nil {
		return github{c}
	}
	return c
}
func (c *Client) get(ctx context.Context, g *contract.GitLab, id int, out *MR) error {
	return c.request(ctx, g, "GET", projectPath(g)+"/merge_requests/"+strconv.Itoa(id)+"?with_merge_status_recheck=true", nil, out)
}
func (c *Client) create(ctx context.Context, g *contract.GitLab, r contract.Run, body string, out *MR) error {
	return c.request(ctx, g, "POST", projectPath(g)+"/merge_requests", map[string]any{"source_branch": r.Branch, "target_branch": g.TargetBranch, "title": "Draft: " + r.Key, "description": body}, out)
}
func (c *Client) draft(ctx context.Context, g *contract.GitLab, mr MR, draft bool) error {
	title := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(mr.Title, "Draft:"), "WIP:"))
	if draft {
		title = "Draft: " + mr.Title
	}
	return c.request(ctx, g, "PUT", projectPath(g)+"/merge_requests/"+strconv.Itoa(mr.IID), map[string]any{"title": title}, nil)
}
func (c *Client) threads(ctx context.Context, g *contract.GitLab, id int) ([]discussion, error) {
	return pages[discussion](ctx, c, g, projectPath(g)+"/merge_requests/"+strconv.Itoa(id)+"/discussions")
}
func (c *Client) list(ctx context.Context, g *contract.GitLab, branch, state string, out *[]MR) error {
	query := "?scope=all&state=" + state + "&source_branch=" + url.QueryEscape(branch) + "&target_branch=" + url.QueryEscape(g.TargetBranch)
	return c.request(ctx, g, "GET", projectPath(g)+"/merge_requests"+query, nil, out)
}
