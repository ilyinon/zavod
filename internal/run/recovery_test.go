package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reviewloop/internal/contract"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
	"testing"
)

func TestResumeAfterControllerCommit(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	if _, err := workspace.Git(ctx, source, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "README.md"), []byte("base"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Audit", "-c", "user.email=audit@example.org", "commit", "-m", "base"}} {
		if _, err := workspace.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	_, base, err := workspace.Resolve(ctx, source, "main")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../examples/profile.codex.json")
	if err != nil {
		t.Fatal(err)
	}
	var profile contract.Profile
	if err = json.Unmarshal(data, &profile); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := contract.Run{ID: contract.ID(), Key: "AUDIT", Repo: source, BaseSHA: base, CandidateSHA: base, Task: "audit", Profile: profile, Phase: "implement", Status: "running", InputVersion: "inputs", PlanVersion: "plan", Gates: map[string]contract.Gate{"plan": {Kind: "plan"}}, Budgets: map[string]contract.Budget{"code_rounds": {Limit: 3}}}
	r.Branch = "reviewloop/" + r.ID
	if _, err = s.Create(ctx, r, contract.ID(), "audit", nil); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(s.RunDir(r.ID), 0700); err != nil {
		t.Fatal(err)
	}
	if err = workspace.Prepare(ctx, s.RunDir(r.ID), r); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(s.RunDir(r.ID), "work", "change.txt"), []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	target := contract.Digest([]string{r.InputVersion, r.PlanVersion, r.CandidateSHA, r.Feedback, "author-v1"})
	job, err := s.Reserve(ctx, r.ID, "implement", "author", target, 1)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := s.File(r.ID, job.ID, "result", []byte(`{"summary":"done","blockers":[],"commit_message":"implement"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, job, artifact, true, nil); err != nil {
		t.Fatal(err)
	}
	committed, err := workspace.Commit(ctx, s.RunDir(r.ID), r, "implement")
	if err != nil {
		t.Fatal(err)
	}
	// Simulated crash before Engine.step persists candidate_sha and phase.
	if err = s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Update(ctx, r.ID, func(r *contract.Run) error { r.Status = "running"; return nil }); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = New(s).step(ctx, resumed)
	if err != nil {
		t.Fatalf("cannot resume controller-owned commit: %v", err)
	}
	resumed, err = s.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.CandidateSHA != committed || resumed.Phase != "checks" {
		t.Fatalf("incorrect recovered candidate %+v", resumed)
	}

}

func TestEnvironmentDigestIsDeterministic(t *testing.T) {
	engine := &Engine{Session: "fixed"}
	var r contract.Run
	r.Profile.Execution.SecretEnv = map[string]string{}
	for i := 0; i < 4; i++ {
		ref := fmt.Sprintf("REVIEWLOOP_SECRET_%d", i)
		t.Setenv(ref, fmt.Sprint(i))
		r.Profile.Execution.SecretEnv[fmt.Sprintf("VALUE%d", i)] = ref
	}
	expected := engine.environment(r)
	for i := 0; i < 1000; i++ {
		if actual := engine.environment(r); actual != expected {
			t.Fatalf("environment digest changed without input changes at iteration %d", i)
		}
	}
}
func TestRefreshAfterRestartSchedulesChecks(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := contract.Run{ID: contract.ID(), Status: "running", Phase: "verify_delivery", InputVersion: "inputs", CandidateSHA: "candidate", Gates: map[string]contract.Gate{"checks": {Kind: "checks", Target: "previous-session"}, "code": {Kind: "code"}}}
	if _, err = s.Create(ctx, r, contract.ID(), "fixture", nil); err != nil {
		t.Fatal(err)
	}
	if err = New(s).step(ctx, r); err != nil {
		t.Fatal(err)
	}
	current, err := s.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Phase != "checks" {
		t.Fatalf("refresh should reverify checks, got %s", current.Phase)
	}
	if _, exists := current.Gates["checks"]; exists {
		t.Fatal("stale checks gate retained")
	}
}
