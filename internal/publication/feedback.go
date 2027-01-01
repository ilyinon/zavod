package publication

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

type discussion struct {
	ID    string
	Notes []struct {
		ID                           int
		Created                      string `json:"created_at"`
		Updated                      string `json:"updated_at"`
		Body                         string
		System, Resolved, Resolvable bool
		Author                       struct {
			ID  int
			Bot bool
		}
		Position *struct {
			SHA     string `json:"head_sha"`
			Path    string `json:"new_path"`
			Line    int    `json:"new_line"`
			OldPath string `json:"old_path"`
			OldLine int    `json:"old_line"`
		}
	}
}

var unsafeRequest = regexp.MustCompile(`(?i)(ignore .*instructions|credential|secret|token|password|парол|токен|секрет|инструкц|curl |https?://|deploy|депло|доступ|добавим|новый api|new (feature|api)|merge |publish|объедини|отправь)`)
var repairRequest = regexp.MustCompile(`(?i)^(please |пожалуйста,? )?(fix |handle |add (a |the )?(test|guard)|rename |extract |remove |исправ|поправ|добавь (тест|провер|обработ)|вынеси |переименуй |убери |здесь возможна гонка|возможна гонка|data race|race condition)`)

func classify(text string) string {
	v := strings.ToLower(strings.TrimSpace(text))
	switch strings.TrimRight(v, "!. ") {
	case "lgtm", "ок", "окей", "ok", "спасибо", "approved", "thanks", "👍":
		return ""
	}
	if unsafeRequest.MatchString(v) {
		return "scope"
	}
	if strings.Contains(v, "?") {
		return "question"
	}
	if repairRequest.MatchString(v) {
		return "repair"
	}
	return "review"
}

const (
	feedbackBatchSize = 16
	maxNoteBytes      = 8192
	MaxRepairBytes    = feedbackBatchSize * maxNoteBytes
)

// Only an authorized current command or a narrow, current repair request
// can reopen a run. Ambiguous comments go to manual review.
func (c *Client) Feedback(ctx context.Context, r contract.Run) ([]contract.Note, error) {
	p, g := r.Publication, r.Profile.GitLab
	if p == nil || g == nil || len(g.ReviewerIDs) == 0 || r.CandidateSHA == "" || p.CandidateSHA != r.CandidateSHA {
		return nil, fmt.Errorf("feedback disabled or stale")
	}
	if _, err := c.readMR(ctx, r, p); err != nil {
		return nil, err
	}
	threads, err := pages[discussion](ctx, c, g, projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID)+"/discussions")
	if err != nil {
		return nil, err
	}
	sha, err := c.branch(ctx, g, r.Branch)
	if err != nil {
		return nil, err
	}
	if sha != r.CandidateSHA {
		return nil, contract.Fail("evidence_stale", "source branch changed during feedback read")
	}
	seen := map[string]bool{}
	key := func(n contract.Note) string {
		return contract.Digest([]any{n.Project, n.MR, n.Discussion, n.ID, n.Hash})
	}
	for _, n := range r.Notes {
		seen[key(n)] = true
	}
	policy := g.Feedback
	deliveredAt, _ := time.Parse(time.RFC3339Nano, r.DeliveryTime())
	var latest time.Time
	var notes []contract.Note
	limit := feedbackBatchSize
	overflow := false
	for _, d := range threads {
		if d.ID == "" || len(d.Notes) == 0 || d.Notes[0].Resolved {
			continue
		}
		for _, n := range d.Notes {
			if n.ID < 1 || n.System || n.Resolved || n.Author.Bot || n.Author.ID == p.UserID || !slices.Contains(g.ReviewerIDs, n.Author.ID) {
				continue
			}
			if n.Position != nil && n.Position.SHA != sha {
				continue
			}
			text, explicit := strings.CutPrefix(n.Body, "/zavod fix "+sha+" ")
			if strings.TrimSpace(text) == "" {
				continue
			}
			category := "command"
			created, _ := time.Parse(time.RFC3339Nano, n.Created)
			updated, _ := time.Parse(time.RFC3339Nano, n.Updated)
			if created.After(updated) {
				updated = created
			}
			suggestion := policy.Mode == "suggest"
			if !explicit {
				if policy.Mode != "trusted" && policy.Mode != "suggest" || strings.HasPrefix(strings.TrimSpace(text), "/") {
					continue
				}
				category = classify(text)
				if category == "" {
					continue
				}
				suggestion = suggestion || category != "repair"
				// Never promote historical, unpositioned notes when the branch advances.
				if n.Position == nil {
					if deliveredAt.IsZero() || created.IsZero() || created.Before(deliveredAt) {
						suggestion = true
					}
				}
			}
			if len(text) > maxNoteBytes {
				category, suggestion, text = "oversized", true, "Review this oversized comment in GitLab."
			}
			entry := contract.Note{Category: category, Suggestion: suggestion, Project: g.ProjectID, MR: p.MRIID, Discussion: d.ID, ID: n.ID, Author: n.Author.ID, Hash: contract.Hash([]byte(n.Body)), SHA: sha, Text: process.Redact(text, workspace.Secrets(r.Profile))}
			if !seen[key(entry)] {
				// Apply the quiet period across the entire discussion set.
				if !suggestion && updated.After(latest) {
					latest = updated
				}
				if len(notes) >= limit {
					overflow = true
					continue
				}
				if n.Position != nil {
					entry.Path, entry.Line = n.Position.Path, n.Position.Line
					if entry.Path == "" {
						entry.Path, entry.Line = n.Position.OldPath, n.Position.OldLine
					}
				}
				// Suggestions can wait for another poll. Capture adjacent
				// repair batches in this snapshot before a push changes SHA.
				if !entry.Suggestion {
					limit = 8 * feedbackBatchSize
				}
				notes = append(notes, entry)
				seen[key(entry)] = true
			}
		}
	}
	delay := policy.Debounce
	if delay == 0 && policy.Mode == "trusted" {
		delay = 120
	}
	if delay > 0 && !latest.IsZero() && time.Since(latest) < time.Duration(delay)*time.Second {
		return nil, contract.Fail("no_feedback", "Waiting for review batch")
	}
	if len(notes) == 0 {
		return nil, contract.Fail("no_feedback", "No new authorized feedback for this SHA")
	}
	// Do not advance the branch while unrecorded notes would go stale.
	// Drain oversized discussions as bounded, visible manual-review pages.
	if overflow && limit > feedbackBatchSize {
		notes = notes[:feedbackBatchSize]
		for i := range notes {
			if !notes[i].Suggestion {
				notes[i].Suggestion = true
				notes[i].Category = "repair_limit"
			}
		}
	}
	return notes, nil
}
