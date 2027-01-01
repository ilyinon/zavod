package contract

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

type Endpoint struct {
	URL      string `json:"url"`
	Edition  string `json:"edition"`
	TokenEnv string `json:"token_env"`
	EmailEnv string `json:"email_env,omitempty"`
}
type Sources struct {
	Jira       Endpoint  `json:"jira"`
	Confluence *Endpoint `json:"confluence,omitempty"`
	Pages      []string  `json:"page_ids,omitempty"`
}
type Document struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Version int    `json:"version,omitempty"`
	Updated string `json:"updated"`
	Hash    string `json:"sha256"`
	Body    string `json:"body,omitempty"`
}
type Criterion struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Expected string `json:"expected"`
	Check    string `json:"check,omitempty"`
	Manual   bool   `json:"manual,omitempty"`
}
type Note struct {
	Project    int    `json:"project_id"`
	MR         int    `json:"mr_iid"`
	Discussion string `json:"discussion_id"`
	ID         int    `json:"note_id"`
	Author     int    `json:"author_id"`
	Hash       string `json:"body_hash"`
	SHA        string `json:"head_sha"`
	Text       string `json:"text"`
}

var pageNumber = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

func (s Sources) Validate() error {
	endpoints := []Endpoint{s.Jira}
	if s.Confluence != nil {
		endpoints = append(endpoints, *s.Confluence)
	}
	if len(s.Pages) > 16 || len(s.Pages) > 0 && s.Confluence == nil {
		return fmt.Errorf("invalid Confluence selection")
	}
	for i, id := range s.Pages {
		if !pageNumber.MatchString(id) || slices.Contains(s.Pages[:i], id) {
			return fmt.Errorf("invalid page ID")
		}
	}
	for _, ep := range endpoints {
		if URL(ep.URL) != nil || !strings.HasPrefix(ep.URL, "https://") || ep.TokenEnv == "" || ep.Edition != "cloud" && ep.Edition != "dc" || ep.Edition == "cloud" && ep.EmailEnv == "" {
			return fmt.Errorf("invalid HTTPS source or credentials configuration")
		}
	}
	return nil
}
func (p Profile) validateAutonomy() error {
	if p.Sources != nil {
		if err := p.Sources.Validate(); err != nil {
			return err
		}
	}
	if p.Route != "" && p.Route != "fast" && p.Route != "standard" && p.Route != "deep" {
		return fmt.Errorf("unknown review route")
	}
	if p.RegressionPackage != "" && (!fs.ValidPath(p.RegressionPackage) || strings.ContainsAny(p.RegressionPackage, "\\\n\r")) {
		return fmt.Errorf("invalid regression_package")
	}
	if p.Limits.ActiveSeconds < 0 || p.Limits.ActiveSeconds > 31536000 || p.Limits.InfraRetries < 0 || p.Limits.InfraRetries > 5 {
		return fmt.Errorf("invalid active time or retry budget")
	}
	if p.Limits.WallSeconds < 0 || p.Limits.WallSeconds > 31536000 || p.Limits.CostUSD < 0 || p.Limits.CIRepairs < 0 {
		return fmt.Errorf("invalid execution limits")
	}
	if p.GitLab != nil {
		if n := p.GitLab.WatchSeconds; n != 0 && (n < 15 || n > 86400 || len(p.GitLab.ReviewerIDs) == 0) {
			return fmt.Errorf("watch_seconds requires reviewer_ids and 15..86400 seconds")
		}
		for _, id := range p.GitLab.ReviewerIDs {
			if id < 1 {
				return fmt.Errorf("invalid reviewer ID")
			}
		}
	}
	ids := map[string]bool{}
	for _, c := range p.Criteria {
		if strings.TrimSpace(c.ID) == "" || ids[c.ID] || strings.TrimSpace(c.Source) == "" || strings.TrimSpace(c.Expected) == "" || c.Manual != (c.Check == "") {
			return fmt.Errorf("invalid criterion %q", c.ID)
		}
		ids[c.ID] = true
		if !c.Manual && !slices.ContainsFunc(p.Checks.Required, func(cmd Command) bool { return cmd.ID == c.Check && cmd.When == "" }) {
			return fmt.Errorf("criterion %q needs a required check", c.ID)
		}
	}
	if p.Execution.Mode == "docker" {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$`).MatchString(p.Execution.Image) || len(p.Execution.SecretEnv) != 0 {
			return fmt.Errorf("Docker checks require a pinned image and no secret_env")
		}
		for k := range p.Execution.Env {
			if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(k) {
				return fmt.Errorf("invalid Docker environment variable")
			}
		}
	}
	return nil
}
