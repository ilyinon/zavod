package publication

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

type discussion struct {
	ID    string
	Notes []struct {
		ID                           int
		Body                         string
		System, Resolved, Resolvable bool
		Author                       struct {
			ID  int
			Bot bool
		}
		Position *struct {
			SHA string `json:"head_sha"`
		}
	}
}

// Feedback accepts only explicit commands bound to the current source SHA.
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
		return contract.Digest([]any{n.Project, n.MR, n.Discussion, n.ID, n.Hash, n.SHA})
	}
	for _, n := range r.Notes {
		seen[key(n)] = true
	}
	var notes []contract.Note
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
			text, ok := strings.CutPrefix(n.Body, "/zavod fix "+sha+" ")
			if !ok || strings.TrimSpace(text) == "" {
				continue
			}
			if len(text) > 8192 || len(notes) >= 16 {
				return nil, fmt.Errorf("review feedback exceeds limit")
			}
			entry := contract.Note{Project: g.ProjectID, MR: p.MRIID, Discussion: d.ID, ID: n.ID, Author: n.Author.ID, Hash: contract.Hash([]byte(n.Body)), SHA: sha, Text: process.Redact(text, workspace.Secrets(r.Profile))}
			if !seen[key(entry)] {
				notes = append(notes, entry)
				seen[key(entry)] = true
			}
		}
	}
	if len(notes) == 0 {
		return nil, contract.Fail("no_feedback", "No new authorized feedback for this SHA")
	}
	return notes, nil
}
