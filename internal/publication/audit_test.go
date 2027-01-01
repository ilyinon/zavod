package publication

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAuditReadyStatus(t *testing.T) {
	c, r, _, put := fixtureClient(t, false)
	old := c.HTTP.Transport
	c.HTTP.Transport = fixtureTransport(func(q *http.Request) (*http.Response, error) {
		s, err := old.RoundTrip(q)
		if err != nil {
			return s, err
		}
		if strings.HasSuffix(q.URL.Path, "/merge_requests/11") {
			b, err := io.ReadAll(s.Body)
			s.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			s.Body = io.NopCloser(strings.NewReader(strings.ReplaceAll(string(b), "mergeable", "ci_must_pass")))
		}
		return s, nil
	})
	ok, err := c.Observe(context.Background(), r, true)
	t.Logf("CI demands pass: observed=%v err=%v put=%v ready=%v", ok, err, *put, r.Publication.Ready)
	if err != nil || ok || !*put || r.Publication.Ready || r.Publication.MergeStatus != "ci_must_pass" {
		t.Fatal("accepted contradictory status or lost readback")
	}
	c.HTTP.Transport = old
	ok, err = c.Observe(context.Background(), r, true)
	if !ok || err != nil || !r.Publication.Ready {
		t.Fatalf("did not recover after CI: %v %v", ok, err)
	}
}

func TestReadbackCannotRemoveDraft(t *testing.T) {
	c, r, _, put := fixtureClient(t, false)
	r.RefreshOnly = true
	r.Publication.Ready = true
	ok, err := c.Observe(context.Background(), r, true)
	if err != nil || ok || *put || r.Publication.Ready {
		t.Fatalf("readback changed draft: %v %v %v", ok, err, *put)
	}
}
