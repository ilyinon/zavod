package process

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTimeoutAndOutputLimit(t *testing.T) {
	start := time.Now()
	result, _ := Run(context.Background(), Request{Argv: []string{"sh", "-c", "sleep 30 & wait"}, Env: Env(nil), Timeout: 100 * time.Millisecond})
	if result.Category != "timeout" || time.Since(start) > 7*time.Second {
		t.Fatalf("timeout failed: %+v", result)
	}
	result, err := Run(context.Background(), Request{Argv: []string{"sh", "-c", "printf 1234567890"}, Env: Env(nil), Timeout: time.Second, Limit: 4})
	if err != nil || !result.Truncated || result.Output != "1234" {
		t.Fatalf("bounded output: %+v %v", result, err)
	}
}

func TestStreamRedactionAcrossChunks(t *testing.T) {
	w := &limitedWriter{limit: 100, secrets: []string{"private-token"}, tail: len("private-token") - 1}
	for _, chunk := range []string{"hello pri", "vate-", "token world"} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.finish(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.b.String(), "private-token") || w.b.String() != "hello [REDACTED] world" {
		t.Fatalf("redaction leaked: %q", w.b.String())
	}
}
