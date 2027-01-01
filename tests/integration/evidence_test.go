package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/evals"
	"reviewloop/internal/store"
)

func TestEvalWithFixtureProvider(t *testing.T) {
	p := profile(t)
	p.Checks.Required[0].Argv = []string{"must-never-execute"}
	for _, name := range []string{"replay-bug", "replay-clean"} {
		score, err := evals.Run(context.Background(), p, name, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(score.Trials) != 1 || score.TP+score.TN != 1 || score.InputTokens < 40 {
			t.Fatalf("%+v", score)
		}
	}
}

func TestLoopEvaluation(t *testing.T) {
	fakeRegressionDocker(t)
	p := profile(t)
	p.RegressionImage = "go@sha256:" + strings.Repeat("c", 64)
	p.Checks.Required[0].Argv = []string{"must-never-execute"}
	score, err := evals.RunLoop(context.Background(), p, "replay-bug", 1)
	if err != nil {
		t.Fatal(err)
	}
	if score.Accepted != 1 || score.AutonomousRate == nil || *score.AutonomousRate != 1 {
		t.Fatalf("%+v", score)
	}
}

func fakeRegressionDocker(t *testing.T) {
	// Fake ONLY the Docker executable. Verify transport of both snapshots
	// and the generated file. Never run generated Go code on this host.
	bin := t.TempDir()
	docker := `#!/bin/sh
set -eu
test "$1" = run
case "$*" in *"--entrypoint go "*) exit 0;; esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
tar -xf -
test -f reviewloop_generated_test.go
test ! -e .git
if grep -q 'Cancel(' reviewloop_generated_test.go; then
 grep -q 'return active && !replay' sample.go || exit 2
fi
if ! test -e sample.go; then echo '{}'; exit 1; fi
echo '{"Action":"run","Test":"TestReviewLoopRegression"}'
if grep -q 'return 0' sample.go; then
 echo '{"Action":"output","Test":"TestReviewLoopRegression","Output":"REVIEWLOOP_EXPECTED bad result"}'
 echo '{"Action":"fail","Test":"TestReviewLoopRegression"}'
 exit 1
fi
echo '{"Action":"pass","Test":"TestReviewLoopRegression"}'
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}
func TestGeneratedRegressionAndMemory(t *testing.T) {
	fakeRegressionDocker(t)
	p := profile(t)
	p.RegressionImage = "golang@sha256:" + strings.Repeat("a", 64)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	input := contract.CreateRun{OperationID: contract.ID(), Key: "PROBE", Repo: repo(t), Base: "main", Task: "fixture_go_probe fixture_major_once", Profile: p}
	res, err := svc.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	svc.Engine.Execute(ctx, res.RunID)
	run, err := db.Get(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "verified_local" || len(run.Probes) != 1 || run.Budgets["code_rounds"].Consumed != 2 {
		jobs, _ := db.Jobs(ctx, run.ID)
		t.Fatalf("%s %+v %+v", run.Status, run.Stop, jobs)
	}
	if _, err = os.Stat(filepath.Join(db.RunDir(run.ID), "work", "reviewloop_generated_test.go")); !os.IsNotExist(err) {
		t.Fatal("test entered author checkout")
	}
	seen := map[string]bool{}
	for _, id := range run.Gates["checks"].Artifacts {
		a, _, err := db.Artifact(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		seen[a.Kind] = true
	}
	if !seen["regression_result"] || !seen["regression_recheck"] {
		t.Fatal(seen)
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: run.Revision, Action: "remember"}
	a.Params.Text = "Use an idempotency key in the agent activity"
	for i := 0; i < 2; i++ {
		receipt, err := svc.Action(ctx, run.ID, a)
		if err != nil || receipt.Action == nil || receipt.Action.Params.Text != "" {
			t.Fatalf("private note receipt or replay failed: %v", err)
		}
	}
	facts, err := db.Recall(ctx, run, "idempotency")
	if err != nil || len(facts) < 3 || facts[0].Kind != "operator" {
		t.Fatalf("memory: %+v %v", facts, err)
	}
	matched := run
	matched.Profile.MatchMemory = true
	if results, err := db.Recall(ctx, matched, "nonexistentword"); err != nil || len(results) != 0 {
		t.Fatalf("unrelated memory: %v %v", results, err)
	}
	if results, err := db.Recall(ctx, matched, "idempotency"); err != nil || len(results) == 0 {
		t.Fatalf("missing matching memory: %v", err)
	}
	other := run
	other.Repo = repo(t)
	hidden, err := db.Recall(ctx, other, "idempotency")
	if err != nil || len(hidden) != 0 {
		t.Fatal("cross-project memory", err)
	}
	input.OperationID = contract.ID()
	next, _, err := svc.Prepare(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.InputArtifacts) != 5 {
		t.Fatalf("missing frozen memory %+v", next.InputArtifacts)
	}
}

func TestBudgetStopDoesNotWriteAnotherRevision(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	r := contract.Run{ID: contract.ID(), Phase: "code_review", Status: "queued", Budgets: map[string]contract.Budget{"code_rounds": {Limit: 1, Consumed: 1}}}
	created, err := db.Create(ctx, r, contract.ID(), "budget", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.Engine.Execute(ctx, r.ID)
	stopped, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Only queued -> running and running -> attention_required may write.
	if stopped.Stop == nil || stopped.Stop.Budget != "code_rounds" || stopped.Revision != created.Revision+2 {
		t.Fatalf("unexpected budget stop %v at revision %d, created %d", stopped.Stop, stopped.Revision, created.Revision)
	}
}
