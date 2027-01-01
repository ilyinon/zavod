package integration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/fault"
	"reviewloop/internal/provider"
	"reviewloop/internal/store"
)

func TestProviderFaults(t *testing.T) {
	for _, point := range []string{"provider.codex", "provider.http"} {
		for _, edge := range []fault.Edge{fault.Before, fault.After} {
			t.Run(point+"/"+string(edge), func(t *testing.T) {
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { calls.Add(1); w.WriteHeader(http.StatusOK) }))
				defer srv.Close()
				p := profile(t)
				if point == "provider.http" {
					p.Connections["http"] = contract.Connection{Provider: "openai", BaseURL: srv.URL, API: "responses", MaxConcurrency: 1}
					p.Models["planner"] = contract.Model{Connection: "http", Model: "fixture"}
				}
				c := provider.New()
				lost := errors.New("lost response")
				c.Fault = func(name string, e fault.Edge) error {
					if name == point && edge == e {
						return lost
					}
					return nil
				}
				dir := t.TempDir()
				j := contract.Job{ID: contract.ID(), AttemptID: contract.ID(), Role: "planner", Target: "abc"}
				_, _, err := c.Call(context.Background(), provider.Request{Job: j, Profile: p, Root: t.TempDir(), ExecutionDir: dir, Prompt: "Role planner. Target abc."})
				if !errors.Is(err, lost) {
					t.Fatal(err)
				}
				if point == "provider.codex" {
					if _, err = os.Stat(filepath.Join(dir, j.AttemptID+".final.json")); err == nil {
						calls.Add(1)
					} else if !os.IsNotExist(err) {
						t.Fatal(err)
					}
				}
				if calls.Load() != map[fault.Edge]int32{fault.Before: 0, fault.After: 1}[edge] {
					t.Fatal("unexpected provider calls", calls.Load())
				}
			})
		}
	}
}

func TestLocalRecoveryFaults(t *testing.T) {
	for _, point := range []string{"db.create", "check.setup", "git.commit", "db.complete"} {
		for _, edge := range []fault.Edge{fault.Before, fault.After} {
			t.Run(point+"/"+string(edge), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
				defer cancel()
				var fired atomic.Bool
				lost := errors.New("interruption")
				db, err := store.OpenWithFaults(t.TempDir(), func(name string, e fault.Edge) error {
					if name == point && e == edge && fired.CompareAndSwap(false, true) {
						return lost
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				svc := control.New(ctx, db)
				defer svc.Shutdown()
				p := profile(t)
				p.Checks.Setup = []contract.Command{{ID: "setup", Argv: []string{"sh", "-c", "true"}}}
				in := contract.CreateRun{OperationID: contract.ID(), Key: "FAULT-1", Repo: repo(t), Base: "main", Task: "Add implemented.txt", Profile: p}
				rec, err := svc.Create(ctx, in)
				if point == "db.create" {
					if !errors.Is(err, lost) {
						t.Fatal(err)
					}
					rec, err = svc.Create(ctx, in)
				}
				if err != nil {
					t.Fatal(err)
				}
				run := func() contract.Run {
					svc.Engine.Execute(ctx, rec.RunID)
					r, err := db.Get(ctx, rec.RunID)
					if err != nil {
						t.Fatal(err)
					}
					return r
				}
				r := run()
				if !fired.Load() {
					t.Fatalf("missed %s %+v", point, r.Stop)
				}
				committed := point == "db.create" || point == "db.complete" && edge == fault.After
				if !committed {
					if r.Status != "attention_required" || r.VerifiedAt != "" || point == "check.setup" && r.Prepared {
						t.Fatalf("unsafe completion %s %+v", r.Status, r.Stop)
					}
					a := contract.Action{Action: "resume", ExpectedRevision: r.Revision, OperationID: contract.ID()}
					a.Params.Reason = "retry"
					if _, err = svc.Action(ctx, r.ID, a); err != nil {
						t.Fatal(err)
					}
					r = run()
				}
				if r.Status != "verified_local" || !r.Prepared || r.Gates["code"].SHA != r.CandidateSHA || r.VerifiedAt == "" {
					t.Fatalf("unsafe recovery %s %+v", r.Status, r.Stop)
				}
				snapshot, err := db.Snapshot(ctx)
				if err != nil || len(snapshot.Runs) != 1 {
					t.Fatal("duplicate run", err)
				}
			})
		}
	}
}
