package regression

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const source = `package sample
import "testing"
func TestReviewLoopRegression(t *testing.T){if Sum(1,2)!=3{t.Fatal("REVIEWLOOP_EXPECTED sum")}}`

func TestSandboxBoundaries(t *testing.T) {
	if err := Validate(source); err != nil {
		t.Fatal(err)
	}
	if Validate(strings.Replace(source, "t.Fatal", "t.Log", 1)) == nil {
		t.Fatal("log accepted as assertion")
	}
	if Validate(source+"\nfunc init(){}") == nil {
		t.Fatal("init accepted")
	}
	d := t.TempDir()
	for _, name := range []string{"fixture.go", "go.mod", ".env", "secret.key"} {
		if err := os.WriteFile(filepath.Join(d, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".env", filepath.Join(d, "escape.go")); err != nil {
		t.Fatal(err)
	}
	data, err := payload(d, ".", source)
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(strings.NewReader(data))
	n := 0
	for {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != "fixture.go" && h.Name != "go.mod" && h.Name != Filename {
			t.Fatal(h.Name)
		}
		n++
	}
	if n != 3 {
		t.Fatal(n)
	}
	args := strings.Join(command("image", ".", "id"), " ")
	for _, flag := range []string{"--pull=never", "--network=none", "--read-only", "--pids-limit", "--memory=", "--cap-drop=ALL", "--user=65534"} {
		if !strings.Contains(args, flag) {
			t.Fatal(flag)
		}
	}
	t.Setenv("PATH", d)
	if _, err = Execute(context.Background(), "golang@sha256:"+strings.Repeat("a", 64), d, ".", source); err == nil {
		t.Fatal("missing sandbox should fail closed")
	}
	if _, err = os.Stat(filepath.Join(d, Filename)); !os.IsNotExist(err) {
		t.Fatal("source installed in checkout")
	}
}

func TestProbeClassification(t *testing.T) {
	start := `{"Action":"run","Test":"TestReviewLoopRegression"}`
	fail := `{"Action":"fail","Test":"TestReviewLoopRegression"}`
	msg := `{"Action":"output","Test":"TestReviewLoopRegression","Output":"REVIEWLOOP_EXPECTED"}`
	pass := `{"Action":"pass","Test":"TestReviewLoopRegression"}`
	for _, tc := range []struct {
		data string
		exit int
		want string
	}{{start + fail, 1, "inconclusive"}, {"build failed", 1, "inconclusive"}, {start + pass, 0, "passed"}, {start + msg + fail, 1, "failed"}, {start + pass, 1, "inconclusive"}} {
		if got := classify(strings.NewReader(tc.data), tc.exit); got.State != tc.want {
			t.Fatalf("got %+v want %s", got, tc.want)
		}
	}
}

func TestDockerLive(t *testing.T) {
	image := os.Getenv("REVIEWLOOP_TEST_IMAGE")
	if image == "" {
		t.Skip("set REVIEWLOOP_TEST_IMAGE to a local image pinned by digest")
	}
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "go.mod"), []byte("module sample\n\ngo 1.23\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ body, want string }{{"a-b", "failed"}, {"a+b", "passed"}} {
		if err := os.WriteFile(filepath.Join(d, "sample.go"), []byte("package sample\nfunc Sum(a,b int)int{return "+tc.body+"}"), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := Execute(context.Background(), image, d, ".", source)
		if err != nil || got.State != tc.want {
			t.Fatalf("%+v %v", got, err)
		}
	}
}
