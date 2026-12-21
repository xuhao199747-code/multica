package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientBootBeaconAcceptsValidPayload(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/client-boot-beacon", strings.NewReader(`{"session":"s1","event":"script_executed","detail":{"stage":"init"},"url":"https://example.test/login","version":"v-test","embedded":true,"ts":123}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "test-webview")
	rec := httptest.NewRecorder()

	h.ClientBootBeacon(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusNoContent, rec.Body.String())
	}
}

func TestClientBootBeaconRejectsInvalidPayload(t *testing.T) {
	h := &Handler{}
	for name, body := range map[string]string{
		"invalid json": `{`,
		"missing event": `{"session":"s1"}`,
		"too large": `{"event":"x","detail":"` + strings.Repeat("a", bootBeaconMaxBodyBytes+10) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/client-boot-beacon", strings.NewReader(body))
			rec := httptest.NewRecorder()
			h.ClientBootBeacon(rec, req)
			if rec.Code < 400 {
				t.Fatalf("status = %d, want error", rec.Code)
			}
		})
	}
}
