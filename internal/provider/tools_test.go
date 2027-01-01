package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func TestAtomicWriteFile(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "script")
	if err := os.WriteFile(original, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("script", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	tools := NewTools(Request{Root: root, Job: contract.Job{Role: "author"}})
	write := func(path, content, expected string, create bool) error {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"path": path, "content": content, "expected_hash": expected, "create": create})
		_, err := tools.execute(context.Background(), "write_file", data)
		return err
	}
	if err := write("link", "new", contract.Hash([]byte("old")), false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(original)
	if err != nil || string(data) != "new" {
		t.Fatalf("target content %q: %v", data, err)
	}
	info, err := os.Stat(original)
	if err != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("mode: %v %v", info, err)
	}
	if _, err := os.Readlink(filepath.Join(root, "link")); err != nil {
		t.Fatal("symlink replaced", err)
	}
	if err := write("script", "bad", "stale", false); err == nil {
		t.Fatal("stale hash accepted")
	}
	if err := write("script", "bad", "", true); err == nil {
		t.Fatal("create collision accepted")
	}
	if err := os.Symlink("missing", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := write("dangling", "bad", "", true); err == nil {
		t.Fatal("create accepted an existing dangling symlink")
	}
	if _, err := os.Lstat(filepath.Join(root, "missing")); !os.IsNotExist(err) {
		t.Fatalf("create changed dangling target: %v", err)
	}
	if err := write("sub/new", "created", "", true); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := write("escape/file", "bad", "", true); err == nil {
		t.Fatal("escaping symlink accepted")
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git/config"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git/config", filepath.Join(root, "git-alias")); err != nil {
		t.Fatal(err)
	}
	if err := write("git-alias", "bad", contract.Hash([]byte("private")), false); err == nil {
		t.Fatal(".git alias accepted")
	}
	data, _ = os.ReadFile(original)
	if strings.Contains(string(data), "bad") {
		t.Fatal("failed write changed original")
	}
}
