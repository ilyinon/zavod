package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestModelSettingsValidateBeforeActivation(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(t.Context(), db)
	defer svc.Shutdown()
	handler := (&Server{Service: svc, Token: "session", URL: "http://localhost"}).Handler()
	t.Setenv("ZAVOD_LOCAL_API_KEY", "secret-value")
	post := func(payload string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/settings/models", strings.NewReader(payload))
		req.Header.Set("Origin", "http://localhost")
		req.Header.Set("X-ReviewLoop-Token", "session")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want || strings.Contains(res.Body.String(), "secret-value") {
			t.Fatalf("unexpected response (%d) or leaked credentials", res.Code)
		}
	}
	post(`{"activate":{"kind":"local","model":"small","base_url":"http://localhost:8080/v1/","use_key":true}}`, 200)
	post(`{"activate":{"kind":"local","model":"other","base_url":"http://name:secret-value@localhost/v1"}}`, 400)
	post(`{"activate":{"kind":"local","model":"other","base_url":"http://localhost/v1?token=secret-value"}}`, 400)
	post(`{"activate":{"kind":"local","model":"other","base_url":"file:///tmp"}}`, 400)
	post(`{"activate":{"kind":"chatgpt","model":"auto","use_key":true}}`, 400)
	if entries, err := db.Models(t.Context()); err != nil || len(entries) != 1 || !entries[0].Active || entries[0].BaseURL != "http://localhost:8080/v1" {
		t.Fatal(entries, err)
	}
}
