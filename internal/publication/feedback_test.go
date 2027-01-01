package publication

import (
	"context"
	"net/http"
	"strings"
	"testing"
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
