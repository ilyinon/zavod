package integration

import (
	"context"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestAnswerAndRestart(t *testing.T) {
	for _, tc := range []string{"setup_failed", "cancel_before_prepare", "mixed_verdict"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			dir := t.TempDir()
			open := func() (*store.Store, *control.Service) {
				db, err := store.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				if err = db.Recover(ctx); err != nil {
					t.Fatal(err)
				}
				return db, control.New(ctx, db)
			}
			db, svc := open()
			defer func() { svc.Shutdown(); db.Close() }()
			p := profile(t)
			task := "Add implemented.txt"
			if tc == "mixed_verdict" {
				task += " fixture_major_once fixture_mixed"
			} else if tc == "setup_failed" {
				p.Checks.Setup = []contract.Command{{ID: "setup", Argv: []string{"sh", "-c", "exit 9"}}}
			}
			rec, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST-1", Repo: repo(t), Base: "main", Task: task, Profile: p})
			if err != nil {
				t.Fatal(err)
			}
			get := func() contract.Run {
				r, err := db.Get(ctx, rec.RunID)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			act := func(name string) {
				a := contract.Action{OperationID: contract.ID(), ExpectedRevision: get().Revision, Action: name}
				a.Params.Reason = "operator decision"
				a.Params.Text = "Keep all requirements. Use implemented.txt."
				if _, err := svc.Action(ctx, rec.RunID, a); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "cancel_before_prepare" {
				act("cancel")
			} else {
				svc.Engine.Execute(ctx, rec.RunID)
			}
			before := get()
			if before.Stop == nil {
				t.Fatal("expected stop")
			}
			if tc == "mixed_verdict" {
				if len(before.Ledger) != 2 || before.Stop.Category != "clarification_required" {
					t.Fatalf("lost mixed decisions: %+v", before.Ledger)
				}
				verdicts := map[string]bool{}
				for _, v := range before.Ledger {
					verdicts[v.Decision.Verdict] = true
				}
				if !verdicts["confirmed"] || !verdicts["unresolved"] {
					t.Fatal(verdicts)
				}
			} else if before.Prepared || before.Phase != "prepare" {
				t.Fatal("unexpected preparation")
			}
			act("answer")
			svc.Shutdown()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, svc = open()
			cur := get()
			for id := range before.Ledger {
				if !cur.Ledger[id].Pending() {
					t.Fatal("blocker lost on restart", id)
				}
			}
			if !before.Prepared && cur.Phase != "prepare" {
				t.Fatal("skipped setup")
			}
			svc.Engine.Execute(ctx, rec.RunID)
			r := get()
			if tc == "setup_failed" {
				if r.Status != "attention_required" || r.Phase != "prepare" || r.Prepared || r.Gates["code"].SHA != "" {
					t.Fatal("accepted failed setup")
				}
				return
			}
			if r.Status != "verified_local" || !r.Prepared {
				t.Fatalf("%s %s %+v", r.Status, r.Phase, r.Stop)
			}
			for id, old := range before.Ledger {
				v := r.Ledger[id]
				if v.Pending() || v.Decision.Verdict != "disproved" || v.Evidence == old.Evidence || v.LastTarget != r.CandidateSHA {
					t.Fatalf("missing explicit recheck: %+v", v)
				}
			}
		})
	}
}
