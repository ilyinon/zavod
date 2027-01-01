package control

import (
	"context"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/store"
)

func TestParkedRunsKeepLocksAndFreeSlots(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(ctx, db)
	defer s.Shutdown()
	ids := []string{}
	for i, repo := range []string{"one", "two", "one", "three", "four"} {
		r := contract.Run{ID: contract.ID(), Repo: repo, Status: "queued", Phase: "invalid"}
		if i < 2 {
			r.NextPoll = time.Now().Add(time.Minute).UnixMilli()
			r.Phase = "await_ci"
		}
		if i == 0 || i == 3 {
			r.Resources = []string{"shared"}
		}
		ids = append(ids, r.ID)
		if _, err = db.Create(ctx, r, contract.ID(), "seed", nil); err != nil {
			t.Fatal(err)
		}
	}
	s.schedule()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r, err := db.Get(ctx, ids[4])
		if err != nil {
			t.Fatal(err)
		}
		if r.Status == "attention_required" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("independent run was not dispatched")
		}
		time.Sleep(time.Millisecond * 10)
	}
	for _, id := range ids[:4] {
		r, err := db.Get(ctx, id)
		if err != nil || r.Status != "queued" {
			t.Fatalf("reservation lost %s %v", r.Status, err)
		}
	}
}
