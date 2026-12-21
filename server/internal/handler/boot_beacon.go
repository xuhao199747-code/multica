package handler

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/multica-ai/multica/server/internal/logger"
)

// bootBeaconRequest is the unauthenticated startup diagnostic payload emitted
// by the web app (inline early script + boot instrumentation). It deliberately
// carries no credentials and is bounded in size; the endpoint only writes a
// structured log line so operators can see how far an embedded WebView got.
type bootBeaconRequest struct {
	Session  string          `json:"session"`
	Event    string          `json:"event"`
	Detail   json.RawMessage `json:"detail"`
	URL      string          `json:"url"`
	Version  string          `json:"version"`
	Embedded *bool           `json:"embedded"`
	TS       int64           `json:"ts"`
}

const bootBeaconMaxBodyBytes = 8 << 10

func truncateBeaconValue(value string, max int) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	if len(value) <= max {
		return value
	}
	return value[:max] + "…"
}

// ClientBootBeacon accepts browser startup diagnostic events and records them
// in the backend log. Public by necessity: boot events fire before login and
// even when authentication is what fails. No handler state is touched.
func (h *Handler) ClientBootBeacon(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, bootBeaconMaxBodyBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read boot beacon")
		return
	}
	if len(body) > bootBeaconMaxBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "boot beacon too large")
		return
	}
	var req bootBeaconRequest
	if err := json.Unmarshal(body, &req); err != nil || strings.TrimSpace(req.Event) == "" {
		writeError(w, http.StatusBadRequest, "invalid boot beacon")
		return
	}
	embedded := false
	if req.Embedded != nil {
		embedded = *req.Embedded
	}
	slog.Info("client boot beacon", append(logger.RequestAttrs(r),
		"session", truncateBeaconValue(req.Session, 64),
		"event", truncateBeaconValue(req.Event, 80),
		"detail", truncateBeaconValue(string(req.Detail), 1800),
		"url", truncateBeaconValue(req.URL, 500),
		"version", truncateBeaconValue(req.Version, 80),
		"embedded", embedded,
		"client_ts_ms", req.TS,
		"user_agent", truncateBeaconValue(r.UserAgent(), 300),
		"referer", truncateBeaconValue(r.Referer(), 300),
	)...)
	w.WriteHeader(http.StatusNoContent)
}
