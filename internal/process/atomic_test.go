package process

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAtomicFailurePreservesOriginal(t *testing.T) {
	if os.Getenv("REVIEWLOOP_ATOMIC_FAILURE") == "1" {
		signal.Ignore(syscall.SIGXFSZ)
		var old syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
			t.Fatal(err)
		}
		defer syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 1024, Max: old.Max}); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(os.Getenv("REVIEWLOOP_ATOMIC_DIR"))
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := AtomicAt(root, "original", []byte(strings.Repeat("x", 4096)), 0644, false); err == nil {
			t.Fatal("expected file size failure")
		}
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "original")
	if err := os.WriteFile(path, []byte("retained"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAtomicFailurePreservesOriginal$")
	cmd.Env = append(os.Environ(), "REVIEWLOOP_ATOMIC_FAILURE=1", "REVIEWLOOP_ATOMIC_DIR="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("subprocess %v: %s", err, output)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "retained" {
		t.Fatalf("original lost %q: %v", data, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := AtomicAt(root, "original", []byte("collision"), 0644, true); !os.IsExist(err) {
		t.Fatalf("exclusive create %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary files leaked %v: %v", entries, err)
	}
}
