package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/workspace"
)

func TestFactDependencies(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) string {
		out, err := workspace.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	git("init", "-b", "main")
	commit := func(path, text string) string {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "update")
		return git("rev-parse", "HEAD")
	}
	base := commit("schema.sql", "v1")
	id, err := objectID(ctx, dir, base, "schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	f := Fact{Kind: "invariant", SHA: base, Dependencies: map[string]string{"schema.sql": id}}
	r := contract.Run{Repo: dir, BaseSHA: commit("README", "hello")}
	if !CurrentFact(ctx, r, f) {
		t.Fatal("unrelated update invalidated fact")
	}
	r.BaseSHA = commit("schema.sql", "v2")
	if CurrentFact(ctx, r, f) {
		t.Fatal("reused obsolete invariant")
	}
	if _, err := objectID(ctx, dir, base, "../schema.sql"); err == nil {
		t.Fatal("escaping path")
	}
	f = Fact{Kind: "environment", SHA: r.BaseSHA, Environment: contract.Digest([]any{r.Profile.Execution, r.Profile.Checks})}
	if !CurrentFact(ctx, r, f) {
		t.Fatal("same environment")
	}
	r.Profile.Execution.Image = "changed"
	if CurrentFact(ctx, r, f) {
		t.Fatal("new image inherited environment fact")
	}
}
