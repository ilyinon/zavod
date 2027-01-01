package integration

import (
	"context"
	"os"
	"path/filepath"
	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
	"strings"
	"testing"
	"time"
)

func TestAuditSilentSkip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	source := repo(t)
	for file, data := range map[string]string{"go.mod": "module local.test/sample\n\ngo 1.23\n", "accept_test.go": "package sample\nimport \"testing\"\nfunc TestAcceptance(t *testing.T){t.Skip(\"dependency absent\")}\n"} {
		if err := os.WriteFile(filepath.Join(source, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "sample"}} {
		if _, err := workspace.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	p := profile(t)
	p.Checks.Required = []contract.Command{{ID: "unit", Argv: []string{"go", "test", "./..."}}}
	p.Execution.Env = map[string]string{"GOPROXY": "off", "GOTOOLCHAIN": "local"}
	receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "CHECK-1", Repo: source, Base: "main", Task: "Write implemented.txt. TestAcceptance must pass.", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	svc.Engine.Execute(ctx, receipt.RunID)
	run, err := db.Get(ctx, receipt.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range run.Gates["checks"].Artifacts {
		a, b, err := db.Artifact(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(a.Kind, "check:") {
			t.Logf("evidence=%s", b)
		}
	}
	dirs, err := os.ReadDir(filepath.Join(db.RunDir(run.ID), "snapshots"))
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := db.Jobs(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("status=%s stop=%+v jobs=%d retainedSnapshots=%d", run.Status, run.Stop, len(jobs), len(dirs))
	if run.Status == "verified_local" || !strings.Contains(run.CheckFailure, "TestAcceptance") {
		t.Error("only test skipped, got verified_local")
	}
}

func TestAuditSnapshotMatchesCommit(t *testing.T) {
	ctx := context.Background()
	source := repo(t)
	for file, data := range map[string]string{".gitattributes": "accept_test.go export-ignore\nversion export-subst\n", "version": "$Format:%H$", "space name": "a\x00b", "accept_test.go": "package example\n"} {
		if err := os.WriteFile(filepath.Join(source, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "omit tests from release archives"}} {
		if _, err := workspace.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	_, sha, err := workspace.Resolve(ctx, source, "main")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := contract.Run{ID: contract.ID(), Repo: source, BaseSHA: sha, CandidateSHA: sha, Branch: "audit"}
	if err = workspace.Prepare(ctx, dir, run); err != nil {
		t.Fatal(err)
	}
	snapshot, err := workspace.Snapshot(ctx, dir, run, "review")
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"version": "$Format:%H$", "space name": "a\x00b"} {
		for _, tree := range []string{"head", "base"} {
			data, err := os.ReadFile(filepath.Join(snapshot, tree, file))
			if err != nil || string(data) != want {
				t.Fatalf("snapshot %s: %q %v", file, data, err)
			}
		}
	}
	expected, err := workspace.Git(ctx, source, "show", sha+":accept_test.go")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(snapshot, "head", "accept_test.go"))
	if err != nil || strings.TrimSpace(string(got)) != expected {
		t.Errorf("committed %q, snapshot %q, err=%v", expected, got, err)
	}
}
