package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestSavedLocalProvider(t *testing.T) {
	t.Setenv("ZAVOD_LOCAL_API_KEY", "local-secret")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-secret" {
			t.Error("missing key")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			fmt.Fprint(w, `{"data":[{"id":"z"},{"id":"qwen"},{"id":"z"}]}`)
		case "POST /v1/chat/completions":
			var body struct {
				Model    string
				Messages []struct{ Content string }
				Tools    []any
				Format   struct{ Type string } `json:"response_format"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "qwen" || len(body.Tools) == 0 || body.Format.Type != "json_object" || len(body.Messages) != 1 || !strings.Contains(body.Messages[0].Content, "plan_markdown") {
				t.Error("invalid JSON mode request", err)
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"plan_markdown\":\"ready\",\"blockers\":[]}"}}]}`)
		default:
			t.Error("unexpected request", r.URL.Path)
		}
	}))
	defer server.Close()
	m := contract.SavedModel{Kind: "local", BaseURL: server.URL + "/v1", Model: "qwen", UseKey: true}
	ids, err := LocalModels(t.Context(), m)
	if err != nil || !slices.Equal(ids, []string{"qwen", "z"}) {
		t.Fatal(ids, err)
	}
	var p contract.Profile
	if err = m.Bind(&p); err != nil {
		t.Fatal(err)
	}
	p.Timeouts.Model = 5
	p.Limits.Turns = 1
	data, _, err := New().Call(t.Context(), Request{Profile: p, Job: contract.Job{Role: "planner"}, Prompt: "make a plan"})
	if err != nil || !strings.Contains(string(data), "ready") {
		t.Fatal(string(data), err)
	}
}

func TestChatGPTRejectsAPIKey(t *testing.T) {
	path := t.TempDir()
	t.Setenv("PATH", path)
	if err := os.WriteFile(filepath.Join(path, "codex"), []byte("#!/bin/sh\necho 'Logged in using an API key sk-fixture' >&2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := CheckChatGPT(t.Context()); err == nil || strings.Contains(err.Error(), "sk-fixture") {
		t.Fatal(err)
	}
}
