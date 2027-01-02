package control

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
	"reviewloop/internal/store"
)

// One byte selects an action and a run. Keep the oracle independent of Run.Actions.
func FuzzControllerTransitions(f *testing.F) {
	f.Add([]byte{3, 0, 5, 1})
	f.Add([]byte{10, 6, 8, 5})
	f.Add([]byte{12, 14})
	for seed := uint64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewPCG(seed, 42))
		// Publish, cancel, restart, resume, cancel, answer, feedback, restart.
		steps := []byte{3, 0, 5, 1, 0, 2, 10, 5, 12, 14}
		for range 54 {
			steps = append(steps, byte(rng.IntN(18)))
		}
		f.Add(steps)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 96 {
			t.Skip()
		}
		t.Setenv("TEST_READBACK", "fixture")
		ctx := context.Background()
		dir := t.TempDir()
		var db *store.Store
		var svc *Service
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		open := func() {
			var err error
			db, err = store.Open(dir)
			must(err)
			must(db.Recover(ctx))
			svc = New(ctx, db)
			svc.Engine.Publication.HTTP.Transport = &readbackTransport{allowDraft: true}
		}
		closeDB := func() { svc.Shutdown(); must(db.Close()) }
		open()
		defer closeDB()
		raw, err := os.ReadFile("../../examples/profile.codex.json")
		must(err)
		var profile contract.Profile
		must(contract.Decode(raw, &profile))
		profile.GitLab = &contract.GitLab{BaseURL: "https://gitlab.fixture", ProjectID: 42, TargetBranch: "main", AuthEnv: "TEST_READBACK", ReviewerIDs: []int{12}, PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}}
		type model struct {
			id, status, phase string
			rev               int64
			pending           bool
			last              contract.Action
			receipt           int64
		}
		runs := []model{{status: "verified_local", phase: "publish"}, {status: "delivered", phase: "verify_delivery"}, {status: "queued", phase: "prepare"}}
		for i := range runs {
			m := &runs[i]
			m.id = contract.ID()
			a, err := db.File(m.id, "", "task", []byte("task"), nil)
			must(err)
			r := contract.Run{ID: m.id, Status: m.status, Phase: m.phase, Profile: profile, Task: "task", InputVersion: "v1", InputArtifacts: []string{a.ID}, Prepared: i != 2, Branch: "feature", CandidateSHA: "candidate", Gates: map[string]contract.Gate{"checks": {}, "code": {}, "plan": {}}}
			if i == 1 {
				r.Publish = true
				r.Publication = &contract.Publication{Ready: true, CandidateSHA: "candidate", TargetSHA: "target", MRIID: 11, UserID: 7}
			}
			if i == 2 {
				r.Gates = nil
				r.Ledger = map[string]contract.Resolution{"major": {Stage: "code_review", Status: "open", Decision: contract.Decision{FindingID: "major", Verdict: "confirmed"}}}
			}
			rec, err := db.Create(ctx, r, contract.ID(), "seed", []contract.Artifact{a})
			must(err)
			m.rev = rec.Revision
		}
		check := func(step, i int) contract.Run {
			t.Helper()
			m := runs[i]
			r, err := db.Get(ctx, m.id)
			must(err)
			if r.Revision != m.rev || r.Status != m.status || r.Phase != m.phase || r.Prepared != (i != 2) {
				t.Fatalf("step %d run %d got %s/%s rev %d want %s/%s rev %d", step, i, r.Status, r.Phase, r.Revision, m.status, m.phase, m.rev)
			}
			if i == 2 && (!r.Ledger["major"].Pending() || r.Ledger["major"].Decision.Verdict != "confirmed") {
				t.Fatalf("lost blocker at %d", step)
			}
			if m.pending && (len(r.Notes) != 1 || !r.Notes[0].Pending || r.Publication.Ready || r.FeedbackRounds != 1) {
				t.Fatalf("lost or duplicated feedback at %d", step)
			}
			return r
		}
		for step, b := range data {
			i := int(b/6) % len(runs)
			m := &runs[i]
			name := []string{"cancel", "resume", "answer", "publish", "feedback", "restart"}[b%6]
			if name == "restart" {
				closeDB()
				open()
				for j, old := range runs {
					if old.last.OperationID != "" {
						rec, err := svc.Action(ctx, old.id, old.last)
						must(err)
						if rec.Revision != old.receipt {
							t.Fatal("unstable receipt after restart")
						}
					}
					check(step, j)
				}
				continue
			}
			before := check(step, i)
			a := contract.Action{Action: name, OperationID: contract.ID(), ExpectedRevision: m.rev}
			a.Params.Text = "additional input"
			a.Params.Reason = "operator"
			next, phase := "", m.phase
			switch name {
			case "cancel":
				if m.status == "queued" || m.status == "cancelled" {
					next = "cancelled"
				}
			case "resume":
				if m.status == "cancelled" {
					next = "queued"
				}
			case "answer":
				if m.status == "cancelled" || m.status == "verified_local" {
					next, phase = "queued", "plan"
					if i == 2 {
						phase = "prepare"
					}
				}
			case "publish":
				if m.status == "verified_local" {
					next, phase = "queued", "publish"
				}
			case "feedback":
				if m.status == "delivered" {
					next, phase = "queued", "implement"
					m.pending = true
					m.rev++ // Draft confirmation completes the feedback receipt.
				}
			}
			rec, err := svc.Action(ctx, m.id, a)
			if next == "" {
				if err == nil || contract.Digest(check(step, i)) != contract.Digest(before) {
					t.Fatalf("step %d accepted or mutated on rejected %s", step, name)
				}
				continue
			}
			if err != nil {
				t.Fatalf("step %d %s: %v", step, name, err)
			}
			m.rev++
			m.status, m.phase = next, phase
			m.last, m.receipt = a, rec.Revision
			if rec.Revision != m.rev {
				t.Fatal("stale receipt")
			}
			replay, err := svc.Action(ctx, m.id, a)
			must(err)
			if replay.Revision != m.rev {
				t.Fatal("non-idempotent replay")
			}
			r := check(step, i)
			if name == "answer" && (len(r.Gates) != 0 || r.InputVersion == before.InputVersion) {
				t.Fatal("answer kept stale evidence")
			}
			if name == "publish" && !r.Publish {
				t.Fatal("publish intent lost")
			}
		}
	})
}

func TestCancelCommitAcknowledgement(t *testing.T) {
	for _, edge := range []fault.Edge{fault.Before, fault.After} {
		t.Run(string(edge), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			lost := errors.New("commit acknowledgement lost")
			db, err := store.OpenWithFaults(t.TempDir(), func(p string, e fault.Edge) error {
				if p == "db.apply" && e == edge {
					return lost
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			svc := New(ctx, db)
			defer svc.Shutdown()
			r := contract.Run{ID: contract.ID(), Status: "running"}
			rec, err := db.Create(ctx, r, contract.ID(), "seed", nil)
			if err != nil {
				t.Fatal(err)
			}
			worker, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan struct{})
			context.AfterFunc(worker, func() { close(done) })
			svc.active[r.ID] = active{run: r, cancel: stop, done: done}
			a := contract.Action{OperationID: contract.ID(), Action: "cancel", ExpectedRevision: rec.Revision}
			a.Params.Reason = "stop worker"
			receipt, err := svc.Action(ctx, r.ID, a)
			cur, readErr := db.Get(ctx, r.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if edge == fault.Before {
				if !errors.Is(err, lost) || cur.Status != "running" || worker.Err() != nil {
					t.Fatal("rolled-back cancel affected worker", err)
				}
			} else if err != nil || cur.Status != "cancelled" || worker.Err() == nil || cur.Revision != receipt.Revision {
				t.Fatal("committed cancel lost", err)
			}
		})
	}
}
