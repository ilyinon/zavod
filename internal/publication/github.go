package publication

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"reviewloop/internal/contract"
)

type github struct{ c *Client }

func repoPath(g *contract.GitLab) string { return "/repos/" + g.GitHub.Repository }
func (h github) call(ctx context.Context, g *contract.GitLab, path string, body, out any) error {
	method := "GET"
	var buf bytes.Buffer
	if body != nil {
		method = "POST"
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return err
		}
	}
	token := os.Getenv(g.AuthEnv)
	if token == "" {
		return fmt.Errorf("missing %s", g.AuthEnv)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := h.c.Store.Fault.HTTP("github"+path, h.c.HTTP, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("GitHub HTTP %d", resp.StatusCode)
		if method == "GET" && (resp.StatusCode == 429 || resp.StatusCode >= 500) {
			return contract.Fail("ci_transient", msg)
		}
		return fmt.Errorf("%s", msg)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil {
		return err
	}
	if len(data) > 8<<20 {
		return fmt.Errorf("GitHub response exceeds limit")
	}
	return json.Unmarshal(data, out)
}

func (h github) identity(ctx context.Context, g *contract.GitLab) (int, string, error) {
	var u struct{ ID int }
	if err := h.call(ctx, g, "/user", nil, &u); err != nil {
		return 0, "", err
	}
	var repo struct {
		FullName string `json:"full_name"`
		Clone    string `json:"clone_url"`
	}
	if err := h.call(ctx, g, repoPath(g), nil, &repo); err != nil {
		return 0, "", err
	}
	if !strings.EqualFold(repo.FullName, g.GitHub.Repository) || repo.Clone != "https://github.com/"+repo.FullName+".git" {
		return 0, "", fmt.Errorf("GitHub repository changed")
	}
	return u.ID, repo.Clone, nil
}
func (h github) branch(ctx context.Context, g *contract.GitLab, name string) (string, error) {
	var b struct {
		Name   string
		Commit struct{ SHA string }
	}
	if err := h.call(ctx, g, repoPath(g)+"/branches/"+url.PathEscape(name), nil, &b); err != nil {
		return "", err
	}
	if b.Name != name || b.Commit.SHA == "" {
		return "", contract.Fail("evidence_stale", "invalid GitHub branch")
	}
	return b.Commit.SHA, nil
}

type ghRef struct {
	SHA, Ref string
	Repo     struct {
		FullName string `json:"full_name"`
	}
}
type pull struct {
	Number        int
	Node          string `json:"node_id"`
	URL           string `json:"html_url"`
	Head, Base    ghRef
	Title, State  string
	Draft, Merged bool
	User          struct{ ID int }
	Mergeable     *bool
	MergeState    string `json:"mergeable_state"`
}

func (p pull) convert(g *contract.GitLab) (MR, error) {
	name := g.GitHub.Repository
	if !strings.EqualFold(p.Head.Repo.FullName, name) || !strings.EqualFold(p.Base.Repo.FullName, name) || p.Number < 1 || !strings.EqualFold(p.URL, fmt.Sprintf("https://github.com/%s/pull/%d", name, p.Number)) {
		return MR{}, contract.Fail("evidence_stale", "foreign GitHub pull request")
	}
	m := MR{IID: p.Number, NodeID: p.Node, Title: p.Title, URL: p.URL, Source: p.Head.Ref, Target: p.Base.Ref, SHA: p.Head.SHA, State: p.State, Draft: p.Draft}
	m.Author.ID = p.User.ID
	if p.State == "open" {
		m.State = "opened"
	} else if p.State == "closed" && p.Merged {
		m.State = "merged"
	}
	switch {
	case p.Mergeable == nil || p.MergeState == "unknown":
		m.MergeStatus = "checking"
	case !*p.Mergeable:
		m.MergeStatus = "conflict"
	case p.Draft:
		m.MergeStatus = "draft"
	case p.MergeState == "clean" || p.MergeState == "has_hooks":
		m.MergeStatus = "mergeable"
	default:
		m.MergeStatus = "checking"
	}
	return m, nil
}
func (h github) list(ctx context.Context, g *contract.GitLab, branch, state string, out *[]MR) error {
	if state == "opened" {
		state = "open"
	}
	owner, _, _ := strings.Cut(g.GitHub.Repository, "/")
	params := url.Values{"head": {owner + ":" + branch}, "state": {state}, "base": {g.TargetBranch}}
	var list []pull
	if err := h.call(ctx, g, repoPath(g)+"/pulls?"+params.Encode(), nil, &list); err != nil {
		return err
	}
	for _, p := range list {
		m, err := p.convert(g)
		if err != nil {
			return err
		}
		*out = append(*out, m)
	}
	return nil
}
func (h github) get(ctx context.Context, g *contract.GitLab, id int, out *MR) error {
	var p pull
	if err := h.call(ctx, g, repoPath(g)+"/pulls/"+strconv.Itoa(id), nil, &p); err != nil {
		return err
	}
	m, err := p.convert(g)
	*out = m
	return err
}
func (h github) create(ctx context.Context, g *contract.GitLab, r contract.Run, body string, out *MR) error {
	var p pull
	if err := h.call(ctx, g, repoPath(g)+"/pulls", map[string]any{"title": r.Key, "head": r.Branch, "base": g.TargetBranch, "body": body, "draft": true}, &p); err != nil {
		return err
	}
	m, err := p.convert(g)
	*out = m
	return err
}
func (h github) draft(ctx context.Context, g *contract.GitLab, mr MR, draft bool) error {
	if mr.NodeID == "" {
		return fmt.Errorf("missing PR node id")
	}
	mutation := "markPullRequestReadyForReview"
	if draft {
		mutation = "convertPullRequestToDraft"
	}
	query := "mutation($id:ID!){" + mutation + "(input:{pullRequestId:$id}){pullRequest{id isDraft}}}"
	var result struct {
		Errors []json.RawMessage
		Data   map[string]struct {
			PullRequest struct {
				ID      string
				IsDraft *bool
			}
		}
	}
	if err := h.call(ctx, g, "/graphql", map[string]any{"query": query, "variables": map[string]string{"id": mr.NodeID}}, &result); err != nil {
		return err
	}
	pr := result.Data[mutation].PullRequest
	if len(result.Errors) > 0 || pr.ID != mr.NodeID || pr.IsDraft == nil || *pr.IsDraft != draft {
		return fmt.Errorf("GitHub draft transition unconfirmed")
	}
	return nil
}

type ghComment struct {
	ID, Line   int
	Body, Path string
	Commit     string `json:"commit_id"`
	Created    string `json:"created_at"`
	Updated    string `json:"updated_at"`
	User       struct {
		ID   int
		Type string
	}
}

func (h github) threads(ctx context.Context, g *contract.GitLab, id int) ([]discussion, error) {
	var all []discussion
	for _, kind := range []string{"issues", "pulls"} {
		for page := 1; ; page++ {
			if page > 20 {
				return nil, fmt.Errorf("too many GitHub comment pages")
			}
			var comments []ghComment
			path := fmt.Sprintf("%s/%s/%d/comments?per_page=100&page=%d", repoPath(g), kind, id, page)
			if err := h.call(ctx, g, path, nil, &comments); err != nil {
				return nil, err
			}
			for _, v := range comments {
				n := reviewNote{ID: v.ID, Body: v.Body, Created: v.Created, Updated: v.Updated}
				n.Author.ID = v.User.ID
				n.Author.Bot = v.User.Type != "User"
				if kind == "pulls" {
					n.Position = &position{SHA: v.Commit, Path: v.Path, Line: v.Line}
				}
				all = append(all, discussion{ID: kind + "-" + strconv.Itoa(v.ID), Notes: []reviewNote{n}})
			}
			if len(comments) < 100 {
				break
			}
		}
	}
	return all, nil
}

// Issue reads a bounded, untrusted snapshot. No Issue mutations are performed.
func (c *Client) Issue(ctx context.Context, p contract.Profile, number int) (string, error) {
	if p.GitHub == nil || number < 1 {
		return "", fmt.Errorf("expected GitHub profile and positive issue number")
	}
	if err := p.Validate(false); err != nil {
		return "", err
	}
	g := p.Forge()
	var issue struct {
		Number      int
		Title, Body string
		PullRequest *json.RawMessage `json:"pull_request"`
	}
	if err := (github{c}).call(ctx, g, repoPath(g)+"/issues/"+strconv.Itoa(number), nil, &issue); err != nil {
		return "", err
	}
	if issue.Number != number || issue.PullRequest != nil || issue.Title == "" {
		return "", fmt.Errorf("invalid GitHub issue")
	}
	return fmt.Sprintf("https://github.com/%s/issues/%d\n%s\n%s", g.GitHub.Repository, number, issue.Title, issue.Body), nil
}
