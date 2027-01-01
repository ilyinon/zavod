package provider

import (
	"context"
	"errors"
	"testing"
	"time"

	"reviewloop/internal/contract"
)

func TestAuditSlot(t *testing.T) {
	c := New()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	release, err := c.acquire(ctx, "shared", 1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	for i := 0; i < 4; i++ {
		finish, err := c.acquire(ctx, "shared", 4)
		if err != nil {
			t.Fatalf("only %d slots available: %v", i, err)
		}
		defer finish()
	}
}

func TestCancelledWaiterRestoresSharedCap(t *testing.T) {
	c := New()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	release, err := c.acquire(ctx, "main", 2)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	wait, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := c.acquire(wait, "main", 1); done <- err }()
	for {
		c.mu.Lock()
		limit := c.slots["main"].limit
		c.mu.Unlock()
		if limit == 1 {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	second, err := c.acquire(ctx, "main", 2)
	if err != nil {
		t.Fatal(err)
	}
	second()
}

func TestProviderUsageFormats(t *testing.T) {
	var u contract.Usage
	for _, raw := range []string{
		`{"input_tokens":20,"output_tokens":2,"cached_input_tokens":10}`,
		`{"input_tokens":20,"output_tokens":2,"input_tokens_details":{"cached_tokens":10}}`,
		`{"prompt_tokens":20,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":10}}`,
		`null`, `{"input_tokens":1,"output_tokens":2,"cached_input_tokens":3}`,
	} {
		recordUsage(&u, []byte(raw))
	}
	if u.Input != 60 || u.Output != 6 || u.Cached != 30 || u.Turns != 3 || u.Missing != 2 {
		t.Fatal(u)
	}
}
