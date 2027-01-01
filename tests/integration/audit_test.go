package integration

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestAuditAnswerReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	p := profile(t)
	p.HumanValidatePlan = true
	receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST", Repo: repo(t), Base: "main", Task: "fixture_slow_author", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	id := receipt.RunID
	done := make(chan struct{})
	go func() { defer close(done); svc.Loop() }()
	defer func() { cancel(); <-done }()
	wait := func() contract.Run {
		for {
			r, err := db.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if r.Status == "attention_required" {
				if r.Stop.Category != "human_plan_approval" {
					t.Fatal(r.Stop)
				}
				return r
			}
			time.Sleep(time.Millisecond * 20)
		}
	}
	r := wait()
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: r.Revision, Action: "answer"}
	a.Params.Text = "also test"
	orig, err := svc.Action(ctx, id, a)
	if err != nil {
		t.Fatal(err)
	}
	r = wait()
	approve := contract.Action{OperationID: contract.ID(), ExpectedRevision: r.Revision, Action: "approve_plan"}
	approve.Params.PlanVersion = r.PlanVersion
	if _, err = svc.Action(ctx, id, approve); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err = os.Stat(filepath.Join(db.RunDir(id), "execution", "author-started")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond * 20)
	}
	before, err := db.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := svc.Action(ctx, id, a)
	if err != nil {
		t.Fatal(err)
	}
	after, err := db.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("receipt %v/%v, before %s/%s, after %s/%s", orig.Revision, dup.Revision, before.Phase, before.Status, after.Phase, after.Status)
	if before.Status != "running" || before.Phase != "implement" || dup.Revision != orig.Revision {
		t.Fatal("unexpected replay preconditions or receipt")
	}
	if after.Status != "running" {
		t.Errorf("duplicate answer interrupted active work")
	}
}
