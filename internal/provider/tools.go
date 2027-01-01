package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

type Tools struct {
	fault   fault.Hook
	request Request
	calls   int
}

func NewTools(r Request) *Tools { return &Tools{request: r} }
func (t *Tools) Definitions(api string) []any {
	stringType := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	specs := map[string]map[string]any{
		"list_files": {"path": stringType, "limit": integer, "cursor": integer},
		"read_file":  {"path": stringType, "start_line": integer, "line_count": integer},
		"search":     {"query": stringType, "path": stringType, "limit": integer},
	}
	if t.request.Job.Role == "author" {
		specs["write_file"] = map[string]any{"path": stringType, "expected_hash": stringType, "create": map[string]any{"type": "boolean"}, "content": stringType}
		specs["exec"] = map[string]any{"argv": array(stringType), "timeout_seconds": integer}
		specs["apply_patch"] = map[string]any{"patch": stringType}
	}
	result := []any{}
	names := make([]string, 0, len(specs))
	for name := range specs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		definition := map[string]any{"name": name, "description": name + " within the assigned workspace; paths are relative; .git is forbidden", "parameters": map[string]any{"type": "object", "properties": specs[name], "additionalProperties": false}, "strict": false}
		if api == "responses" {
			definition["type"] = "function"
			result = append(result, definition)
		} else {
			result = append(result, map[string]any{"type": "function", "function": definition})
		}
	}
	return result
}
func (t *Tools) Call(ctx context.Context, id, name string, args []byte) (string, error) {
	if id == "" {
		return "", fmt.Errorf("invalid_output: tool call без id")
	}
	path := filepath.Join(t.request.ExecutionDir, t.request.Job.AttemptID+".tools", contract.Hash([]byte(id))+".json")
	digest := contract.Digest([]string{name, string(args)})
	var saved struct {
		Digest string `json:"digest"`
		Result string `json:"result"`
		Done   bool   `json:"done"`
	}
	if data, err := os.ReadFile(path); err == nil {
		if err = json.Unmarshal(data, &saved); err != nil {
			return "", err
		}
		if saved.Digest != digest {
			return "", fmt.Errorf("tool call id повторён с другими аргументами")
		}
		if !saved.Done {
			return "", fmt.Errorf("outcome_unknown: %s", name)
		}
		return saved.Result, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	t.calls++
	if t.calls > t.request.Profile.Limits.Tools {
		return "", fmt.Errorf("tool_calls_per_attempt исчерпан")
	}
	saved.Digest = digest
	data, _ := json.Marshal(saved)
	if err := t.fault.Do("tool.intent", func() error { return process.Atomic(path, data, 0600) }); err != nil {
		return "", err
	}
	var result string
	var err error
	switch name {
	case "write_file", "exec", "apply_patch":
		// A lost reply leaves the intent incomplete. Replays must not run it twice.
		if interrupted := t.fault.Do("tool."+name, func() error {
			result, err = t.execute(ctx, name, args)
			return nil
		}); interrupted != nil {
			return "", interrupted
		}
	default:
		result, err = t.execute(ctx, name, args)
	}
	if err != nil {
		result = "ERROR: " + err.Error()
	}
	if len(result) > 64<<10 {
		result = result[:64<<10] + "\n[truncated]"
	}
	saved.Result = result
	saved.Done = true
	data, _ = json.Marshal(saved)
	if err := t.fault.Do("tool.result", func() error { return process.Atomic(path, data, 0600) }); err != nil {
		return "", err
	}
	return result, nil
}
func (t *Tools) execute(ctx context.Context, name string, args []byte) (string, error) {
	var input struct {
		Path     string   `json:"path"`
		Query    string   `json:"query"`
		Limit    int      `json:"limit"`
		Cursor   int      `json:"cursor"`
		Start    int      `json:"start_line"`
		Lines    int      `json:"line_count"`
		Expected string   `json:"expected_hash"`
		Create   bool     `json:"create"`
		Content  string   `json:"content"`
		Argv     []string `json:"argv"`
		Timeout  int      `json:"timeout_seconds"`
		Patch    string   `json:"patch"`
	}
	if err := contract.Decode(args, &input); err != nil {
		return "", err
	}
	if input.Limit < 0 || input.Cursor < 0 || input.Start < 0 || input.Lines < 0 || input.Timeout < 0 {
		return "", fmt.Errorf("отрицательный лимит или cursor")
	}
	for _, component := range strings.Split(filepath.ToSlash(input.Path), "/") {
		if component == ".git" {
			return "", fmt.Errorf(".git недоступен инструментам")
		}
	}
	if input.Path == "" {
		input.Path = "."
	}
	if filepath.IsAbs(input.Path) {
		return "", fmt.Errorf("ожидается относительный путь")
	}
	root, err := os.OpenRoot(t.request.Root)
	if err != nil {
		return "", err
	}
	defer root.Close()
	switch name {
	case "read_file":
		info, err := root.Stat(input.Path)
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("read_file требует обычный файл")
		}
		file, err := root.Open(input.Path)
		if err != nil {
			return "", err
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 4<<20+1))
		if err != nil {
			return "", err
		}
		if len(data) > 4<<20 {
			return "", fmt.Errorf("файл больше 4 MiB")
		}
		lines := strings.Split(string(data), "\n")
		start := min(max(0, input.Start-1), len(lines))
		count := input.Lines
		if count <= 0 {
			count = 200
		}
		end := min(len(lines), start+min(count, 1000))
		var result strings.Builder
		fmt.Fprintf(&result, "sha256=%s\n", contract.Hash(data))
		for i := start; i < end; i++ {
			fmt.Fprintf(&result, "%d %s\n", i+1, lines[i])
		}
		return result.String(), nil
	case "list_files", "search":
		limit := input.Limit
		if limit <= 0 {
			limit = 200
		}
		limit = min(limit, 200)
		var output strings.Builder
		count := 0
		visited := 0
		stop := fmt.Errorf("limit")
		err = filepath.WalkDir(t.request.Root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(t.request.Root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() && (entry.Name() == ".git" || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			if entry.IsDir() {
				return nil
			}
			if input.Path != "." && rel != input.Path && !strings.HasPrefix(rel, input.Path+string(filepath.Separator)) {
				return nil
			}
			visited++
			if visited <= input.Cursor {
				return nil
			}
			if name == "list_files" {
				fmt.Fprintln(&output, filepath.ToSlash(rel))
				count++
			} else {
				if input.Query == "" {
					return fmt.Errorf("query обязателен")
				}
				file, err := root.Open(rel)
				if err != nil {
					return nil
				}
				data, err := io.ReadAll(io.LimitReader(file, 1<<20))
				file.Close()
				if err != nil {
					return nil
				}
				for line, text := range strings.Split(string(data), "\n") {
					if strings.Contains(text, input.Query) {
						fmt.Fprintf(&output, "%s:%d:%s\n", rel, line+1, text)
						count++
						if count >= limit {
							return stop
						}
					}
				}
			}
			if count >= limit || output.Len() > 64<<10 {
				return stop
			}
			return ctx.Err()
		})
		if err == stop {
			fmt.Fprintf(&output, "[truncated; next_cursor=%d]\n", visited)
		} else if err != nil {
			return "", err
		}
		return output.String(), nil
	case "write_file":
		if t.request.Job.Role != "author" {
			return "", fmt.Errorf("permission_denied")
		}
		target, err := writeTarget(root, input.Path)
		if err != nil {
			return "", err
		}
		if input.Create {
			if _, err = root.Lstat(input.Path); !os.IsNotExist(err) {
				return "", fmt.Errorf("create требует отсутствующий файл")
			}
		} else {
			old, err := root.ReadFile(target)
			if err != nil || input.Expected == "" || contract.Hash(old) != input.Expected {
				return "", fmt.Errorf("expected_hash не совпадает")
			}
		}
		if err = root.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return "", err
		}

		mode := os.FileMode(0644)
		if !input.Create {
			info, err := root.Stat(target)
			if err != nil {
				return "", err
			}
			mode = info.Mode().Perm()
		}
		if err = process.AtomicAt(root, target, []byte(input.Content), mode, input.Create); err != nil {
			return "", err
		}

		return "sha256=" + contract.Hash([]byte(input.Content)), nil
	case "exec", "apply_patch":
		if t.request.Job.Role != "author" {
			return "", fmt.Errorf("permission_denied")
		}
		argv := input.Argv
		stdin := ""
		if name == "apply_patch" {
			argv = []string{"git", "-c", "core.hooksPath=/dev/null", "apply", "--index", "--whitespace=nowarn", "-"}
			stdin = input.Patch
		}
		if len(argv) == 0 {
			return "", fmt.Errorf("argv обязателен")
		}
		timeout := input.Timeout
		if timeout <= 0 {
			timeout = t.request.Profile.Timeouts.Tool
		}
		timeout = min(timeout, t.request.Profile.Timeouts.Tool)
		env, secrets, err := workspace.Environment(t.request.Profile)
		if err != nil {
			return "", err
		}
		result, err := process.Execute(ctx, t.request.ExecutionDir, process.Request{ID: contract.ID(), Argv: argv, Dir: t.request.Root, Env: env, Redactions: secrets, Input: stdin, Timeout: time.Duration(timeout) * time.Second, Limit: 64 << 10})
		if err != nil {
			return result.Output, fmt.Errorf("%w: %s", err, result.Output)
		}
		return result.Output, nil
	default:
		return "", fmt.Errorf("permission_denied: неизвестный tool %s", name)
	}
}

// Resolve symlinks using the confined root so replacement preserves link targets.
func writeTarget(root *os.Root, name string) (string, error) {
	pending := strings.Split(filepath.ToSlash(name), "/")
	resolved := []string{}
	links := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(resolved) == 0 {
				return "", fmt.Errorf("путь выходит за корень")
			}
			resolved = resolved[:len(resolved)-1]
			continue
		case ".git":
			return "", fmt.Errorf(".git недоступен инструментам")
		}
		path := filepath.Join(append(append([]string{}, resolved...), part)...)
		info, err := root.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 40 {
				return "", fmt.Errorf("слишком много symlink")
			}
			link, err := root.Readlink(path)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(link) {
				return "", fmt.Errorf("symlink выходит за корень")
			}
			pending = append(strings.Split(filepath.ToSlash(link), "/"), pending...)
			continue
		}
		resolved = append(resolved, part)
	}
	return filepath.Join(resolved...), nil
}
