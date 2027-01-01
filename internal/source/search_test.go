package source

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"reviewloop/internal/contract"
)

func TestSearchPages(t *testing.T) {
	t.Setenv("TOKEN", "value")
	t.Setenv("EMAIL", "bot@example.org")
	for _, edition := range []string{"dc", "cloud"} {
		calls := 0
		c := Client{Endpoint: contract.Endpoint{Edition: edition, URL: "https://jira.example", TokenEnv: "TOKEN", EmailEnv: "EMAIL"}}
		c.Transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			var q map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&q) != nil || q["jql"] != "labels = zavod" {
				t.Fatal(q)
			}
			if edition == "dc" {
				if r.URL.Path != "/rest/api/2/search" || q["startAt"] != float64(calls-1) {
					t.Fatal(q)
				}
				if calls == 1 {
					return reply(`{"issues":[{"id":"1","key":"A-1"}],"total":2}`)
				}
				return reply(`{"issues":[{"id":"2","key":"A-2"}],"startAt":1,"total":2}`)
			}
			if r.URL.Path != "/rest/api/3/search/jql" {
				t.Fatal(r.URL)
			}
			if calls == 1 {
				return reply(`{"issues":[{"id":"1","key":"A-1"}],"nextPageToken":"second"}`)
			}
			if q["nextPageToken"] != "second" {
				t.Fatal(q)
			}
			return reply(`{"issues":[{},{"id":"2","key":"A-2"}],"isLast":true}`)
		})
		hits := []string{}
		err := c.Search(context.Background(), "labels = zavod", func(h IssueHit) error { hits = append(hits, h.Key); return nil })
		if err != nil || calls != 2 || len(hits) != 2 || hits[1] != "A-2" {
			t.Fatal(hits, err)
		}
		c.Transport = transport(func(r *http.Request) (*http.Response, error) {
			res, _ := reply("")
			res.StatusCode = 429
			res.Header = http.Header{"Retry-After": {"300"}}
			return res, nil
		})
		var rate *Throttled
		if err = c.Search(context.Background(), "test", nil); !errors.As(err, &rate) || rate.Wait != 5*time.Minute {
			t.Fatal(err)
		}
	}
}
