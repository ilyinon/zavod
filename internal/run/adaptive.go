package run

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/review"
	"reviewloop/internal/workspace"
)

func selectChecks(p contract.Profile, c review.Context, root string) ([]contract.Command, error) {
	flags := map[string]bool{"": true, "race": c.Signals.Concurrent, "fuzz": c.Signals.Fuzz}
	var files []string
	for _, imp := range c.Signals.Imports {
		switch imp {
		case "sync", "sync/atomic", "golang.org/x/sync/errgroup":
			flags["race"] = true
		case "go.temporal.io/sdk/workflow":
			flags["workflow"] = true
		}
	}
	for _, f := range c.Signals.Paths {
		name := path.Base(f)
		switch name {
		case "go.mod", "go.sum", "go.work", "go.work.sum":
			flags["dependencies"] = true
		}
		if strings.HasSuffix(f, ".go") {
			st, err := os.Lstat(filepath.Join(root, "head", f))
			if err == nil && st.Mode().IsRegular() {
				files = append(files, "./"+f)
			} else if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
		if strings.HasSuffix(f, ".proto") || strings.Contains(strings.ToLower(name), "openapi") {
			flags["api"] = true
		}
		if strings.HasSuffix(f, ".sql") || strings.Contains("/"+f, "/migrations/") {
			flags["migration"] = true
		}
	}
	for _, d := range c.Declarations {
		f, s, ok := strings.Cut(d, " ")
		if ok && !strings.Contains(f, "_test.go:") && len(s) > 0 && s[0] >= 'A' && s[0] <= 'Z' {
			flags["api"] = true
		}
	}
	flags["format"] = len(files) > 0
	for _, name := range []string{".golangci.yml", ".golangci.yaml", ".golangci.toml", ".golangci.json"} {
		if st, err := os.Lstat(filepath.Join(root, "head", name)); err == nil && st.Mode().IsRegular() {
			flags["lint"] = true
		}
	}
	var commands []contract.Command
	for _, cmd := range p.Checks.Required {
		if !flags[cmd.When] {
			continue
		}
		if cmd.When == "format" {
			cmd.Argv = append(slices.Clone(cmd.Argv), files...)
		}
		commands = append(commands, cmd)
	}
	return commands, nil
}

// Compare diagnostics for the same static check. Never treat a failing command
// as success or run profile setup/cleanup against the source checkout.
func (e *Engine) compareStatic(ctx context.Context, r contract.Run, cmd contract.Command, output string) string {
	if !r.Profile.Adaptive || r.Profile.Execution.Mode != "host" || (cmd.When != "lint" && !slices.Equal(cmd.Argv, []string{"go", "vet", "./..."})) {
		return ""
	}
	root, err := workspace.Snapshot(ctx, e.Store.RunDir(r.ID), r, "baseline-"+contract.ID())
	if err != nil {
		return ""
	}
	defer os.RemoveAll(root)
	env, secrets, err := workspace.Environment(r.Profile)
	if err != nil {
		return ""
	}
	result, err := process.Execute(ctx, filepath.Join(e.Store.RunDir(r.ID), "execution"), process.Request{ID: contract.ID(), Argv: cmd.Argv, Dir: filepath.Join(root, "base"), Env: env, Redactions: append(secrets, e.secrets(r)...), Timeout: time.Duration(r.Profile.Timeouts.Check) * time.Second})
	if result.Truncated || err != nil && result.Category != "exit_error" {
		return "baseline unavailable"
	}
	old := map[string]bool{}
	for line := range strings.SplitSeq(result.Output, "\n") {
		old[line] = true
	}
	var added []string
	for line := range strings.SplitSeq(process.Redact(output, e.secrets(r)), "\n") {
		if line != "" && !old[line] && len(added) < 12 {
			added = append(added, line[:min(len(line), 240)])
		}
	}
	return fmt.Sprintf("base SHA %s, new output lines (up to 12): %q", r.BaseSHA, added)
}
