package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
	"testing"
)

func TestRejectUnixHostOnHTTP(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}} {
		if _, err := workspace.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "README.md"), []byte("audit"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Audit", "-c", "user.email=audit@example.org", "commit", "-m", "base"}} {
		if _, err := workspace.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile("../../examples/profile.codex.json")
	if err != nil {
		t.Fatal(err)
	}
	var profile contract.Profile
	if err = json.Unmarshal(data, &profile); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := control.New(ctx, db)
	defer service.Shutdown()
	server := &Server{Service: service, Token: "required-session-token", URL: "http://127.0.0.1:8787"}
	input := contract.CreateRun{OperationID: contract.ID(), Key: "UNAUTHORIZED", Repo: source, Base: "main", Task: "temporary audit task", Profile: profile}
	data, _ = json.Marshal(input)
	request := httptest.NewRequest(http.MethodPost, server.URL+"/api/v1/runs", bytes.NewReader(data))
	request.Host = "unix"
	request.Header.Set("Origin", "https://foreign.example")
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != 403 {
		t.Fatalf("repro unexpected status %d %s", recorder.Code, recorder.Body.String())
	}
	snapshot, err := db.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Runs) != 0 {
		t.Fatal("unauthorized request created a run")
	}
	request = httptest.NewRequest(http.MethodGet, "http://unix/api/v1/snapshot", nil)
	recorder = httptest.NewRecorder()
	server.RPCHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("RPC handler: %d %s", recorder.Code, recorder.Body.String())
	}
}
