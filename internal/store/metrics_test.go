package store

import (
	"context"
	"errors"
	"math"
	"testing"

	"reviewloop/internal/contract"
)

func TestMetricsRetryReuseAndDistinctFindings(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	in, cache, out := 2., 1., 4.
	r := contract.Run{ID: contract.ID(), Status: "running"}
	r.Profile.Limits.Attempts = 2
	r.Profile.Models = map[string]contract.Model{"planner": {Pricing: &contract.Pricing{Input: &in, Cached: &cache, Output: &out}}}
	if _, err = db.Create(ctx, r, contract.ID(), "test", nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		j, err := db.Reserve(ctx, r.ID, "plan", "planner", "target", 1)
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if !j.Reusable {
				t.Fatal("cached job not reused")
			}
			break
		}
		j.Usage = &contract.Usage{Turns: 1, Input: 100, Cached: 40, Output: 10}
		var cause error
		if i == 0 {
			cause = errors.New("invalid output")
		}
		if err = db.Finish(ctx, j, contract.Artifact{}, i == 1, cause); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"first", "second", "second"} {
		err = db.UpdateReview(ctx, r.ID, func(cur *contract.Run) error {
			cur.Findings = []contract.Finding{{ID: id, Reviewer: "review_correctness", Title: "same", Location: "file:1", Scenario: "same"}}
			cur.Decisions = []contract.Decision{{FindingID: id, Verdict: "confirmed"}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	m, err := db.Metrics(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	a := m.Total
	if a.Attempts != 2 || a.Failed != 1 || a.Input != 200 || a.Cached != 80 || a.Output != 20 || a.Cost == nil || math.Abs(*a.Cost-0.0004) > 1e-10 || a.Confirmed != 2 || a.Unique != 1 {
		t.Fatalf("unexpected metrics %+v", a)
	}
	a.add(contract.Job{}, r.Profile.Models["planner"].Pricing)
	if a.Cost != nil || a.UnknownUsage != 1 {
		t.Fatalf("missing usage counted as free: %+v", a)
	}
}

func TestQueueSkipsHistoryAndPausedBatches(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, status := range []string{"queued", "delivered", "running", "queued"} {
		r := contract.Run{ID: contract.ID(), Status: status}
		b := contract.Batch{ID: contract.ID(), Parallelism: 3}
		r.BatchID = b.ID
		b.RunIDs = []string{r.ID}
		if _, err = db.CreateBatch(ctx, b, []contract.Run{r}, nil, contract.ID(), b.ID); err != nil {
			t.Fatal(err)
		}
	}
	q, err := db.Queue(ctx)
	if err != nil || len(q) != 2 || q[0].Parallelism != 3 {
		t.Fatalf("initial queue: %d, %v", len(q), err)
	}
	if _, err = db.DB.Exec("UPDATE batches SET data=json_set(CAST(data AS TEXT),'$.paused',json('true')) WHERE id=?", q[0].Run.BatchID); err != nil {
		t.Fatal(err)
	}
	next, err := db.Queue(ctx)
	if err != nil || len(next) != 1 || next[0].Run.ID != q[1].Run.ID {
		t.Fatalf("filtered queue: %d, %v", len(next), err)
	}
}
