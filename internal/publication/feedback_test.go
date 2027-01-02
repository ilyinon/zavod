package publication

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
)

func TestFeedbackAuthorizedCurrentAndUnique(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	r.Profile.GitLab.ReviewerIDs = []int{17}
	r.Publication.CandidateSHA = r.CandidateSHA
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(q.URL.Path, "/discussions") {
			return orig.RoundTrip(q)
		}
		notes := []map[string]any{}
		for i := range 7 {
			note := map[string]any{"id": i + 1, "author": map[string]int{"id": 17}, "body": "/zavod fix " + r.CandidateSHA + " handle nil"}
			switch i {
			case 1:
				note["resolved"] = true
			case 2:
				note["author"] = map[string]int{"id": 9}
			case 3:
				note["position"] = map[string]string{"head_sha": "old"}
			case 4:
				note["system"] = true
			case 5:
				note["body"] = "please fix"
			case 6:
				note["body"] = "/zavod fix old handle nil"
			}
			notes = append(notes, note)
		}
		return auditReply(t, []any{map[string]any{"id": "thread", "notes": notes}})
	})
	notes, err := c.Feedback(context.Background(), r)
	if err != nil || len(notes) != 1 || notes[0].Text != "handle nil" {
		t.Fatalf("%v %v", notes, err)
	}
	r.Notes = notes
	if again, err := c.Feedback(context.Background(), r); err == nil || len(again) > 0 {
		t.Fatal("replayed command")
	}
}

func TestPlainFeedback(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	g := r.Profile.GitLab
	g.ReviewerIDs = []int{17}
	g.Feedback = contract.FeedbackPolicy{Mode: "trusted"}
	r.Publication.CandidateSHA = r.CandidateSHA
	orig := c.HTTP.Transport
	stamp := "2020-01-01T00:00:00Z"
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(q.URL.Path, "/discussions") {
			return orig.RoundTrip(q)
		}
		var notes []map[string]any
		for i, body := range []string{"Добавь тест на timeout", "Почему mutex?", "LGTM", "Fix token disclosure", "Fix missing guard", "Handle nil", "Fix stale code", "Fix unauthorized"} {
			entry := map[string]any{"id": i + 1, "author": map[string]int{"id": 17}, "body": body, "created_at": stamp, "position": map[string]any{"head_sha": r.CandidateSHA, "new_path": "file.go", "new_line": 4}}
			switch i {
			case 4:
				delete(entry, "position")
			case 6:
				entry["position"] = map[string]any{"head_sha": "old"}
			case 7:
				entry["author"] = map[string]any{"id": 99}
			}
			notes = append(notes, entry)
		}
		return auditReply(t, []any{map[string]any{"id": "abc", "notes": notes}})
	})
	ctx := context.Background()
	r.Publication.ObservedAt = "2021-01-01T00:00:00Z"
	notes, err := c.Feedback(ctx, r)
	if err != nil || len(notes) != 5 || notes[0].Suggestion || notes[0].Line != 4 || notes[1].Category != "question" || !notes[2].Suggestion || !notes[3].Suggestion || notes[4].Suggestion {
		t.Fatal(notes, err)
	}
	r.Notes = notes
	if _, err = c.Feedback(ctx, r); err == nil {
		t.Fatal("replayed")
	}
	r.Notes = nil
	stamp = time.Now().UTC().Format(time.RFC3339)
	if _, err = c.Feedback(ctx, r); err == nil {
		t.Fatal("batch did not wait")
	}
	g.Feedback.Mode = "suggest"
	notes, err = c.Feedback(ctx, r)
	if err != nil || len(notes) != 5 {
		t.Fatal(notes, err)
	}
	for _, n := range notes {
		if !n.Suggestion {
			t.Fatal(n)
		}
	}
}

func TestFeedbackBatches(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	r.Profile.GitLab.ReviewerIDs = []int{17}
	r.Publication.CandidateSHA = r.CandidateSHA
	count := 17
	orig := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(q.URL.Path, "/discussions") {
			return orig.RoundTrip(q)
		}
		notes := []map[string]any{}
		for i := range count {
			note := map[string]any{"id": i + 1, "author": map[string]int{"id": 17}, "body": "/zavod fix " + r.CandidateSHA + " handle nil"}
			note["body"] = fmt.Sprint(note["body"], i)
			notes = append(notes, note)
		}
		return auditReply(t, []any{map[string]any{"id": "abc", "notes": notes}})
	})
	commands, err := c.Feedback(context.Background(), r)
	if err != nil || len(commands) != 17 || commands[16].ID != 17 || commands[16].Suggestion {
		t.Fatal(commands, err)
	}
	r.Profile.GitLab.Feedback.Mode = "suggest"
	for _, size := range []int{16, 1} {
		notes, err := c.Feedback(context.Background(), r)
		if err != nil || len(notes) != size {
			t.Fatal(len(notes), err)
		}
		for _, n := range notes {
			if n.ID != len(r.Notes)+1 || !n.Suggestion {
				t.Fatal(n)
			}
			r.Notes = append(r.Notes, n)
		}
	}
	if _, err := c.Feedback(context.Background(), r); err == nil {
		t.Fatal("replayed")
	}
	count = 129
	r.Notes = nil
	r.Profile.GitLab.Feedback.Mode = "commands"
	first, err := c.Feedback(context.Background(), r)
	if err != nil || len(first) != 16 {
		t.Fatal(len(first), err)
	}
	for _, n := range first {
		if !n.Suggestion {
			t.Fatal("premature repair", n)
		}
	}
	r.Notes = first
	rest, err := c.Feedback(context.Background(), r)
	if err != nil || len(rest) != 113 || rest[0].ID != 17 || rest[112].Suggestion {
		t.Fatal(len(rest), err)
	}
}

func TestFeedbackInbox(t *testing.T) {
	c, r, _, _ := fixtureClient(t, false)
	r.Profile.GitLab.ReviewerIDs = []int{17}
	n := contract.Note{Project: 42, MR: 11, Discussion: "review", ID: 1, Author: 17, SHA: r.CandidateSHA, Hash: "original", Text: "handle empty input"}
	edited := n
	edited.Hash = "edited"
	edited.Text = "handle whitespace too"
	var late *FeedbackChanged
	if err := c.holdFeedback(r, []contract.Note{n, edited}); !errors.As(err, &late) {
		t.Fatal(err)
	}
	path := c.inboxPath(r.ID)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("inbox permissions", err)
	}
	stale := r
	stale.CandidateSHA = r.BaseSHA
	var failure *contract.Error
	if err = c.replayFeedback(stale); !errors.As(err, &failure) || failure.Code != "evidence_stale" {
		t.Fatal("retargeted pending feedback", err)
	}
	ApplyFeedback(&r, []contract.Note{n})
	if err = c.replayFeedback(r); !errors.As(err, &late) || len(late.Notes) != 1 || late.Notes[0].Hash != edited.Hash {
		t.Fatal("lost version", err)
	}
	ApplyFeedback(&r, late.Notes)
	if err = c.replayFeedback(r); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("inbox still present", err)
	}
	if err = os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = c.replayFeedback(r); !errors.As(err, &failure) || failure.Code != "evidence_stale" {
		t.Fatal("invalid inbox accepted", err)
	}
}
