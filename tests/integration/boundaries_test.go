package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func TestNoOpRequiresCriteria(t *testing.T) {
	for _, tc := range []string{"missing_criteria", "stable", "target_moved", "target_pipeline_replaced"} {
		t.Run(tc, func(t *testing.T) { testNoOp(t, tc) })
	}
}
func testNoOp(t *testing.T, tc string) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	project := repo(t)
	if err = os.WriteFile(filepath.Join(project, "implemented.txt"), []byte("done\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = workspace.Git(ctx, project, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err = workspace.Git(ctx, project, "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "-m", "existing"); err != nil {
		t.Fatal(err)
	}
	sha, err := workspace.Git(ctx, project, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	var replaced atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != "GET" {
			t.Error("unexpected write")
			w.WriteHeader(400)
			return
		}
		path := strings.TrimPrefix(q.URL.Path, "/api/v4/projects/42")
		pipeline := map[string]any{"id": 25, "ref": "main", "sha": sha, "status": "success"}
		var value any
		switch path {
		case "/repository/branches/main":
			head, e := workspace.Git(ctx, project, "rev-parse", "HEAD")
			if e != nil {
				t.Error(e)
			}
			value = map[string]any{"commit": map[string]string{"id": head}}
		case "/pipelines":
			if replaced.Load() {
				pipeline["id"] = 26
				pipeline["status"] = "failed"
			}
			value = []any{pipeline}
		case "/pipelines/25":
			value = pipeline
		case "/pipelines/25/jobs":
			value = []any{map[string]any{"id": 2, "name": "unit", "pipeline": pipeline, "status": "success"}}
		case "/pipelines/25/bridges":
			if tc == "target_pipeline_replaced" {
				replaced.Store(true)
			}
			if tc == "target_moved" {
				if _, e := workspace.Git(ctx, project, "-c", "user.name=T", "-c", "user.email=t@example.org", "revert", "--no-edit", sha); e != nil {
					t.Error(e)
				}
			}
			value = []any{}
		default:
			t.Error(path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(value)
	}))
	defer server.Close()
	t.Setenv("NOOP_TOKEN", "local-token")
	p := profile(t)
	p.GitLab = &contract.GitLab{BaseURL: server.URL, AuthEnv: "NOOP_TOKEN", ProjectID: 42, TargetBranch: "main", TargetPolicy: "require_same_target", PipelineKind: "branch", RequiredJobs: []string{"unit"}}
	p.Criteria = nil
	if tc != "missing_criteria" {
		p.Criteria = []contract.Criterion{{ID: "done", Source: "TASK-1", Expected: "implemented.txt contains done", Check: "file"}}
	}
	res, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TASK-1", Repo: project, Base: "main", Task: "fixture_noop create missing.txt", Profile: p, Publish: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Engine.Execute(ctx, res.RunID)
	r, err := db.Get(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if tc == "stable" {
		if r.Status != "already_fixed" || !r.Publication.Ready {
			t.Fatalf("status %s stop %+v", r.Status, r.Stop)
		}
		return
	}
	if tc == "target_pipeline_replaced" && !replaced.Load() {
		t.Fatal("pipeline race not exercised")
	}
	if tc == "target_moved" || tc == "target_pipeline_replaced" {
		if r.Status != "attention_required" || r.Stop == nil || r.Stop.Category != "evidence_stale" || r.Publication != nil && r.Publication.Ready {
			t.Fatalf("status %s stop %+v", r.Status, r.Stop)
		}
		return
	}
	_, missing := workspace.Git(ctx, project, "show", sha+":missing.txt")
	t.Logf("status=%s, target missing requested file=%v, criteria=%d", r.Status, missing != nil, len(p.Criteria))
	if r.Status != "attention_required" || r.Stop == nil || r.Stop.Category != "insufficient_evidence" || missing == nil {
		t.Fatalf("status %s stop %+v", r.Status, r.Stop)
	}
}

func TestVerificationBoundaries(t *testing.T) {
	for _, tc := range []string{"same_sha", "transient_fixture", "limits", "bugfix", "baseline"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s := control.New(ctx, db)
			defer s.Shutdown()
			p := profile(t)
			task := "Add implemented.txt"
			switch tc {
			case "same_sha":
				task += " fixture_major_once fixture_persistent"
			case "transient_fixture":
				p.Checks.Before = []contract.Command{{ID: "prepare", Argv: []string{"sh", "-c", "echo ready > implemented.txt"}}}
				p.Checks.Required = []contract.Command{{ID: "verify", Argv: []string{"grep", "-qx", "ready", "implemented.txt"}}}
				p.Checks.After = []contract.Command{{ID: "restore", Argv: []string{"sh", "-c", "echo done > implemented.txt"}}}
				task += " with ready"
			case "limits":
				p.Limits.WallSeconds = 1
			}
			receipt, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "AUDIT-1", Repo: repo(t), Base: "main", Task: task, Profile: p, Bugfix: tc == "bugfix"})
			if err != nil {
				t.Fatal(err)
			}
			id := receipt.RunID
			if tc == "limits" {
				if err := db.Update(ctx, id, func(r *contract.Run) error {
					r.CreatedAt = time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			s.Engine.Execute(ctx, id)
			r, err := db.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "limits" {
				t.Logf("first stop=%+v, actions=%v", r.Stop, r.AllowedActions)
				a := contract.Action{OperationID: contract.ID(), Action: "extend", ExpectedRevision: r.Revision}
				a.Params.Budget = "wall_seconds"
				a.Params.Add = 120
				if _, err := s.Action(ctx, id, a); err != nil {
					t.Fatal(err)
				}
				s.Engine.Execute(ctx, id)
				r, err = db.Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if r.Status != "verified_local" {
					t.Fatal(r.Stop)
				}
				return
			}
			if tc == "bugfix" {
				if r.Stop == nil || r.Stop.Category != "regression_required" {
					t.Fatal(r.Status, r.Stop)
				}
				return
			}
			if tc == "transient_fixture" {
				if r.Status == "verified_local" || r.Gates["checks"].SHA != "" {
					t.Fatal("verified modified tree")
				}
				return
			}
			if tc == "same_sha" && r.Status != "attention_required" {
				t.Fatal("forgot confirmed blocker")
			}
			if tc == "baseline" && r.Status != "verified_local" {
				t.Fatal(r.Stop)
			}
			metrics, err := db.Metrics(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "same_sha" && (len(r.Ledger) == 0 || r.Stop == nil || r.Stop.Category != "clarification_required") {
				t.Fatal(r.Stop, r.Ledger)
			}
			if tc == "baseline" && (!metrics.AutonomousComplete || metrics.ElapsedMS == nil || !metrics.FirstPass) {
				t.Fatal(metrics)
			}
		})
	}
}

func TestRegressionFirst(t *testing.T) {
	fakeRegressionDocker(t)
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	p := profile(t)
	p.RegressionImage = "go@sha256:" + strings.Repeat("b", 64)
	for _, v := range []string{"0", "1"} {
		dir := repo(t)
		if err := os.WriteFile(filepath.Join(dir, "sample.go"), []byte("package sample\nfunc Value()int{return "+v+"}\n"), 0644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "."}, {"-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "base"}} {
			if _, err := workspace.Git(ctx, dir, args...); err != nil {
				t.Fatal(err)
			}
		}
		res, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST-" + v, Repo: dir, Base: "main", Task: "fixture_go_probe Fix Value", Bugfix: true, Profile: p})
		if err != nil {
			t.Fatal(err)
		}
		svc.Engine.Execute(ctx, res.RunID)
		r, err := db.Get(ctx, res.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if v == "0" && (r.Status != "verified_local" || r.RegressionProof == "" || len(r.Probes) != 1) {
			t.Fatal(r.Status, r.Stop)
		}
		if v == "1" && (r.Status != "attention_required" || r.AuthorArtifact != "" || r.RegressionProof != "") {
			t.Fatal("green baseline accepted", r.Status)
		}
	}
}

func TestProviderFallback(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "unavailable", 503) }))
	defer srv.Close()
	p := profile(t)
	p.Fallbacks = map[string]contract.Model{"planner": p.Models["planner"]}
	p.Connections["bad"] = contract.Connection{Provider: "openai", BaseURL: srv.URL, API: "responses", OutputFormat: "json_schema", MaxConcurrency: 1}
	p.Models["planner"] = contract.Model{Connection: "bad", Model: "fake"}
	rec, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST-1", Repo: repo(t), Base: "main", Task: "add implemented.txt", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	svc.Engine.Execute(ctx, rec.RunID)
	r, err := db.Get(ctx, rec.RunID)
	if err != nil || r.Status != "verified_local" {
		t.Fatal(r.Stop, err)
	}
	jobs, err := db.Jobs(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.Role == "planner" && j.Attempts == 2 && j.UsedModel != nil && j.UsedModel.Connection == "codex-main" {
			return
		}
	}
	t.Fatal("expected primary then fallback")
}

func TestCandidateTreeEvidence(t *testing.T) {
	for _, tc := range []string{"ignored", "revert"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			svc := control.New(ctx, db)
			defer svc.Shutdown()
			project := repo(t)
			files := map[string]string{"implemented.txt": "done\n"}
			p := profile(t)
			p.Criteria = nil
			task := "create missing.txt fixture_" + tc
			p.Checks.Required = []contract.Command{{ID: "file", Argv: []string{"test", "-f", "implemented.txt"}}}
			if tc == "ignored" {
				files = map[string]string{"go.mod": "module example.org/demo\n\ngo 1.23\n", "demo.go": "package demo\nfunc Value() int {return generated()}\n", ".gitignore": "generated.go\n"}
				task = "Fix compilation and add implemented.txt fixture_ignored fixture_persistent"
				p.Limits.CheckCycles = 1
				p.Checks.Required = []contract.Command{{ID: "build", Argv: []string{"go", "build", "."}}}
			}
			if tc == "revert" {
				task += " fixture_major_once fixture_noop"
			}
			for name, data := range files {
				if err = os.WriteFile(filepath.Join(project, name), []byte(data), 0644); err != nil {
					t.Fatal(err)
				}
			}
			git := func(dir string, args ...string) string {
				out, err := workspace.Git(ctx, dir, args...)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			git(project, "add", ".")
			git(project, "-c", "user.name=T", "-c", "user.email=t@localhost", "commit", "-m", "existing")
			receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST-1", Repo: project, Base: "main", Task: task, Profile: p})
			if err != nil {
				t.Fatal(err)
			}
			svc.Engine.Execute(ctx, receipt.RunID)
			r, err := db.Get(ctx, receipt.RunID)
			if err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(db.RunDir(r.ID), "work")
			if tc == "revert" {
				if git(work, "rev-list", "--count", r.BaseSHA+".."+r.CandidateSHA) != "2" || git(work, "diff", "--name-only", r.BaseSHA, r.CandidateSHA) != "" || r.Stop == nil || r.Stop.Category != "insufficient_evidence" {
					t.Fatalf("expected rejection of empty diff: %s %+v", r.Status, r.Stop)
				}
				return
			}
			if _, err = os.Stat(filepath.Join(work, "generated.go")); err != nil {
				t.Fatal(err)
			}
			artifacts, err := db.Artifacts(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range artifacts {
				if a.Kind == "check:build" {
					_, data, err := db.Artifact(ctx, a.ID)
					if err != nil || !strings.Contains(string(data), "undefined: generated") || r.Status != "attention_required" || r.Gates["checks"].SHA != "" {
						t.Fatalf("status=%s err=%v build=%s", r.Status, err, data)
					}
					return
				}
			}
			t.Fatal("missing build artifact", r.Stop)
		})
	}
}
