package daemon

import (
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
)

// Exercises the full daemon claim-data -> environment -> prompt -> provider
// result path for a hidden internal chat room task using a fake provider CLI.
func TestRunTaskChatRoomInternalMaintenanceUsesRuntimeAndHidesRoomTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script agent fixture is POSIX-only")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	captureDir := t.TempDir()
	t.Setenv("ROOM_INTERNAL_CAPTURE", captureDir)
	fake := filepath.Join(t.TempDir(), "claude-fixture")
	writeTestExecutable(t, fake, []byte(`#!/bin/sh
case "$*" in *--version*) echo '2.1.292'; exit 0;; esac
IFS= read -r input
case "$input" in
  *'"type":"control_request"'*)
    printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-supplement-initialize","response":{"commands":[]}}}'
    IFS= read -r input;;
esac
printf '%s\n' "$input" > "$ROOM_INTERNAL_CAPTURE/input.json"
printf '%s\n' '{"type":"result","subtype":"success","session_id":"internal-session","result":"{\"add\":[{\"text\":\"大王偏好简洁\"}],\"update\":[],\"forget\":[]}"}'
cat >/dev/null
`))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	d := &Daemon{
		client: NewClient(srv.URL), logger: logger,
		workspaces: make(map[string]*workspaceState), activeEnvRoots: make(map[string]int),
		runtimeIndex: map[string]Runtime{"test-rt": {ID: "test-rt", Provider: "claude"}},
		cfg: Config{
			WorkspacesRoot: t.TempDir(), AgentTimeout: 5 * time.Second, ServerBaseURL: srv.URL,
			Agents: map[string]AgentEntry{"claude": {Path: fake}},
		},
	}
	task := Task{
		ID: "internal-room-task", WorkspaceID: "test-ws", RuntimeID: "test-rt",
		AgentID: "test-agent", AuthToken: "mat_test_room_internal",
		Agent: &AgentData{ID: "test-agent", Name: "Lead"},
		ChatRoom: &ChatRoomRunContextData{
			RoomID: "room-1", Title: "交付小队", Role: "leader", IsLeader: true,
			RoomTaskID: "rt-internal", RootTaskID: "rt-internal",
			TaskKind: "memory_review", InternalKind: "memory_review",
			Instruction:     "Return ONLY JSON with add/update/forget for the room memory review.",
			RoomLeadAgentID: "test-agent", MemoryLimit: 32,
			Members: []ChatRoomMemberData{}, Messages: []ChatRoomMessageData{}, Memories: []string{},
		},
	}
	result, err := d.runTask(t.Context(), task, "claude", 0, logger)
	if err != nil || result.Status != "completed" {
		t.Fatalf("internal room task run=%+v, err=%v", result, err)
	}
	wire, err := os.ReadFile(filepath.Join(captureDir, "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	captured := string(wire)
	for _, want := range []string{"hidden", "memory_review", "Return ONLY JSON", "Output contract"} {
		if !strings.Contains(captured, want) {
			t.Fatalf("daemon internal prompt missing %q:\n%s", want, captured)
		}
	}
	for _, forbidden := range []string{"multica room assign", "multica room result", "multica room reply"} {
		if strings.Contains(captured, forbidden) {
			t.Fatalf("daemon internal prompt leaked room command %q:\n%s", forbidden, captured)
		}
	}
}
