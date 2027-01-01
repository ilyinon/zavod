package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
)

// Check the durable effect from a new connection after each ambiguous result.
func TestTransactionFaults(t *testing.T) {
	points := []string{
		"db.schema", "db.get", "db.snapshot", "db.metrics", "db.receipt",
		"db.create", "db.apply", "db.update", "db.review", "db.complete", "db.register",
		"db.createBatch", "db.applyBatch", "db.reserve", "db.startJob", "db.finishJob", "db.recover",
		"db.leaseJira", "db.postIntent", "db.cancelLease", "db.finishJira",
		"db.stopConnection", "db.deferIntake", "db.clearIntake", "file.artifact",
	}
	for _, point := range points {
		for _, edge := range []fault.Edge{fault.Before, fault.After} {
			t.Run(point+"/"+string(edge), func(t *testing.T) { testTransactionFault(t, point, edge) })
		}
	}
}

func testTransactionFault(t *testing.T, point string, edge fault.Edge) {
	ctx := context.Background()
	dir := t.TempDir()
	fail := errors.New("simulated interruption")
	hook := func(p string, e fault.Edge) error {
		if p == point && e == edge {
			return fail
		}
		return nil
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if point == "db.schema" {
		_, err := OpenWithFaults(dir, hook)
		if !errors.Is(err, fail) {
			t.Fatal(err)
		}
		raw, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
		must(err)
		var version int
		must(raw.QueryRow("PRAGMA user_version").Scan(&version))
		must(raw.Close())
		if (version == 1) != (edge == fault.After) {
			t.Fatal(version)
		}
		db, err := Open(dir)
		must(err)
		must(db.Close())
		return
	}
	db, err := Open(dir)
	must(err)
	defer func() { db.Close() }()
	r := contract.Run{ID: "run", Status: "running", Phase: "implement", Publish: true, JiraRoute: "test", Documents: []contract.Document{{ID: "1"}}}
	r.Profile.Limits.Attempts = 2
	if point != "db.create" {
		_, err = db.Create(ctx, r, contract.ID(), "initial", nil)
		must(err)
	}
	var j contract.Job
	if point == "db.startJob" || point == "db.finishJob" || point == "db.recover" {
		j, err = db.Reserve(ctx, r.ID, "implement", "author", "target", 1)
		must(err)
		if point == "db.finishJob" {
			must(db.StartJob(ctx, j))
		}
		if point == "db.recover" {
			must(db.Update(ctx, r.ID, func(cur *contract.Run) error { cur.Status = "interrupted"; return nil }))
		}
	}
	var e JiraEvent
	if point == "db.postIntent" || point == "db.cancelLease" || point == "db.finishJira" {
		e, err = db.NextJira(ctx)
		must(err)
	}
	b := contract.Batch{ID: "batch", Revision: 1}
	if point == "db.applyBatch" {
		_, err = db.CreateBatch(ctx, b, nil, nil, contract.ID(), "seed")
		must(err)
	}
	if point == "db.clearIntake" {
		must(db.DeferIntake(ctx, "route", "1", "test", 30))
	}
	a, err := db.File(r.ID, j.ID, "result", []byte("ok"), nil)
	must(err)
	action := contract.Action{OperationID: contract.ID(), ExpectedRevision: 1, Action: "pause"}
	change := func(cur *contract.Run) error { cur.Task = "updated"; return nil }
	db.Fault = hook
	query := "SELECT json_extract(data,'$.task_text')='updated' FROM runs"
	switch point {
	case "db.get":
		_, err = db.Get(ctx, r.ID)
	case "db.metrics":
		_, err = db.Metrics(ctx, r.ID)
	case "db.receipt":
		_, err = db.Receipt(ctx, action.OperationID, "digest")
	case "db.snapshot":
		_, err = db.Snapshot(ctx)
	case "db.create":
		_, err = db.Create(ctx, r, action.OperationID, "digest", nil)
		query = "SELECT EXISTS(SELECT 1 FROM runs)"
	case "db.apply":
		_, err = db.Apply(ctx, r.ID, action, func(cur *contract.Run, _ *sql.Tx) error { return change(cur) })
	case "db.update":
		err = db.Update(ctx, r.ID, change)
	case "db.review":
		err = db.UpdateReview(ctx, r.ID, change)
	case "db.complete":
		err = db.Complete(ctx, r.ID, change, nil)
	case "db.createBatch":
		_, err = db.CreateBatch(ctx, b, nil, nil, action.OperationID, "digest")
		query = "SELECT EXISTS(SELECT 1 FROM batches)"
	case "db.applyBatch":
		_, err = db.ApplyBatch(ctx, b.ID, action)
		query = "SELECT json_extract(data,'$.revision')=2 FROM batches"
	case "db.register":
		err = db.Register(ctx, a)
		query = "SELECT EXISTS(SELECT 1 FROM artifacts)"
	case "db.reserve":
		_, err = db.Reserve(ctx, r.ID, "implement", "author", "target", 1)
		query = "SELECT EXISTS(SELECT 1 FROM jobs)"
	case "db.startJob":
		err = db.StartJob(ctx, j)
		query = "SELECT status='running' FROM attempts"
	case "db.finishJob":
		err = db.Finish(ctx, j, a, true, nil)
		query = "SELECT status!='running' FROM attempts"
	case "db.recover":
		err = db.Recover(ctx)
		query = "SELECT status='interrupted' FROM attempts"
	case "db.leaseJira":
		_, err = db.NextJira(ctx)
		query = "SELECT next_at>0 FROM jira_outbox"
	case "db.postIntent":
		err = db.PostingJira(ctx, e, true)
		query = "SELECT posted FROM jira_outbox"
	case "db.cancelLease":
		err = db.CancelJiraLease(ctx, e)
		query = "SELECT next_at=0 FROM jira_outbox"
	case "db.finishJira":
		err = db.FinishJira(ctx, e, "confirmed", "test", 0)
		query = "SELECT state='confirmed' FROM jira_outbox"
	case "db.stopConnection":
		err = db.StopConnection(ctx, "conn", "test")
		query = "SELECT EXISTS(SELECT 1 FROM connection_health)"
	case "db.deferIntake":
		err = db.DeferIntake(ctx, "route", "1", "test", 30)
		query = "SELECT EXISTS(SELECT 1 FROM intake_failures)"
	case "db.clearIntake":
		err = db.ClearIntakeFailure(ctx, "route", "1")
		query = "SELECT NOT EXISTS(SELECT 1 FROM intake_failures)"
	case "file.artifact":
		a, err = db.File(r.ID, "", "task", []byte("task"), nil)
	}
	if !errors.Is(err, fail) {
		t.Fatalf("missed failpoint: %v", err)
	}
	must(db.Close())
	db, err = Open(dir)
	must(err)
	var integrity string
	must(db.DB.QueryRow("PRAGMA integrity_check").Scan(&integrity))
	if integrity != "ok" {
		t.Fatal(integrity)
	}
	if point == "file.artifact" {
		data, err := os.ReadFile(filepath.Join(db.RunDir(r.ID), a.Path))
		if edge == fault.Before && !os.IsNotExist(err) || edge == fault.After && string(data) != "task" {
			t.Fatalf("artifact: %s %v", data, err)
		}
		return
	}
	want := edge == fault.After && point != "db.get" && point != "db.snapshot" && point != "db.metrics" && point != "db.receipt"
	var effect bool
	must(db.DB.QueryRow("SELECT coalesce((" + query + "),0)").Scan(&effect))
	if effect != want {
		t.Fatalf("effect=%t want %t: %s", effect, want, query)
	}
	if point == "db.apply" || point == "db.applyBatch" || point == "db.create" || point == "db.createBatch" {
		var receipt bool
		must(db.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM controls WHERE id=?)", action.OperationID).Scan(&receipt))
		if receipt != effect {
			t.Fatal("receipt detached from write")
		}
	}
}
