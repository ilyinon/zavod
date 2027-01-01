package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

type reasoningTransport func(*http.Request) (*http.Response, error)

func (f reasoningTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPReasoningEffort(t *testing.T) {
	for _, api := range []string{"responses", "chat_completions"} {
		for _, effort := range []string{"", "high"} {
			t.Run(api+"/"+effort, func(t *testing.T) {
				client := New()
				client.HTTP.Transport = reasoningTransport(func(req *http.Request) (*http.Response, error) {
					var body map[string]any
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body["model"] != "gpt-6.2-sol" {
						t.Fatalf("model %v", body["model"])
					}
					actual := body["reasoning_effort"]
					if api == "responses" && body["reasoning"] != nil {
						actual = body["reasoning"].(map[string]any)["effort"]
					}
					if effort == "" && (body["reasoning"] != nil || body["reasoning_effort"] != nil) {
						t.Fatalf("unset effort sent: %v", body)
					}
					if effort != "" && actual != effort {
						t.Fatalf("effort %v, want %s", actual, effort)
					}
					result := `{"plan_markdown":"done","blockers":[]}`
					var reply any
					if api == "responses" {
						reply = map[string]any{"status": "completed", "output": []any{map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": result}}}}}
					} else {
						reply = map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": result}}}}
					}
					data, _ := json.Marshal(reply)
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data))), Header: make(http.Header)}, nil
				})
				var profile contract.Profile
				profile.Limits.Turns = 1
				_, _, err := client.httpCall(context.Background(), Request{Profile: profile, Job: contract.Job{Role: "planner"}}, contract.Connection{BaseURL: "https://fixture.invalid", API: api}, contract.Model{Model: "gpt-6.2-sol", ReasoningEffort: effort})
				if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
