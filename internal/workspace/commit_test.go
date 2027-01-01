package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
)

func TestCommitIntentRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		value, err := Git(ctx, work, args...)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	git("init", "-b", "reviewloop/test")
	file := filepath.Join(work, "file")
	if err := os.WriteFile(file, []byte("base"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-m", "base")
	parent := git("rev-parse", "HEAD")
	r := contract.Run{ID: "test", Branch: "reviewloop/test", BaseSHA: parent, CandidateSHA: parent, InputVersion: "input", PlanVersion: "plan"}
	if err := os.WriteFile(file, []byte("change"), 0644); err != nil {
		t.Fatal(err)
	}
	candidate, err := Commit(ctx, dir, r, "change")
	if err != nil {
		t.Fatal(err)
	}
	// Model a crash after persisting the intent but before the branch CAS.
	git("update-ref", "refs/heads/"+r.Branch, parent, candidate)
	recovered, err := Commit(ctx, dir, r, "change")
	if err != nil || recovered != candidate {
		t.Fatalf("before-ref recovery %s: %v", recovered, err)
	}
	// Model a crash after the CAS but before the database update.
	recovered, err = Commit(ctx, dir, r, "change")
	if err != nil || recovered != candidate {
		t.Fatalf("after-ref recovery %s: %v", recovered, err)
	}
	// An unrelated author commit must still be rejected.
	git("-c", "user.name=Author", "-c", "user.email=author@localhost", "commit", "--allow-empty", "-m", "unexpected")
	if _, err = Commit(ctx, dir, r, "change"); err == nil {
		t.Fatal("unowned commit accepted")
	}
}
