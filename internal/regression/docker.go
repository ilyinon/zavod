// Package regression runs optional Go probes. No generated source is ever
// placed in the author's checkout, passed to a shell, or compiled on the host.
package regression

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
)

const Name = "TestReviewLoopRegression"
const Filename = "reviewloop_generated_test.go"
const marker = "REVIEWLOOP_EXPECTED"

type Result struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
}

func Validate(source string) error {
	if len(source) > 16384 || !strings.Contains(source, marker) || strings.Contains(source, "//go:") || strings.Contains(source, "// +build") {
		return fmt.Errorf("invalid regression test size, marker or directive")
	}
	f, err := parser.ParseFile(token.NewFileSet(), Filename, source, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	tests := 0
	assertion := false
	for _, d := range f.Decls {
		if decl, ok := d.(*ast.GenDecl); ok && decl.Tok == token.IMPORT {
			continue
		}
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != Name || fn.Body == nil {
			return fmt.Errorf("only %s and imports are allowed", Name)
		}
		tests++
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "Fatal", "Fatalf", "Error", "Errorf":
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, marker) {
					assertion = true
				}
			}
			return true
		})
	}
	if !assertion {
		return fmt.Errorf("expected %s in a direct test assertion", marker)
	}
	if tests != 1 {
		return fmt.Errorf("expected one %s", Name)
	}
	return nil
}

// Stream an allowlist of regular build inputs over stdin. No mounts, local
// credentials, Git metadata, ignored files or symlinks enter the container.
func payload(root, dir, source string) (string, error) {
	if !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\n\r") {
		return "", fmt.Errorf("invalid package path")
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	filename := path.Join(dir, Filename)
	put := func(name string, data []byte) error {
		if buf.Len()+len(data) > 64<<20 {
			return fmt.Errorf("regression snapshot exceeds 64 MiB")
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0600}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer tree.Close()
	err = fs.WalkDir(tree.FS(), ".", func(file string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if file == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if file == filename {
			return fmt.Errorf("reserved test path already exists")
		}
		if !strings.HasSuffix(file, ".go") && d.Name() != "go.mod" && d.Name() != "go.sum" && file != "vendor/modules.txt" {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if info.Size() > 8<<20 {
			return fmt.Errorf("oversized Go input")
		}
		data, e := tree.ReadFile(file)
		if e != nil {
			return e
		}
		return put(file, data)
	})
	if err != nil {
		return "", err
	}
	if err = put(filename, []byte(source)); err != nil {
		return "", err
	}
	if err = tw.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func command(image, dir, id string) []string {
	// The package path is a positional argument. No input becomes shell text.
	return []string{"docker", "run", "--rm", "--pull=never", "-i", "--name", id, "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=65534:65534", "--cpus=1", "--memory=1g", "--memory-swap=1g", "--pids-limit=128", "--tmpfs=/tmp:rw,exec,nosuid,nodev,size=768m,mode=1777", "--env=HOME=/tmp", "--env=GOCACHE=/tmp/cache", "--env=GOPATH=/tmp/gopath", "--env=GOPROXY=off", "--env=GOSUMDB=off", "--env=GOTOOLCHAIN=local", "--env=CGO_ENABLED=0", "--env=GOMAXPROCS=2", "--entrypoint=/bin/sh", image, "-ec", `mkdir /tmp/src && cd /tmp/src && tar -xf - && cd "./$1" && exec timeout 90 go test -buildvcs=false -json -count=1 -timeout=15s -run '^TestReviewLoopRegression$' .`, "probe", dir}
}

func Execute(ctx context.Context, image, root, dir, source string) (Result, error) {
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$`).MatchString(image) {
		return Result{}, fmt.Errorf("pinned Docker image required")
	}
	if err := Validate(source); err != nil {
		return Result{}, err
	}
	input, err := payload(root, dir, source)
	if err != nil {
		return Result{}, err
	}
	id := "reviewloop-" + contract.ID()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	res, runErr := process.Run(ctx, process.Request{Argv: command(image, dir, id), Env: env, Input: input, Timeout: 100 * time.Second, Limit: 1 << 20})
	if res.Category == "timeout" || res.Category == "cancelled" {
		_, _ = process.Run(context.Background(), process.Request{Argv: []string{"docker", "rm", "-f", id}, Env: env, Timeout: 10 * time.Second})
		return Result{}, fmt.Errorf("regression container %s", res.Category)
	}
	if runErr != nil && (res.ExitCode != 1 || res.Category != "exit_error") {
		return Result{}, fmt.Errorf("изолированный запуск Docker недоступен (%s, exit %d): %w", res.Category, res.ExitCode, runErr)
	}
	if res.Truncated {
		return Result{State: "inconclusive", Detail: "truncated output"}, nil
	}
	return classify(strings.NewReader(res.Output), res.ExitCode), nil
}

func classify(r io.Reader, exit int) Result {
	dec := json.NewDecoder(r)
	started, passed, failed, expected := false, false, false, false
	var detail string
	for {
		var event struct{ Action, Test, Output string }
		err := dec.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			return Result{State: "inconclusive", Detail: "invalid test event stream"}
		}
		if event.Test != Name {
			continue
		}
		switch event.Action {
		case "run":
			started = true
		case "output":
			if strings.Contains(event.Output, marker) {
				expected = true
				detail = event.Output[:min(len(event.Output), 512)]
			}
		case "pass":
			passed = true
		case "fail":
			failed = true
		}
	}
	if started && failed && !passed && exit == 1 && expected {
		return Result{State: "failed", Detail: detail}
	}
	if started && passed && !failed && exit == 0 {
		return Result{State: "passed"}
	}
	return Result{State: "inconclusive", Detail: "no decisive assertion or build failed"}
}
