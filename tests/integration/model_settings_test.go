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

func TestSavedModelSnapshot(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	local := contract.SavedModel{Kind: "local", Model: "qwen", BaseURL: "http://127.0.0.1:8080/v1"}
	if err = db.ActivateModel(ctx, local); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	entries, err := db.Models(ctx)
	if err != nil || len(entries) != 1 || !entries[0].Active || entries[0].SavedModel != local {
		t.Fatal(entries, err)
	}
	in := contract.CreateRun{SavedModelID: entries[0].ID, OperationID: contract.ID(), Repo: repo(t), Base: "HEAD", Task: "change", Key: "MODEL-1"}
	first, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	next := contract.SavedModel{Kind: "chatgpt", Model: "auto"}
	if err = db.ActivateModel(ctx, next); err != nil {
		t.Fatal(err)
	}
	entries, err = db.Models(ctx)
	if err != nil || len(entries) != 2 || entries[0].Active || !entries[1].Active {
		t.Fatal(entries, err)
	}
	if err = db.RemoveModel(ctx, in.SavedModelID); err != nil {
		t.Fatal(err)
	}
	again, err := s.Create(ctx, in)
	if err != nil || again.RunID != first.RunID {
		t.Fatal(again, err)
	}
	run, err := db.Get(ctx, first.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Profile.Models["planner"].Model != "qwen" || run.Profile.Connections["selected"].BaseURL != local.BaseURL || !run.Profile.Checks.Required[0].GoTest() || run.Publish {
		t.Fatal(run.Profile)
	}
	in.OperationID = contract.ID()
	if _, err = s.Create(ctx, in); err == nil {
		t.Fatal("removed model silently substituted")
	}
}

func TestSavedModelWorkspace(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	in := newWorkspace(t)
	local := contract.SavedModel{Kind: "local", Model: "model", BaseURL: "http://localhost:8080/v1"}
	if err = db.ActivateModel(ctx, local); err != nil {
		t.Fatal(err)
	}
	in.SavedModelID = contract.Digest(local)
	rec, err := svc.CreateWorkspace(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	_, runs, err := db.Workspace(ctx, rec.BatchID)
	if err != nil || len(runs) != 2 {
		t.Fatal(len(runs), err)
	}
	for _, run := range runs {
		if run.Profile.Checks.Required[0].ID != "file" || len(run.Profile.Connections) != 1 {
			t.Fatal(run.Profile)
		}
		for _, role := range contract.Roles {
			if run.Profile.Models[role].Model != "model" {
				t.Fatal(role)
			}
		}
	}
}

func TestChatGPTDefaultRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(binary, filepath.Join(dir, "mock-codex")); err != nil {
		t.Fatal(err)
	}
	// Exercise the normal worker and Codex CLI path without using an account.
	script := `#!/bin/sh
if [ "$*" = "login status" ]; then echo "Logged in using ChatGPT" >&2; exit 0; fi
for arg in "$@"; do if [ "$arg" = "--model" ]; then exit 2; fi; done
exec mock-codex "$@"
`
	if err = os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	m := contract.SavedModel{Kind: "chatgpt", Model: "auto"}
	if err = db.ActivateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	p := profile(t)
	p.Fallbacks = map[string]contract.Model{"planner": p.Models["planner"]}
	in := contract.CreateRun{SavedModelID: contract.Digest(m), OperationID: contract.ID(), Repo: repo(t), Base: "HEAD", Task: "Добавить implemented.txt с текстом done.", Key: "MODEL-2", Profile: p}
	rec, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	s.Engine.Execute(ctx, rec.RunID)
	r, err := db.Get(ctx, rec.RunID)
	if err != nil || r.Status != "verified_local" || len(r.Profile.Fallbacks) != 0 || !r.Profile.Connections["selected"].ChatGPTOnly {
		t.Fatal(err, r.Status, r.Stop)
	}
}
