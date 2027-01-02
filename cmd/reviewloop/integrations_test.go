package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestIntegrationExamplesAndShutdown(t *testing.T) {
	root := t.TempDir()
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(path string, value []byte) string {
		path = filepath.Join(root, path)
		if err := os.WriteFile(path, value, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	docs := read("../../docs/integrations.md")
	examples := regexp.MustCompile("(?s)```json\\n(.*?)\\n```").FindAllSubmatch(docs, -1)
	if len(examples) != 4 {
		t.Fatal("expected four JSON fragments")
	}
	var p contract.Profile
	for _, b := range [][]byte{read("../../examples/profile.codex.json"), examples[0][1]} {
		if err := contract.Decode(b, &p); err != nil {
			t.Fatal(err)
		}
	}
	p.Sources.Writeback = true
	p.GitLab = &contract.GitLab{ReviewerIDs: []int{7}, BaseURL: "https://gitlab.example.org", ProjectID: 42, TargetBranch: "main", AuthEnv: "GL", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}}
	if err := contract.Decode(examples[1][1], p.GitLab); err != nil {
		t.Fatal(err)
	}
	var intake control.Intake
	if err := contract.Decode(examples[2][1], &intake); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	write("profile.json", b)
	intake.Projects[0].File = "profile.json"
	intake.Projects[0].Repo = root
	b, err = json.Marshal(intake)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := write("intake.json", b)
	writers := write("routes.json", examples[3][1])
	write("intake.pause", nil)
	db, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(context.Background(), db)
	if err = configureIntegrations(svc, scheduler, writers); err != nil {
		t.Fatal(err)
	}
	if !svc.Writers[0].Matches(contract.Run{Key: "DEPLOY-1", Documents: []contract.Document{{URL: "https://jira.example.org/browse/DEPLOY-1"}}, Profile: svc.Intake.Projects[0].Profile}) {
		t.Fatal("route mismatch")
	}
	done := make(chan struct{})
	go func() { defer close(done); svc.Loop() }()
	svc.Shutdown()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("background workers did not shut down")
	}
}

func TestWorkspaceCLIManifest(t *testing.T) {
	manifest, err := readWorkspace("../../examples/workspace.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Components) != 3 || manifest.Publish || !manifest.Checks.ReviewByModel {
		t.Fatal("unexpected defaults")
	}
	for _, m := range manifest.Components {
		if !filepath.IsAbs(m.Repo) || !filepath.IsAbs(m.Profile) {
			t.Fatal("unresolved path", m.Name)
		}
		p, err := readProfile(m.Profile)
		if err != nil || p.GitLab == nil {
			t.Fatal(m.Name, err)
		}
	}
	if _, err := readWorkspace("../../examples/profile.github.json"); err == nil {
		t.Fatal("accepted profile as a manifest")
	}
}
