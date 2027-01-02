package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
	"reviewloop/internal/process"
)

type Request struct {
	Usage        *contract.Usage
	Job          contract.Job
	Profile      contract.Profile
	Root         string
	ExecutionDir string
	Prompt       string
	OnStart      func() error
}
type Client struct {
	Fault fault.Hook
	HTTP  *http.Client
	mu    sync.Mutex
	slots map[string]*slot
}
type slot struct {
	active  int
	limit   int
	limits  map[int]int
	changed chan struct{}
}

func New() *Client {
	return &Client{HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, slots: map[string]*slot{}}
}
func ConnectionKey(c contract.Connection) string {
	if c.Provider == "codex" {
		return contract.Digest([]string{"codex", os.Getenv("CODEX_HOME")})
	}
	endpoint := strings.TrimRight(c.BaseURL, "/")
	if parsed, err := url.Parse(endpoint); err == nil {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		endpoint = parsed.String()
	}
	return contract.Digest([]string{c.Provider, endpoint, c.AuthEnv})
}
func (c *Client) Call(ctx context.Context, request Request) ([]byte, []byte, error) {
	m := request.Profile.Models[request.Job.Role]
	connection := request.Profile.Connections[m.Connection]
	// Aliases of one endpoint/auth scope share their smallest configured limit.
	key := ConnectionKey(connection)
	limit := connection.MaxConcurrency
	for _, other := range request.Profile.Connections {
		if ConnectionKey(other) == key {
			limit = min(limit, other.MaxConcurrency)
		}
	}
	release, err := c.acquire(ctx, key, limit)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if request.OnStart != nil {
		if err := request.OnStart(); err != nil {
			return nil, nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(request.Profile.Timeouts.Model)*time.Second)
	defer cancel()
	if connection.Provider == "codex" {
		var data, trace []byte
		err := c.Fault.Do("provider.codex", func() error {
			var err error
			data, trace, err = codex(ctx, request, connection, m)
			return err
		})
		return data, trace, err
	}
	return c.httpCall(ctx, request, connection, m)
}
func codex(ctx context.Context, r Request, c contract.Connection, model contract.Model) ([]byte, []byte, error) {
	binary := c.Binary
	if binary == "" {
		binary = "codex"
	}
	if c.ChatGPTOnly {
		if err := CheckChatGPT(ctx); err != nil {
			return nil, nil, err
		}
		binary = "codex"
	}
	schemaPath := filepath.Join(r.ExecutionDir, r.Job.AttemptID+".schema.json")
	data, _ := json.Marshal(Schema(r.Job.Role))
	if err := process.Atomic(schemaPath, data, 0600); err != nil {
		return nil, nil, err
	}
	finalPath := filepath.Join(r.ExecutionDir, r.Job.AttemptID+".final.json")
	sandbox := "read-only"
	if r.Job.Role == "author" {
		sandbox = "workspace-write"
	}
	args := []string{binary, "exec", "--ignore-user-config", "--ignore-rules", "--ephemeral", "--skip-git-repo-check", "--json", "--color", "never", "--sandbox", sandbox, "--cd", r.Root, "--output-schema", schemaPath, "--output-last-message", finalPath, "-c", "mcp_servers={}", "-c", "web_search=\"disabled\""}
	if !c.ChatGPTOnly || model.Model != "auto" {
		args = append(args, "--model", model.Model)
	}
	if model.ReasoningEffort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(model.ReasoningEffort))
	}
	args = append(args, "-")
	env := codexEnv()
	secrets := []string{}
	for _, connection := range r.Profile.Connections {
		if connection.AuthEnv != "" {
			secrets = append(secrets, os.Getenv(connection.AuthEnv))
		}
	}
	result, err := process.Execute(ctx, r.ExecutionDir, process.Request{ID: r.Job.AttemptID, Argv: args, Dir: r.Root, Env: env, Input: r.Prompt, Timeout: time.Duration(r.Profile.Timeouts.Model) * time.Second, Redactions: secrets})
	log := []byte(result.Output)
	if err != nil {
		return nil, log, err
	}
	completed := false
	scanner := bufio.NewScanner(strings.NewReader(result.Output))
	// A command output can occupy a single JSON event.
	scanner.Buffer(make([]byte, 4096), process.OutputLimit+1)
	for scanner.Scan() {
		var item struct {
			Type  string          `json:"type"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(scanner.Bytes(), &item) == nil {
			if item.Type == "turn.failed" || item.Type == "error" {
				return nil, log, fmt.Errorf("Codex terminal error: %s", scanner.Text())
			}
			if item.Type == "turn.completed" {
				completed = true
				recordUsage(r.Usage, item.Usage)
			}
		}
	}
	if err = scanner.Err(); err != nil {
		return nil, log, err
	}
	if !completed || result.Truncated {
		return nil, log, fmt.Errorf("invalid_output: отсутствует полный turn.completed")
	}
	final, err := os.ReadFile(finalPath)
	if err != nil {
		return nil, log, err
	}
	_, err = Validate(r.Job.Role, r.Job.Target, final)
	return final, log, err
}
func (c *Client) httpCall(ctx context.Context, r Request, connection contract.Connection, model contract.Model) ([]byte, []byte, error) {
	tools := NewTools(r)
	tools.fault = c.Fault
	prompt := r.Prompt
	// JSON mode enforces syntax only. Give the model the same role contract
	// that we validate after the final tool call.
	if connection.OutputFormat == "json_object" {
		schema, err := json.Marshal(Schema(r.Job.Role))
		if err != nil {
			return nil, nil, err
		}
		prompt += "\nFinal JSON response schema:\n" + string(schema)
	}
	items := []any{map[string]any{"role": "user", "content": prompt}}
	var transcript bytes.Buffer
	for turn := 0; turn < r.Profile.Limits.Turns; turn++ {
		format := map[string]any{"type": "json_schema", "name": "reviewloop_result", "schema": Schema(r.Job.Role), "strict": true}
		if connection.OutputFormat == "json_object" {
			format = map[string]any{"type": "json_object"}
		}
		body := map[string]any{"model": model.Model, "tools": tools.Definitions(connection.API)}
		endpoint := "/responses"
		if connection.API == "responses" {
			if model.ReasoningEffort != "" {
				body["reasoning"] = map[string]string{"effort": model.ReasoningEffort}
			}
			body["input"] = items
			body["store"] = false
			body["text"] = map[string]any{"format": format}
		} else {
			endpoint = "/chat/completions"
			if model.ReasoningEffort != "" {
				body["reasoning_effort"] = model.ReasoningEffort
			}
			body["messages"] = items
			if connection.OutputFormat == "json_object" {
				body["response_format"] = format
			} else {
				body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "reviewloop_result", "schema": Schema(r.Job.Role), "strict": true}}
			}
		}
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, transcript.Bytes(), err
		}
		if len(payload) > process.OutputLimit {
			return nil, transcript.Bytes(), fmt.Errorf("context_limit: диалог превышает 32 MiB")
		}
		req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(connection.BaseURL, "/")+endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, transcript.Bytes(), err
		}
		req.Header.Set("Content-Type", "application/json")
		if connection.AuthEnv != "" {
			secret := os.Getenv(connection.AuthEnv)
			if secret == "" {
				return nil, transcript.Bytes(), fmt.Errorf("auth: отсутствует %s", connection.AuthEnv)
			}
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		// Until decoded, this turn has unknown usage, including transport errors.
		if r.Usage != nil {
			r.Usage.Missing++
		}
		response, err := c.Fault.HTTP("provider.http", c.HTTP, req)
		if err != nil {
			return nil, transcript.Bytes(), fmt.Errorf("network: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, 8<<20+1))
		response.Body.Close()
		if err != nil {
			return nil, transcript.Bytes(), err
		}
		if len(data) > 8<<20 {
			return nil, transcript.Bytes(), fmt.Errorf("invalid_output: HTTP response превышает 8 MiB")
		}
		remaining := process.OutputLimit - transcript.Len()
		if remaining > 0 {
			transcript.Write(data[:min(len(data), remaining)])
			if transcript.Len() < process.OutputLimit {
				transcript.WriteByte('\n')
			}
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			category := "provider"
			switch response.StatusCode {
			case 401, 403:
				category = "auth"
			case 429:
				category = "rate_limit"
			case 404:
				category = "model_unavailable"
			}
			return nil, transcript.Bytes(), fmt.Errorf("%s: HTTP %d", category, response.StatusCode)
		}
		var reply map[string]json.RawMessage
		if err = json.Unmarshal(data, &reply); err != nil {
			return nil, transcript.Bytes(), err
		}
		if r.Usage != nil {
			r.Usage.Missing--
		}
		recordUsage(r.Usage, reply["usage"])
		var final string
		calls := 0
		if connection.API == "responses" {
			var status string
			_ = json.Unmarshal(reply["status"], &status)
			if status != "completed" {
				return nil, transcript.Bytes(), fmt.Errorf("invalid_output: response status %s", status)
			}
			var output []map[string]json.RawMessage
			if err = json.Unmarshal(reply["output"], &output); err != nil {
				return nil, transcript.Bytes(), err
			}
			for _, item := range output {
				items = append(items, item)
			}
			for _, item := range output {
				var kind string
				_ = json.Unmarshal(item["type"], &kind)
				if kind == "function_call" {
					var name, id, args string
					_ = json.Unmarshal(item["name"], &name)
					_ = json.Unmarshal(item["call_id"], &id)
					_ = json.Unmarshal(item["arguments"], &args)
					result, err := tools.Call(ctx, id, name, []byte(args))
					if err != nil {
						return nil, transcript.Bytes(), err
					}
					items = append(items, map[string]any{"type": "function_call_output", "call_id": id, "output": result})
					calls++
				}
				if kind == "message" {
					var content []struct {
						Type    string `json:"type"`
						Text    string `json:"text"`
						Refusal string `json:"refusal"`
					}
					_ = json.Unmarshal(item["content"], &content)
					for _, part := range content {
						if part.Type == "refusal" {
							return nil, transcript.Bytes(), fmt.Errorf("refusal: %s", part.Refusal)
						}
						if part.Type == "output_text" {
							final += part.Text
						}
					}
				}
			}
		} else {
			var choices []struct {
				Finish  string `json:"finish_reason"`
				Message struct {
					Role    string  `json:"role"`
					Content *string `json:"content"`
					Refusal *string `json:"refusal,omitempty"`
					Calls   []struct {
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls,omitempty"`
				} `json:"message"`
			}
			if err = json.Unmarshal(reply["choices"], &choices); err != nil || len(choices) != 1 {
				return nil, transcript.Bytes(), fmt.Errorf("invalid_output: ожидается один choices item")
			}
			choice := choices[0]
			if choice.Message.Refusal != nil {
				return nil, transcript.Bytes(), fmt.Errorf("refusal: %s", *choice.Message.Refusal)
			}
			if choice.Finish != "stop" && choice.Finish != "tool_calls" {
				return nil, transcript.Bytes(), fmt.Errorf("invalid_output: finish_reason=%s", choice.Finish)
			}
			items = append(items, choice.Message)
			for _, call := range choice.Message.Calls {
				result, err := tools.Call(ctx, call.ID, call.Function.Name, []byte(call.Function.Arguments))
				if err != nil {
					return nil, transcript.Bytes(), err
				}
				items = append(items, map[string]any{"role": "tool", "tool_call_id": call.ID, "content": result})
				calls++
			}
			if choice.Message.Content != nil {
				final = *choice.Message.Content
			}
		}
		if calls == 0 {
			_, err = Validate(r.Job.Role, r.Job.Target, []byte(final))
			return []byte(final), transcript.Bytes(), err
		}
	}
	return nil, transcript.Bytes(), fmt.Errorf("context_limit: api_turns_per_attempt исчерпан")
}
