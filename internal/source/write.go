package source

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"reviewloop/internal/contract"
)

const clarificationPrefix = "Zavod needs clarification. See the local run for details. [zavod-clarification:"

type HTTPError int

func (e HTTPError) Error() string { return fmt.Sprintf("source HTTP %d", e) }

type Transition struct {
	From   []string       `json:"from"`
	To     string         `json:"to"`
	ID     string         `json:"transition_id,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

// A route is loaded locally, outside run requests and agent snapshots.
type WriteRoute struct {
	Jira      contract.Endpoint `json:"jira"`
	Project   string            `json:"project"`
	GitLabURL string            `json:"gitlab_url"`
	GitLabID  int               `json:"gitlab_project_id"`
	Progress  *Transition       `json:"in_progress,omitempty"`
	Review    *Transition       `json:"review,omitempty"`
	Done      *Transition       `json:"done,omitempty"`
	Link      bool              `json:"link_mr,omitempty"`
	Clarify   bool              `json:"clarification_comment,omitempty"`
}

func (w WriteRoute) Validate() error {
	if err := (contract.Sources{Jira: w.Jira}).Validate(); err != nil {
		return err
	}
	if !issueKey.MatchString(w.Project+"-1") || w.GitLabID < 1 || contract.URL(w.GitLabURL) != nil || !strings.HasPrefix(w.GitLabURL, "https://") {
		return fmt.Errorf("invalid Jira write route")
	}
	for _, t := range []*Transition{w.Progress, w.Review, w.Done} {
		if t != nil && (len(t.From) == 0 || t.To == "" || slices.Contains(t.From, t.To) || slices.Contains(t.From, "")) {
			return fmt.Errorf("configure distinct from and to status IDs")
		}
	}
	return nil
}
func (w WriteRoute) Matches(r contract.Run) bool {
	s, g := r.Profile.Sources, r.Profile.GitLab
	if s == nil || g == nil || len(r.Documents) == 0 || !s.Writeback {
		return false
	}
	j := s.Jira
	return issueKey.MatchString(r.Key) && strings.HasPrefix(r.Key, w.Project+"-") && j.Edition == w.Jira.Edition && strings.TrimRight(j.URL, "/") == strings.TrimRight(w.Jira.URL, "/") && j.TokenEnv != w.Jira.TokenEnv &&
		r.Documents[0].URL == strings.TrimRight(j.URL, "/")+"/browse/"+r.Key && g.ProjectID == w.GitLabID && strings.TrimRight(w.GitLabURL, "/") == strings.TrimRight(g.BaseURL, "/")
}

// Mutation first reads the remote state. An empty path means the effect
// already exists. The controller persists intent before calling Apply.
type Mutation struct {
	Path string
	Body any
}

func (c Client) Apply(ctx context.Context, m Mutation) error {
	if m.Path == "" || m.Body == nil {
		return fmt.Errorf("empty Jira mutation")
	}
	return c.request(ctx, m.Path, m.Body, nil)
}
func (c Client) Pending(ctx context.Context, r contract.Run, w WriteRoute, kind string) (Mutation, error) {
	var none Mutation
	if !w.Matches(r) || c.Endpoint != w.Jira {
		return none, fmt.Errorf("Jira route mismatch")
	}
	base := c.API() + "/issue/" + r.Key
	var issue struct {
		ID, Key string
		Fields  struct{ Status struct{ ID string } }
	}
	if err := c.get(ctx, base+"?fields=status", &issue); err != nil {
		return none, err
	}
	if issue.ID != r.Documents[0].ID || issue.Key != r.Key {
		return none, fmt.Errorf("Jira identity changed")
	}
	// Address subsequent reads and writes by stable issue ID.
	if !validPage.MatchString(issue.ID) {
		return none, fmt.Errorf("invalid numeric Jira ID")
	}
	base = c.API() + "/issue/" + issue.ID
	switch kind {
	case "link":
		p := r.Publication
		if p == nil || p.MRIID < 1 || contract.URL(p.MRURL) != nil || !strings.HasPrefix(p.MRURL, strings.TrimRight(w.GitLabURL, "/")+"/") {
			return none, fmt.Errorf("unexpected MR URL")
		}
		id := fmt.Sprintf("system=%s&project=%d&mr=%d", strings.TrimRight(w.GitLabURL, "/"), w.GitLabID, p.MRIID)
		var links []struct {
			GlobalID string
			Object   struct{ URL string }
		}
		if err := c.get(ctx, base+"/remotelink", &links); err != nil {
			return none, err
		}
		for _, l := range links {
			if l.GlobalID == id && l.Object.URL == p.MRURL {
				return none, nil
			}
		}
		return Mutation{base + "/remotelink", map[string]any{"globalId": id, "object": map[string]string{"url": p.MRURL, "title": fmt.Sprintf("GitLab MR !%d", p.MRIID)}}}, nil
	case "clarify":
		marker := clarificationPrefix + r.ID + ":" + r.InputVersion + "]"
		var comments struct{ Comments []jiraComment }
		if err := c.get(ctx, base+"/comment?orderBy=-created&maxResults=100", &comments); err != nil {
			return none, err
		}
		for _, n := range comments.Comments {
			if strings.Contains(render(n.Body), marker) {
				return none, nil
			}
		}
		msg := marker
		var body any = msg
		if w.Jira.Edition == "cloud" {
			body = map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]string{"type": "text", "text": msg}}}}}
		}
		return Mutation{base + "/comment", map[string]any{"body": body}}, nil
	}
	t := map[string]*Transition{"progress": w.Progress, "review": w.Review, "done": w.Done}[kind]
	if t == nil {
		return none, fmt.Errorf("unknown transition")
	}
	status := issue.Fields.Status.ID
	if status == t.To {
		return none, nil
	}
	if !slices.Contains(t.From, status) {
		return none, fmt.Errorf("unexpected current workflow status")
	}
	var choices struct {
		Transitions []struct {
			ID     string
			To     struct{ ID string }
			Fields map[string]struct {
				Required        bool
				HasDefaultValue bool
			}
		}
	}
	if err := c.get(ctx, base+"/transitions?expand=transitions.fields", &choices); err != nil {
		return none, err
	}
	id := ""
	for _, v := range choices.Transitions {
		if v.To.ID != t.To || t.ID != "" && v.ID != t.ID {
			continue
		}
		if id != "" || v.ID == "" {
			return none, fmt.Errorf("ambiguous workflow transition")
		}
		for field, spec := range v.Fields {
			if spec.Required && !spec.HasDefaultValue && t.Fields[field] == nil {
				return none, fmt.Errorf("required transition field missing")
			}
		}
		id = v.ID
	}
	if id == "" {
		return none, fmt.Errorf("workflow transition unavailable")
	}
	payload := map[string]any{"transition": map[string]string{"id": id}}
	if len(t.Fields) > 0 {
		payload["fields"] = t.Fields
	}
	return Mutation{base + "/transitions", payload}, nil
}
