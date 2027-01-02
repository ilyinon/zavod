package source

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var webLink = regexp.MustCompile(`https://[^\s<>"'|\]\[\\]+`)
var pagePath = regexp.MustCompile(`^/spaces/[^/]+/pages/([1-9][0-9]{0,18})(/|$)`)
var validPage = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// Never send a request to a URL taken from a document. Resolve IDs using
// the configured endpoint only, including legacy space/title links.
func (c Client) discover(ctx context.Context, text string, ids []string, limit int, resolved map[string]string) ([]string, error) {
	base, err := url.Parse(c.Endpoint.URL)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	links := webLink.FindAllString(text, 1025)
	if len(links) > 1024 {
		return nil, fmt.Errorf("source link limit exceeded")
	}
	lookups := 0
	for _, raw := range links {
		if seen[raw] {
			continue
		}
		seen[raw] = true
		u, err := url.Parse(strings.TrimRight(raw, ".,);"))
		if err != nil || u.User != nil || !strings.EqualFold(u.Host, base.Host) || u.Scheme != base.Scheme {
			continue
		}
		path, ok := strings.CutPrefix(u.Path, strings.TrimRight(base.Path, "/")+"/")
		if !ok {
			continue
		}
		path = "/" + path
		var id string
		switch {
		case path == "/pages/viewpage.action":
			id = u.Query().Get("pageId")
		case pagePath.MatchString(path):
			id = pagePath.FindStringSubmatch(path)[1]
		case strings.HasPrefix(path, "/display/"):
			space, title, found := strings.Cut(strings.TrimPrefix(path, "/display/"), "/")
			if !found || space == "" || title == "" {
				continue
			}
			lookups++
			if lookups > limit {
				return nil, fmt.Errorf("too many title lookups")
			}
			q := url.Values{"spaceKey": {space}, "title": {strings.ReplaceAll(title, "+", " ")}, "type": {"page"}, "limit": {"2"}}
			var result struct{ Results []struct{ ID string } }
			endpoint := "/rest/api/content"
			if c.Endpoint.Edition == "cloud" {
				var spaces struct{ Results []struct{ ID string } }
				if err = c.get(ctx, "/api/v2/spaces?keys="+url.QueryEscape(space)+"&limit=2", &spaces); err != nil {
					return nil, err
				}
				if len(spaces.Results) != 1 || !validPage.MatchString(spaces.Results[0].ID) {
					return nil, fmt.Errorf("Confluence space not uniquely resolved")
				}
				endpoint = "/api/v2/pages"
				q.Del("spaceKey")
				q.Del("type")
				q.Set("space-id", spaces.Results[0].ID)
			}
			if err = c.get(ctx, endpoint+"?"+q.Encode(), &result); err != nil {
				return nil, err
			}
			if len(result.Results) != 1 {
				return nil, fmt.Errorf("Confluence title not uniquely resolved")
			}
			id = result.Results[0].ID
		default:
			continue
		}
		if !validPage.MatchString(id) {
			continue
		}
		if resolved != nil {
			resolved[raw] = id
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
		if len(ids) > limit {
			return nil, fmt.Errorf("Confluence page limit exceeded")
		}
	}
	slices.Sort(ids)
	return ids, nil
}
