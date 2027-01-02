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
	Writeback        bool              `json:"writeback,omitempty"`
	Related          bool              `json:"related,omitempty"`
	MaxRelated       int               `json:"max_related,omitempty"`
	BlockedBy        []string          `json:"blocked_by,omitempty"`
	RelatedProjects  []string          `json:"related_projects,omitempty"`
	Comments         bool              `json:"comments,omitempty"`
	MaxComments      int               `json:"max_comments,omitempty"`
	Discover         bool              `json:"discover_confluence,omitempty"`
	MaxPages         int               `json:"max_pages,omitempty"`
	AcceptanceFields []string          `json:"acceptance_fields,omitempty"`
	AcceptanceChecks map[string]string `json:"acceptance_checks,omitempty"`
	Jira             Endpoint          `json:"jira"`
	Confluence       *Endpoint         `json:"confluence,omitempty"`
	Pages            []string          `json:"page_ids,omitempty"`
}
type Document struct {
	Kind            string              `json:"kind,omitempty"`
	Relation        string              `json:"relation,omitempty"`
	Required        bool                `json:"required,omitempty"`
	Acceptance      map[string]string   `json:"acceptance,omitempty"`
	AcceptancePages map[string][]string `json:"acceptance_pages,omitempty"`
	ID              string              `json:"id"`
	URL             string              `json:"url"`
	Version         int                 `json:"version,omitempty"`
	Updated         string              `json:"updated"`
	Hash            string              `json:"sha256"`
	Body            string              `json:"body,omitempty"`
}
type Criterion struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Expected string `json:"expected"`
	Check    string `json:"check,omitempty"`
	Manual   bool   `json:"manual,omitempty"`
}
type Note struct {
	Pending    bool   `json:"pending,omitempty"`
	Category   string `json:"category,omitempty"`
	Suggestion bool   `json:"suggestion,omitempty"`
	Path       string `json:"path,omitempty"`
	Line       int    `json:"line,omitempty"`
	Project    int    `json:"project_id"`
	MR         int    `json:"mr_iid"`
	Discussion string `json:"discussion_id"`
	ID         int    `json:"note_id"`
	Author     int    `json:"author_id"`
	Hash       string `json:"body_hash"`
	SHA        string `json:"head_sha"`
	Text       string `json:"text"`
}

var customField = regexp.MustCompile("^customfield_[0-9]+$")

// Imported fields cannot nominate commands. Only the local profile can.
func (p *Profile) BindAcceptance(doc Document) error {
	if p.Sources == nil {
		return nil
	}
	s := p.Sources
	var criteria []Criterion
	for _, c := range p.Criteria {
		if !strings.HasPrefix(c.ID, "jira:") {
			criteria = append(criteria, c)
		}
	}
	if len(s.AcceptanceFields) == 0 {
		return nil
	}
	for _, field := range s.AcceptanceFields {
		text := strings.TrimSpace(doc.Acceptance[field])
		if text == "" {
			return fmt.Errorf("missing required Jira field %s", field)
		}
		if pages := doc.AcceptancePages[field]; len(pages) > 0 {
			text += "\nConfluence page IDs: " + strings.Join(pages, ", ")
		}
		check := s.AcceptanceChecks[field]
		criteria = append(criteria, Criterion{ID: "jira:" + field, Source: doc.URL + "#" + field, Expected: text, Check: check, Manual: check == ""})
	}
	p.Criteria = criteria
	return p.validateAutonomy()
}

var pageNumber = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

func (s Sources) Validate() error {
	if s.MaxRelated < 0 || s.MaxRelated > 8 || (!s.Related && (len(s.RelatedProjects) > 0 || len(s.BlockedBy) > 0)) {
		return fmt.Errorf("invalid related issue settings")
	}
	if s.MaxComments < 0 || s.MaxComments > 200 || s.MaxPages < 0 || s.MaxPages > 16 || s.Discover && s.Confluence == nil || s.MaxPages > 0 && len(s.Pages) > s.MaxPages || len(s.AcceptanceFields) > 16 {
		return fmt.Errorf("invalid import limits or Confluence endpoint")
	}
	for i, id := range s.AcceptanceFields {
		if !customField.MatchString(id) || slices.Contains(s.AcceptanceFields[:i], id) {
			return fmt.Errorf("invalid acceptance field %q", id)
		}
	}
	for field, check := range s.AcceptanceChecks {
		if !slices.Contains(s.AcceptanceFields, field) || check == "" {
			return fmt.Errorf("unknown acceptance mapping %q", field)
		}
	}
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
		for _, check := range p.Sources.AcceptanceChecks {
			if !slices.ContainsFunc(p.Checks.Required, func(c Command) bool { return c.ID == check && c.When == "" }) {
				return fmt.Errorf("unknown or conditional acceptance check %q", check)
			}
		}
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
	if p.Forge() != nil {
		f := p.Forge().Feedback
		switch f.Mode {
		case "", "commands":
		case "trusted", "suggest":
			if len(p.Forge().ReviewerIDs) == 0 {
				return fmt.Errorf("feedback needs reviewer_ids")
			}
		default:
			return fmt.Errorf("invalid feedback mode")
		}
		if f.MaxRepairs < 0 || f.MaxRepairs > 20 || f.Debounce < 0 || f.Debounce > 3600 {
			return fmt.Errorf("invalid feedback limits")
		}
		if n := p.Forge().WatchSeconds; n != 0 && (n < 15 || n > 86400 || len(p.Forge().ReviewerIDs) == 0) {
			return fmt.Errorf("watch_seconds requires reviewer_ids and 15..86400 seconds")
		}
		for _, id := range p.Forge().ReviewerIDs {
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
