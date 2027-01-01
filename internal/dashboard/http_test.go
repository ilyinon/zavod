package dashboard

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestSSEHeartbeatAfterIdleEvent(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r := contract.Run{ID: contract.ID(), Status: "queued", Phase: "prepare"}
	if _, err = db.Create(ctx, r, contract.ID(), "fixture", nil); err != nil {
		t.Fatal(err)
	}
	service := control.New(ctx, db)
	defer service.Shutdown()
	handler := &Server{Service: service, Token: "fixture"}
	server := httptest.NewServer(handler.Handler())
	handler.URL = server.URL
	defer server.Close()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/events?after=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("HTTP %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		if scanner.Text() == ": heartbeat" {
			return
		}
	}
	t.Fatalf("SSE closed before idle heartbeat: %v", scanner.Err())
}
