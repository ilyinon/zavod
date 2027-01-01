package source

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"reviewloop/internal/contract"
)

type issueRef struct{ Key string }
type relation struct {
	names   []string
	blocker bool
}

func (c Client) related(ctx context.Context, s contract.Sources, key string, fields map[string]any) ([]contract.Document, error) {
	var links struct {
		Parent     issueRef
		Subtasks   []issueRef
		IssueLinks []struct {
			Type                      struct{ Inward, Outward string }
			InwardIssue, OutwardIssue issueRef
		}
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(data, &links); err != nil {
		return nil, err
	}
	primary, _, _ := strings.Cut(key, "-")
	refs := map[string]relation{}
	var denied string
	add := func(ref issueRef, name string) {
		other := ref.Key
		project, _, _ := strings.Cut(other, "-")
		if other == key || other == "" {
			return
		}
		rel := refs[other]
		if !slices.Contains(rel.names, name) {
			rel.names = append(rel.names, name)
		}
		blocked := s.BlockedBy
		if len(blocked) == 0 {
			blocked = []string{"is blocked by"}
		}
		for _, label := range blocked {
			if strings.EqualFold(name, label) {
				rel.blocker = true
			}
		}
		if project != primary && !slices.Contains(s.RelatedProjects, project) {
			if rel.blocker {
				denied = other
			}
			return
		}
		refs[other] = rel
	}
	add(links.Parent, "parent")
	for _, sub := range links.Subtasks {
		add(sub, "subtask")
	}
	for _, l := range links.IssueLinks {
		add(l.InwardIssue, l.Type.Inward)
		add(l.OutwardIssue, l.Type.Outward)
	}
	if denied != "" {
		return nil, contract.Fail("dependency_unverified", "Jira blocker outside allowed projects: "+denied)
	}
	cap := s.MaxRelated
	if cap == 0 {
		cap = 8
	}
	if len(refs) > cap {
		return nil, fmt.Errorf("too many linked issues (%d)", len(refs))
	}
	var docs []contract.Document
	for _, k := range slices.Sorted(maps.Keys(refs)) {
		if !issueKey.MatchString(k) {
			return nil, fmt.Errorf("invalid related key")
		}
		var x struct {
			ID, Key string
			Fields  struct {
				Summary, Updated string
				Description      any
				Status           struct{ StatusCategory struct{ Key string } }
			}
		}
		if err := c.get(ctx, c.API()+"/issue/"+k+"?fields=summary,description,updated,status", &x); err != nil {
			return nil, err
		}
		if x.Key != k || x.Fields.Summary == "" {
			return nil, fmt.Errorf("unexpected related issue")
		}
		rel := refs[k]
		slices.Sort(rel.names)
		if rel.blocker && x.Fields.Status.StatusCategory.Key != "done" {
			return nil, contract.Fail("dependency_blocked", "Unfinished Jira dependency "+k)
		}
		text := k + " " + x.Fields.Summary + "\n" + render(x.Fields.Description)
		doc, err := c.document(x.ID, "/browse/"+k, x.Fields.Updated, text, 0)
		if err != nil {
			return nil, err
		}
		doc.Kind = "related"
		doc.Relation = strings.Join(rel.names, ", ")
		doc.Required = rel.blocker || slices.Contains(rel.names, "parent")
		docs = append(docs, doc)
	}
	return docs, nil
}

// Ignore metadata-only edits. Hashes, identity, relationships and page
// versions remain part of the contract even when Jira changes status.
func SameContent(a, b []contract.Document) bool {
	normalize := func(input []contract.Document) []contract.Document {
		out := slices.Clone(input)
		for i := range out {
			out[i].Body = ""
			if out[i].Kind == "issue" || out[i].Kind == "related" {
				out[i].Updated = ""
			}
		}
		return out
	}
	return contract.Digest(normalize(a)) == contract.Digest(normalize(b))
}
