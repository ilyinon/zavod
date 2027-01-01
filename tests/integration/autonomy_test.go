package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func TestAcceptanceAndRoutes(t *testing.T) {
	for _, tc := range []struct {
		route string
		jobs  int
	}{{"fast", 3}, {"standard", 7}, {"deep", 10}} {
		t.Run(tc.route, func(t *testing.T) {
			ctx := context.Background()
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s := control.New(ctx, db)
			defer s.Shutdown()
			p := profile(t)
			p.Route = tc.route
			p.LowRisk = true
			p.Criteria = []contract.Criterion{{ID: "file", Source: "T-1", Expected: "written", Check: "file"}, {ID: "manual", Source: "T-1", Expected: "accepted", Manual: true}}
			res, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "T-1", Repo: repo(t), Base: "main", Task: "Write implemented.txt", Profile: p})
			if err != nil {
				t.Fatal(err)
			}
			s.Engine.Execute(ctx, res.RunID)
			r, err := db.Get(ctx, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if r.Stop == nil || r.Stop.Category != "manual_acceptance" || r.Gates["accept:file"].SHA != r.CandidateSHA {
				t.Fatalf("missing acceptance: %v %v %v", r.Stop, r.Gates, r.Status)
			}
			a := contract.Action{Action: "accept", ExpectedRevision: r.Revision, OperationID: contract.ID()}
			a.Params.Criterion = "manual"
			a.Params.Reason = "checked the file"
			a.Params.Candidate = "old"
			if _, err = s.Action(ctx, r.ID, a); err == nil {
				t.Fatal("accepted stale evidence")
			}
			a.Params.Candidate = r.CandidateSHA
			a.OperationID = contract.ID()
			if _, err = s.Action(ctx, r.ID, a); err != nil {
				t.Fatal(err)
			}
			s.Engine.Execute(ctx, r.ID)
			r, err = db.Get(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if r.Status != "verified_local" || r.Route != tc.route {
				t.Fatalf("route %q status %s stop %v", r.Route, r.Status, r.Stop)
			}
			jobs, err := db.Jobs(ctx, r.ID)
			if err != nil || len(jobs) != tc.jobs {
				t.Fatalf("jobs %d %v", len(jobs), err)
			}
			dirs, err := os.ReadDir(filepath.Join(db.RunDir(r.ID), "snapshots"))
			if err != nil || len(dirs) != 0 {
				t.Fatalf("snapshot leak %v %v", dirs, err)
			}
		})
	}
}

func TestNoOpNeedsCurrentEvidence(t *testing.T) {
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
			value = map[string]any{"commit": map[string]string{"id": sha}}
		case "/pipelines":
			value = []any{pipeline}
		case "/pipelines/25":
			value = pipeline
		case "/pipelines/25/jobs":
			value = []any{map[string]any{"id": 2, "name": "unit", "pipeline": pipeline, "status": "success"}}
		case "/pipelines/25/bridges":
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
	p.Criteria = []contract.Criterion{{ID: "T", Source: "TASK-1", Expected: "file exists", Check: "file"}}
	res, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TASK-1", Repo: project, Base: "main", Task: "fixture_noop check implemented.txt", Profile: p, Publish: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Engine.Execute(ctx, res.RunID)
	r, err := db.Get(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "already_fixed" || r.Gates["accept:T"].SHA != sha || r.Publication == nil || r.Publication.MRIID != 0 {
		t.Fatalf("status %s stop %+v", r.Status, r.Stop)
	}
}

func TestDockerCommandWorker(t *testing.T) {
	ctx := context.Background()
	bin := t.TempDir()
	docker := `#!/bin/sh
set -eu
test "$1" = run
test -z "${ZAVOD_GITLAB_TOKEN:-}"
case "$*" in
 *"--network=none"*"/work,readonly"*'--entrypoint go go@sha256:'*"test -json -count=1 ./..."*) ;;
 *) exit 50 ;;
esac
echo '{"Action":"start","Package":"pkg"}'
echo '{"Action":"run","Package":"pkg","Test":"TestOK"}'
echo '{"Action":"pass","Package":"pkg","Test":"TestOK"}'
echo '{"Action":"pass","Package":"pkg"}'
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("ZAVOD_GITLAB_TOKEN", "private-token")
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	p := profile(t)
	p.Execution.Mode = "docker"
	p.Execution.Image = "go@sha256:" + strings.Repeat("1", 64)
	p.GitLab = &contract.GitLab{BaseURL: "https://fixture.example.org", ProjectID: 42, TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}, AuthEnv: "ZAVOD_GITLAB_TOKEN"}
	p.Checks.Required = []contract.Command{{ID: "unit", Argv: []string{"go", "test", "./..."}, RequiredTests: []contract.TestName{{Package: "pkg", Test: "TestOK"}}}}
	res, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST-1", Repo: repo(t), Base: "main", Task: "Write implemented.txt", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	s.Engine.Execute(ctx, res.RunID)
	r, err := db.Get(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "verified_local" {
		t.Fatalf("%s %v %s", r.Status, r.Stop, r.CheckFailure)
	}
}
