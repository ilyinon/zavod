package run

import (
	"os"
	"path/filepath"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
)

func TestProductionProfile(t *testing.T) {
	data, err := os.ReadFile("../../examples/profile.go-production.json")
	if err != nil {
		t.Fatal(err)
	}
	var p contract.Profile
	if err := contract.Decode(data, &p); err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(false); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.Mkdir(filepath.Join(root, "head"), 0700); err != nil {
		t.Fatal(err)
	}
	commands, err := selectChecks(p, review.Context{}, root)
	if err != nil || len(commands) != 2 {
		t.Fatal(commands, err)
	}
	for _, file := range []string{"main.go", ".golangci.yml"} {
		if err = os.WriteFile(filepath.Join(root, "head", file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := review.Context{Signals: review.Signals{Paths: []string{"main.go", "deleted.go", "go.mod", "openapi.yml", "sample.sql"}, Imports: []string{"go.temporal.io/sdk/workflow", "sync/atomic"}, Fuzz: true}}
	commands, err = selectChecks(p, c, root)
	if err != nil || len(commands) != 10 || commands[0].Argv[2] != "./main.go" || len(commands[0].Argv) != 3 {
		t.Fatal(commands, err)
	}
}
