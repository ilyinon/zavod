package run

import (
	"context"
	"errors"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/store"
)

// Legacy controllers queued refresh as verify_delivery without RefreshOnly.
func TestAuditRefreshAfterRestart(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first := New(db)
	r := contract.Run{ID: contract.ID(), InputVersion: "v", PlanVersion: "p", Status: "running", Phase: "verify_delivery", CandidateSHA: "feature", Publish: true, Publication: &contract.Publication{Ready: true}, Gates: map[string]contract.Gate{}, CodeRound: 1, CheckCycle: 1}
	r.Gates["checks"] = contract.Gate{Target: contract.Digest([]string{r.CandidateSHA, first.environment(r)}), SHA: r.CandidateSHA}
	r.Gates["code"] = contract.Gate{SHA: r.CandidateSHA}
	if _, err = db.Create(ctx, r, contract.ID(), "sample", nil); err != nil {
		t.Fatal(err)
	}
	restarted := New(db)
	if err = restarted.step(ctx, r); err != nil {
		t.Fatal(err)
	}
	out, err := db.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("after controller restart: phase=%s gates=%v code_round=%d check_cycle=%d", out.Phase, out.Gates, out.CodeRound, out.CheckCycle)
	if out.Phase != "verify_delivery" || out.Status != "attention_required" || out.Stop == nil || out.Stop.Category != "evidence_stale" || len(out.Gates) != 2 {
		t.Error("refresh entered local checks rather than reporting that revalidation was needed")
	}
}

func TestExpiredCIWaitCannotResetItself(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := contract.Run{ID: contract.ID(), Phase: "await_ci", Status: "running", CIDeadline: 1}
	r.Profile.Timeouts.CI = 300
	if _, err = db.Create(ctx, r, contract.ID(), "expired", nil); err != nil {
		t.Fatal(err)
	}
	err = New(db).step(ctx, r)
	var typed *contract.Error
	if !errors.As(err, &typed) || typed.Code != "ci_timeout" {
		t.Fatalf("expected persisted timeout, got %v", err)
	}
}
