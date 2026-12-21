package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func captureRouteResponse(t *testing.T, d *Daemon, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, int) {
	t.Helper()
	var frames [][]byte
	d.handleChatRoomRouteRequest(req, func(frame []byte) bool {
		frames = append(frames, append([]byte(nil), frame...))
		return true
	})
	if len(frames) != 1 {
		t.Fatalf("route response frames = %d, want 1", len(frames))
	}
	var msg protocol.Message
	if err := json.Unmarshal(frames[0], &msg); err != nil {
		t.Fatalf("decode route response frame: %v", err)
	}
	if msg.Type != protocol.EventDaemonChatRoomRouteResponse {
		t.Fatalf("route response type = %q, want %q", msg.Type, protocol.EventDaemonChatRoomRouteResponse)
	}
	var resp protocol.ChatRoomRouteResponsePayload
	if err := json.Unmarshal(msg.Payload, &resp); err != nil {
		t.Fatalf("decode route response payload: %v", err)
	}
	return resp, len(frames)
}

func TestHandleChatRoomRouteRequestReturnsStructuredOutput(t *testing.T) {
	d := &Daemon{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		chatRoomRouteFn: func(_ context.Context, req protocol.ChatRoomRouteRequestPayload) (string, error) {
			if req.RequestID != "req-1" || req.RuntimeID != "rt-1" {
				t.Fatalf("route request identity = %+v", req)
			}
			return `{"action":"reply","agents":["设计"]}`, nil
		},
	}
	resp, frames := captureRouteResponse(t, d, protocol.ChatRoomRouteRequestPayload{
		RequestID: "req-1", RuntimeID: "rt-1", Prompt: "route", TimeoutMs: 500,
	})
	if frames != 1 || resp.RequestID != "req-1" || resp.RuntimeID != "rt-1" || resp.Error != "" ||
		resp.Output != `{"action":"reply","agents":["设计"]}` {
		t.Fatalf("route response = %+v frames=%d", resp, frames)
	}
}

func TestHandleChatRoomRouteRequestReportsInlineErrors(t *testing.T) {
	d := &Daemon{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		chatRoomRouteFn: func(context.Context, protocol.ChatRoomRouteRequestPayload) (string, error) {
			return "", errors.New("model unavailable")
		},
	}
	resp, _ := captureRouteResponse(t, d, protocol.ChatRoomRouteRequestPayload{RequestID: "req-2", RuntimeID: "rt-2"})
	if resp.RequestID != "req-2" || resp.Error != "model unavailable" || resp.Output != "" {
		t.Fatalf("error route response = %+v", resp)
	}
}

func TestHandleChatRoomRouteRequestBoundsModelCallByTimeout(t *testing.T) {
	d := &Daemon{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		chatRoomRouteFn: func(ctx context.Context, _ protocol.ChatRoomRouteRequestPayload) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		},
	}
	start := time.Now()
	resp, _ := captureRouteResponse(t, d, protocol.ChatRoomRouteRequestPayload{
		RequestID: "req-timeout", RuntimeID: "rt-1", TimeoutMs: 30,
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("route request timeout took %s, want near 30ms", elapsed)
	}
	if resp.Error == "" || !strings.Contains(resp.Error, "deadline") {
		t.Fatalf("timeout route response error = %q, want deadline error", resp.Error)
	}
}

func TestHandleChatRoomRouteRequestDroppedWriterIsSafe(t *testing.T) {
	d := &Daemon{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		chatRoomRouteFn: func(context.Context, protocol.ChatRoomRouteRequestPayload) (string, error) {
			return `{"action":"leader"}`, nil
		},
	}
	d.handleChatRoomRouteRequest(protocol.ChatRoomRouteRequestPayload{RequestID: "req-drop", RuntimeID: "rt-1"}, func([]byte) bool {
		return false
	})
}

func TestChatRoomRouteDefaultExecutorFailsClosedWithoutTrackedRuntime(t *testing.T) {
	d := &Daemon{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := d.executeChatRoomRoute(context.Background(), protocol.ChatRoomRouteRequestPayload{
		RuntimeID: "missing-runtime", Prompt: "route",
	}); err == nil || !strings.Contains(err.Error(), "not tracked") {
		t.Fatalf("missing runtime error = %v, want not tracked", err)
	}
}

func TestChatRoomRouteDefaultExecutorRequiresPrompt(t *testing.T) {
	d := &Daemon{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := d.executeChatRoomRoute(context.Background(), protocol.ChatRoomRouteRequestPayload{RuntimeID: "rt-1"}); err == nil {
		t.Fatal("empty prompt must fail closed")
	}
}

func TestDaemonAdvertisesChatRoomRouteCapability(t *testing.T) {
	found := false
	for _, cap := range daemonCommonCapabilities() {
		if cap == protocol.DaemonCapabilityChatRoomRouteV1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("daemon capabilities missing %q", protocol.DaemonCapabilityChatRoomRouteV1)
	}
}

// TestRunChatRoomRouteModelUsesRuntimeProviderOneShot exercises the production
// one-shot path with a fake Claude CLI: no task rows, no env root, tools
// disabled, and the provider's final output returned directly.
func TestRunChatRoomRouteModelUsesRuntimeProviderOneShot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script agent fixture is POSIX-only")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	captureDir := t.TempDir()
	t.Setenv("ROOM_ROUTE_CAPTURE", captureDir)
	fake := filepath.Join(t.TempDir(), "claude-fixture")
	writeTestExecutable(t, fake, []byte(`#!/bin/sh
case "$*" in *--version*) echo '2.1.292'; exit 0;; esac
IFS= read -r input
case "$input" in
  *'"type":"control_request"'*)
    printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-supplement-initialize","response":{"commands":[]}}}'
    IFS= read -r input;;
esac
printf '%s\n' "$input" > "$ROOM_ROUTE_CAPTURE/input.json"
printf '%s\n' '{"type":"result","subtype":"success","session_id":"route-session","result":"{\"action\":\"leader\"}"}'
cat >/dev/null
`))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	d := &Daemon{
		client:       NewClient(srv.URL),
		logger:       logger,
		workspaces:   make(map[string]*workspaceState),
		runtimeIndex: map[string]Runtime{"test-rt": {ID: "test-rt", Provider: "claude"}},
		cfg: Config{
			WorkspacesRoot: t.TempDir(), AgentTimeout: 5 * time.Second, ServerBaseURL: srv.URL,
			Agents: map[string]AgentEntry{"claude": {Path: fake}},
		},
	}
	out, err := d.executeChatRoomRoute(t.Context(), protocol.ChatRoomRouteRequestPayload{
		RequestID: "route-1", RuntimeID: "test-rt", Prompt: "Return ONLY the strict JSON routing decision.",
		TimeoutMs: 4000,
	})
	if err != nil || strings.TrimSpace(out) != `{"action":"leader"}` {
		t.Fatalf("one-shot route output = %q err=%v", out, err)
	}
	wire, err := os.ReadFile(filepath.Join(captureDir, "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), "strict JSON routing decision") {
		t.Fatalf("one-shot route prompt missing from provider input: %s", wire)
	}
}
