package run

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/workspace"
)

func TestWorkspaceBlockerResolution(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dir := filepath.Join(root, "api")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		out, err := workspace.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	git("init")
	write := func(file, body string) {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() string {
		git("add", ".")
		git("-c", "user.email=test@example.org", "-c", "user.name=test", "commit", "-m", "fixture")
		return git("rev-parse", "HEAD")
	}
	write("api.go", "incompatible")
	write("other.go", "stable")
	old := commit()
	write("api.go", "compatible")
	fixed := commit()
	open := map[string]jointBlocker{}
	before := fmt.Sprintf(`{"components":[{"name":"api","candidate":%q},{"name":"web","candidate":"original"}],"blockers":[{"description":"missing field","components":["api"]},"legacy issue"]}`, old)
	if err := applyReview(ctx, "", open, nil, "first", []byte(before)); err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 || len(open["first/1"].Candidates) != 2 {
		t.Fatal(open)
	}
	for _, tc := range []struct {
		name, component, sha, path, evidence string
		ok                                   bool
	}{
		{"unrelated", "web", fixed, "api.go", "changed", false},
		{"same commit", "api", old, "api.go", "changed", false},
		{"unchanged citation", "api", fixed, "other.go", "changed", false},
		{"blank evidence", "api", fixed, "api.go", " ", false},
		{"fixed", "api", fixed, "api.go", "field restored", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := maps.Clone(open)
			result := fmt.Sprintf(`{"components":[{"name":%q,"candidate":%q,"path":%q}],"resolutions":[{"id":"first/0","component":%q,"evidence":%q}]}`, tc.component, tc.sha, tc.path, tc.component, tc.evidence)
			err := applyReview(ctx, root, current, nil, "second", []byte(result))
			_, remains := current["first/0"]
			if (err == nil) != tc.ok || remains == tc.ok || current["first/1"].Description != "legacy issue" {
				t.Fatal(err, current)
			}
		})
	}
}
