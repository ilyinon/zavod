package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	if len(os.Args) == 3 && os.Args[1] == "__worker" {
		if err := process.Worker(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestToolWriteFaults(t *testing.T) {
	for _, point := range []string{"intent", "write_file", "apply_patch", "exec", "result"} {
		for _, edge := range []fault.Edge{fault.Before, fault.After} {
			t.Run(point+"/"+string(edge), func(t *testing.T) {
				ctx := context.Background()
				r := Request{Root: t.TempDir(), ExecutionDir: t.TempDir(), Job: contract.Job{Role: "author", AttemptID: contract.ID()}}
				r.Profile.Limits.Tools = 2
				r.Profile.Timeouts.Tool = 5
				name := "write_file"
				args := map[string]any{"path": "marker", "create": true, "content": "yes\n"}
				switch point {
				case "exec":
					name = point
					args = map[string]any{"argv": []string{"sh", "-c", "echo yes >> marker"}}
				case "apply_patch":
					if _, err := workspace.Git(ctx, r.Root, "init"); err != nil {
						t.Fatal(err)
					}
					name = point
					args = map[string]any{"patch": "diff --git a/marker b/marker\nnew file mode 100644\n--- /dev/null\n+++ b/marker\n@@ -0,0 +1 @@\n+yes\n"}
				}
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				tools := NewTools(r)
				lost := errors.New("lost write")
				tools.fault = func(p string, e fault.Edge) error {
					if p == "tool."+point && e == edge {
						return lost
					}
					return nil
				}
				if _, err = tools.Call(ctx, "same", name, raw); !errors.Is(err, lost) {
					t.Fatal(err)
				}
				check := func(exists bool) {
					t.Helper()
					data, err := os.ReadFile(filepath.Join(r.Root, "marker"))
					if exists && string(data) != "yes\n" || !exists && !os.IsNotExist(err) {
						t.Fatalf("marker=%q err=%v", data, err)
					}
				}
				applied := point == "result" || point != "intent" && edge == fault.After
				check(applied)
				result, err := NewTools(r).Call(ctx, "same", name, raw)
				retryable := point == "intent" && edge == fault.Before
				cached := point == "result" && edge == fault.After
				if retryable || cached {
					if err != nil || strings.HasPrefix(result, "ERROR") {
						t.Fatal(result, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "outcome_unknown") {
					t.Fatal("replayed ambiguous tool", result, err)
				}
				check(applied || retryable)
			})
		}
	}
}
