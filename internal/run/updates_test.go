package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func TestTransactionalSync(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		ctx := context.Background()
		db, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		e := New(db)
		r := contract.Run{ID: contract.ID(), Branch: "feature", Status: "running", Phase: "publish", Key: "GO-1", Gates: map[string]contract.Gate{"code": {}}, InputVersion: "v1"}
		dir := filepath.Join(db.RunDir(r.ID), "work")
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		git := func(args ...string) string {
			v, err := workspace.Git(ctx, dir, args...)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		commit := func(name, data string) string {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			git("add", ".")
			git("-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "edit")
			return git("rev-parse", "HEAD")
		}
		git("init", "-b", "main")
		r.BaseSHA = commit("f", "initial")
		git("checkout", "-b", r.Branch)
		r.CandidateSHA = commit("f", "feature")
		git("checkout", "main")
		name := "another"
		if conflict {
			name = "f"
		}
		target := commit(name, "updated")
		git("checkout", r.Branch)
		if _, err = db.Create(ctx, r, contract.ID(), "test", nil); err != nil {
			t.Fatal(err)
		}
		err = e.stageSync(ctx, r, target)
		if conflict {
			if err == nil || git("rev-parse", "HEAD") != r.CandidateSHA || git("status", "--porcelain") != "" {
				t.Fatal("conflict touched work tree")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		cur, err := db.Get(ctx, r.ID)
		if err != nil || cur.Sync == nil {
			t.Fatal(err)
		}
		git("merge", "--ff-only", cur.Sync.Candidate)
		if err = New(db).finishSync(ctx, cur); err != nil {
			t.Fatal(err)
		}
		got, err := db.Get(ctx, r.ID)
		if err != nil || got.Sync != nil || got.Phase != "plan" || got.BaseSHA != target || len(got.Gates) != 0 || git("diff", "--name-only", target, got.CandidateSHA) != "f" {
			t.Fatal(got, err)
		}
	}
}
func TestRefreshRequirementPreservesClarification(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := contract.Document{ID: "42", URL: "https://jira.example/42", Updated: "1", Body: "old", Hash: contract.Hash([]byte("old"))}
	raw, _ := json.Marshal(old)
	r := contract.Run{ID: contract.ID(), Status: "running", Task: "old plus clarification", Phase: "publish", InputVersion: "v1", Documents: []contract.Document{old}, Gates: map[string]contract.Gate{"checks": {}}}
	a, err := db.File(r.ID, "", "task", []byte(r.Task), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.File(r.ID, "", "source:"+old.URL, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.InputArtifacts = []string{a.ID, b.ID}
	r.Documents[0].Body = ""
	if _, err = db.Create(ctx, r, contract.ID(), "test", []contract.Artifact{a, b}); err != nil {
		t.Fatal(err)
	}
	e := New(db)
	next := old
	next.Body = "new"
	next.Hash = contract.Hash([]byte(next.Body))
	next.Updated = "2"
	if ok, err := e.refreshDocuments(ctx, r, []contract.Document{next}); !ok || err != nil {
		t.Fatal(err)
	}
	after, err := db.Get(ctx, r.ID)
	if err != nil || after.Task != "new plus clarification" || after.Documents[0].Body != "" || after.Phase != "plan" || len(after.Gates) != 0 || after.InputVersion == r.InputVersion {
		t.Fatal(after, err)
	}
	if ok, err := e.refreshDocuments(ctx, after, []contract.Document{next}); ok || err != nil {
		t.Fatal(err)
	}
	after.Profile.Sources = &contract.Sources{Related: true}
	linked := contract.Document{Kind: "related", ID: "b", URL: "https://jira.example/b", Updated: "2", Body: "linked", Hash: contract.Hash([]byte("linked"))}
	if ok, err := e.refreshDocuments(ctx, after, []contract.Document{next, linked}); !ok || err != nil {
		t.Fatal(err)
	}
	after, err = db.Get(ctx, r.ID)
	if err != nil || len(after.InputArtifacts) != 3 {
		t.Fatal(after, err)
	}
	after.Profile.Sources = &contract.Sources{Related: true}
	if ok, err := e.refreshDocuments(ctx, after, []contract.Document{next}); !ok || err != nil {
		t.Fatal(err)
	}
	after, err = db.Get(ctx, r.ID)
	if err != nil || len(after.InputArtifacts) != 2 || after.Task != "new plus clarification" {
		t.Fatal(after, err)
	}
	next.ID = "other"
	if _, err := e.refreshDocuments(ctx, after, []contract.Document{next}); err == nil {
		t.Fatal("document identity changed")
	}
}
func TestCIProblem(t *testing.T) {
	if _, code := ciProblem(&contract.Publication{Status: "manual", Jobs: map[string]string{"build": "missing", "deploy": "manual"}}); code != "ci_manual_required" {
		t.Fatal(code)
	}
	if _, code := ciProblem(&contract.Publication{Status: "running", Jobs: map[string]string{"build": "missing"}}); code != "" {
		t.Fatal(code)
	}
	for state, want := range map[string]string{"running": "", "success": "", "manual": "ci_manual_required", "skipped": "ci_required_job_skipped", "missing": "ci_required_job_missing"} {
		_, got := ciProblem(&contract.Publication{Status: "success", PipelineID: 1, Jobs: map[string]string{"unit": state}})
		if got != want {
			t.Fatal(state, got)
		}
	}
}
