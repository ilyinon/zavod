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

func TestConflictingCIWaitsDrain(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel_resume", true: "persisted_overlap"}[legacy], func(t *testing.T) {
			ctx := context.Background()
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s := New(ctx, db)
			defer s.Shutdown()
			park := func() contract.Run {
				past := time.Now().Add(-time.Minute).UnixMilli()
				r := contract.Run{ID: contract.ID(), Repo: "one", Status: "queued", Phase: "await_ci", NextPoll: past, CIDeadline: past}
				res, err := db.Create(ctx, r, contract.ID(), "seed", nil)
				if err != nil {
					t.Fatal(err)
				}
				return *res.Run
			}
			action := func(r contract.Run, name string) contract.Run {
				a := contract.Action{OperationID: contract.ID(), ExpectedRevision: r.Revision, Action: name}
				a.Params.Reason = "test"
				res, err := s.Action(ctx, r.ID, a)
				if err != nil {
					t.Fatal(err)
				}
				return *res.Run
			}
			a := park()
			if !legacy {
				a = action(a, "cancel")
			}
			b := park()
			first, second := a, b
			if !legacy {
				a = action(a, "resume")
				if a.NextPoll != 0 {
					t.Fatal("resumed with obsolete reservation")
				}
				first, second = b, a
			}
			for i, want := range []contract.Run{first, second} {
				s.schedule()
				deadline := time.Now().Add(3 * time.Second)
				for {
					got, err := db.Get(ctx, want.ID)
					if err != nil {
						t.Fatal(err)
					}
					s.mu.Lock()
					_, busy := s.active[want.ID]
					s.mu.Unlock()
					if !busy && got.Stop != nil && got.Stop.Category == "ci_timeout" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("wait %d stuck: %s %+v", i, got.Status, got.Stop)
					}
					time.Sleep(time.Millisecond * 10)
				}
				if i == 0 {
					got, err := db.Get(ctx, second.ID)
					if err != nil || got.Status != "queued" {
						t.Fatalf("lost reservation: %s %v", got.Status, err)
					}
				}
			}
		})
	}
}
