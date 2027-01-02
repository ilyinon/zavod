package publication

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
)

func noteVersion(n contract.Note) string {
	return contract.Digest([]any{n.Project, n.MR, n.Discussion, n.ID, n.Hash})
}

func noteVersions(notes []contract.Note) map[string]bool {
	seen := make(map[string]bool, len(notes))
	for _, n := range notes {
		seen[noteVersion(n)] = true
	}
	return seen
}

// A run has one publication worker. It must drain the previous batch
// before reading a new one. Only validated, redacted notes enter the inbox.
type feedbackInbox struct {
	RunID  string
	Notes  []contract.Note
	Digest string
}

func (c *Client) inboxPath(id string) string {
	return filepath.Join(c.Store.RunDir(id), "feedback-inbox.json")
}

func (c *Client) holdFeedback(r contract.Run, notes []contract.Note) error {
	batch := feedbackInbox{RunID: r.ID, Notes: notes, Digest: contract.Digest(notes)}
	data, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	// Keep a durable copy outside SQLite until a fresh run snapshot
	// acknowledges all versions. This survives rollback and process loss.
	changed := &FeedbackChanged{RunID: r.ID, Notes: notes}
	if err = c.Store.Fault.Do("file.feedback", func() error {
		return process.Atomic(c.inboxPath(r.ID), data, 0600)
	}); err != nil {
		// Still offer the validated batch to the transactional handler
		// if the journal is unavailable or the rename response was lost.
		return errors.Join(changed, err)
	}
	return changed
}

func (c *Client) replayFeedback(r contract.Run) error {
	path := c.inboxPath(r.ID)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var batch feedbackInbox
	if json.Unmarshal(data, &batch) != nil || batch.RunID != r.ID || len(batch.Notes) == 0 || batch.Digest != contract.Digest(batch.Notes) {
		return contract.Fail("evidence_stale", "Invalid review feedback inbox")
	}
	seen := noteVersions(r.Notes)
	g := r.Profile.Forge()
	var pending []contract.Note
	for _, n := range batch.Notes {
		if seen[noteVersion(n)] {
			continue
		}
		if n.SHA != r.CandidateSHA || n.MR != r.Publication.MRIID || n.Project != g.ProjectID || !slices.Contains(g.ReviewerIDs, n.Author) {
			return contract.Fail("evidence_stale", "Unconfirmed feedback belongs to a different review")
		}
		pending = append(pending, n)
	}
	if len(pending) > 0 {
		return &FeedbackChanged{RunID: r.ID, Notes: pending}
	}
	// A crash before unlink is harmless. The next read checks the same keys.
	return os.Remove(path)
}
