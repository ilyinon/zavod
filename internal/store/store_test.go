package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
)

func TestRevisionIdempotencyAndArtifactIntegrity(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	r := contract.Run{ID: contract.ID(), Status: "interrupted", Phase: "plan", Gates: map[string]contract.Gate{}, Budgets: map[string]contract.Budget{}}
	receipt, err := s.Create(ctx, r, contract.ID(), "digest", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: receipt.Revision, Action: "resume"}
	mutate := func(r *contract.Run, _ *sql.Tx) error { r.Status = "queued"; return nil }
	first, err := s.Apply(ctx, r.ID, a, mutate)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Apply(ctx, r.ID, a, mutate)
	if err != nil || first.Revision != second.Revision {
		t.Fatal("control replay failed", err)
	}
	a.OperationID = contract.ID()
	_, err = s.Apply(ctx, r.ID, a, mutate)
	var conflict *contract.Error
	if !errors.As(err, &conflict) || conflict.Code != "revision_conflict" {
		t.Fatalf("expected conflict, got %v", err)
	}
	file, err := s.File(r.ID, "", "test", []byte("private secret"), []string{"secret"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Register(ctx, file); err != nil {
		t.Fatal(err)
	}
	_, data, err := s.Artifact(ctx, file.ID)
	if err != nil || string(data) != "private [REDACTED]" {
		t.Fatal("redaction failed", err)
	}
	if err = os.WriteFile(filepath.Join(s.RunDir(r.ID), file.Path), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Artifact(ctx, file.ID); err == nil {
		t.Fatal("corruption accepted")
	}
}

func TestRestoreConnectionTransaction(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.StopConnection(ctx, "connection", "provider stopped"); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RestoreConnection(ctx, tx, "connection"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	reason, err := s.Health(ctx, "connection")
	if err != nil || reason != "provider stopped" {
		t.Fatalf("rollback lost stop: %q %v", reason, err)
	}
	tx, err = s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RestoreConnection(ctx, tx, "connection"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	reason, err = s.Health(ctx, "connection")
	if err != nil || reason != "" {
		t.Fatalf("connection still stopped: %q %v", reason, err)
	}
}

func TestSnapshotRecoversStoppedReviewSource(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := contract.Run{ID: contract.ID(), Phase: "code_review", Status: "running", CodeRound: 6, ReviewMode: contract.ReviewStrict}
	if _, err = s.Create(ctx, run, contract.ID(), "fixture", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.Update(ctx, run.ID, func(current *contract.Run) error {
		current.Phase = "implement"
		current.CodeRound = 0
		current.Feedback = `{"findings":[{"id":"minor","title":"Test finding"}]}`
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.Update(ctx, run.ID, func(current *contract.Run) error {
		current.Status = "attention_required"
		current.Stop = &contract.Stop{Category: "budget_exhausted", Budget: "code_rounds"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	action := contract.Action{OperationID: contract.ID(), ExpectedRevision: 3, Action: "set_review_mode"}
	if _, err = s.Apply(ctx, run.ID, action, func(current *contract.Run, _ *sql.Tx) error {
		current.ReviewMode = contract.ReviewStandard
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.DashboardSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	source := snapshot.Runs[0].Stop.ReviewSource
	if source == nil || *source != (contract.ReviewSource{Stage: "code_review", Round: 6, Mode: contract.ReviewStrict}) {
		t.Fatalf("unexpected review source: %+v", source)
	}
}
