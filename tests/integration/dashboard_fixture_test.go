package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/dashboard"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func serveDashboardFixture() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dir, err := os.MkdirTemp("", "reviewloop-browser-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	repo := filepath.Join(dir, "repo")
	if err = os.Mkdir(repo, 0700); err != nil {
		return err
	}
	for _, args := range [][]string{{"init", "-b", "main"}} {
		if _, err = workspace.Git(ctx, repo, args...); err != nil {
			return err
		}
	}
	if err = os.WriteFile(filepath.Join(repo, "README.md"), []byte("fixture\n"), 0600); err != nil {
		return err
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "initial"}} {
		if _, err = workspace.Git(ctx, repo, args...); err != nil {
			return err
		}
	}
	data, err := os.ReadFile("../examples/profile.codex.json")
	if err != nil {
		return err
	}
	var profile contract.Profile
	if err = contract.Decode(data, &profile); err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	profile.Connections["codex-main"] = contract.Connection{Provider: "codex", Binary: binary, MaxConcurrency: 2}
	profile.Checks.Required = []contract.Command{{ID: "file", Argv: []string{"sh", "-c", "test -f implemented.txt"}}}
	profile.HumanValidatePlan = true
	profile.GitLab = &contract.GitLab{BaseURL: "https://fixture.example.org", ProjectID: 42, TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}, AuthEnv: "ZAVOD_GITLAB_TOKEN"}
	database, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		return err
	}
	defer database.Close()
	service := control.New(ctx, database)
	receipt, err := service.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "BROWSER-1", Repo: repo, Base: "main", Task: "Добавить implemented.txt", Profile: profile})
	if err != nil {
		return err
	}
	go service.Loop()
	listener, err := net.Listen("tcp", "127.0.0.1:8799")
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &dashboard.Server{Service: service, Token: "fixture-session", URL: "http://127.0.0.1:8799"}
	httpServer := &http.Server{Handler: server.Handler()}
	go func() { <-ctx.Done(); _ = httpServer.Close(); service.Shutdown() }()
	info, _ := json.Marshal(map[string]any{"run_id": receipt.RunID, "repo": repo, "profile": profile})
	fmt.Println(string(info))
	err = httpServer.Serve(listener)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
