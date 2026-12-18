package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/pkg/llm"
)

type roomLLMCall struct {
	System string
	User   string
}

// withRoomLLMCalls installs a scripted OpenAI-compatible stub for the generic
// assist LLM client and records each request. Group-chat routing/maintenance
// must never call it after stage B; tests use the call log to prove zero calls.
func withRoomLLMCalls(t *testing.T, fn func(index int, system, user string) (status int, content string)) *[]roomLLMCall {
	t.Helper()
	var mu sync.Mutex
	var calls []roomLLMCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		system, user := "", ""
		for _, m := range body.Messages {
			switch m.Role {
			case "system":
				system += m.Content
			case "user":
				user += m.Content
			}
		}
		mu.Lock()
		idx := len(calls)
		calls = append(calls, roomLLMCall{System: system, User: user})
		mu.Unlock()
		status, content := fn(idx, system, user)
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"stub failure"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		payload, _ := json.Marshal(map[string]any{
			"id":      "cmpl-room-stub",
			"object":  "chat.completion",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		})
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	prev := testHandler.LLM
	testHandler.LLM = llm.New(llm.Config{APIKey: "test-key", BaseURL: srv.URL})
	t.Cleanup(func() { testHandler.LLM = prev })
	return &calls
}

// Kept as a no-op for existing tests: legacy in-process maintenance state was
// removed with the server-side LLM maintenance path.
func resetChatRoomMaintenanceState(string) {}

func runRoomMaintenanceNow(t *testing.T, roomID string, now time.Time) bool {
	t.Helper()
	return testHandler.runChatRoomMaintenanceNow(context.Background(), parseUUID(roomID), now, ChatRoomInternalQuietPeriod)
}

func TestChatRoomMaintenance_NoDutyAgentSkipsWithoutServerLLM(t *testing.T) {
	requireDB(t)
	preserveWorkspaceSettingsForTest(t)
	ctx := context.Background()
	if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(ctx, parseUUID(testWorkspaceID), "", false); err != nil {
		t.Fatalf("clear duty agent: %v", err)
	}
	fx := newChatRoomTestFixture(t, "", 0)
	for i := 1; i <= 30; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("历史消息 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)
	calls := withRoomLLMCalls(t, func(_ int, _, _ string) (int, string) {
		t.Error("unexpected server-side LLM call for group chat maintenance")
		return http.StatusOK, "{}"
	})
	if n := testHandler.ScheduleChatRoomInternalMaintenance(ctx, time.Now(), ChatRoomInternalQuietPeriod, 100); n != 0 {
		t.Fatalf("unconfigured duty agent scheduled %d maintenance tasks, want 0", n)
	}
	if len(*calls) != 0 {
		t.Fatalf("unconfigured duty agent made %d server LLM calls, want 0", len(*calls))
	}
	if got := len(roomMessages(t, fx.RoomID)); got != 30 {
		t.Fatalf("unconfigured duty agent added room messages: got %d want 30", got)
	}
	if got := len(roomInternalTasks(t, fx.RoomID)); got != 0 {
		t.Fatalf("unconfigured duty agent created %d hidden tasks, want 0", got)
	}
}

func TestChatRoomMaintenance_DutyDisabledOrOfflineSkipsWithoutServerLLM(t *testing.T) {
	requireDB(t)
	ctx := context.Background()

	cases := []struct {
		name    string
		enabled bool
		offline bool
	}{
		{name: "disabled", enabled: false},
		{name: "offline", enabled: true, offline: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			preserveWorkspaceSettingsForTest(t)
			dutyAgentID, dutyRuntimeID := createDutyAgentTestFixture(t)
			if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(ctx, parseUUID(testWorkspaceID), dutyAgentID, tc.enabled); err != nil {
				t.Fatalf("configure duty agent: %v", err)
			}
			if tc.offline {
				if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, dutyRuntimeID); err != nil {
					t.Fatalf("offline runtime: %v", err)
				}
			}
			fx := newChatRoomTestFixture(t, "", 0)
			for i := 1; i <= 30; i++ {
				seedRoomMessage(t, fx.RoomID, fmt.Sprintf("历史消息 %d", i))
			}
			makeRoomQuiet(t, fx.RoomID)
			calls := withRoomLLMCalls(t, func(_ int, _, _ string) (int, string) {
				t.Error("unexpected server-side LLM call while duty agent unavailable")
				return http.StatusOK, "{}"
			})
			if n := testHandler.ScheduleChatRoomInternalMaintenance(ctx, time.Now(), ChatRoomInternalQuietPeriod, 100); n != 0 {
				t.Fatalf("unavailable duty agent scheduled %d maintenance tasks, want 0", n)
			}
			if len(*calls) != 0 {
				t.Fatalf("unavailable duty agent made %d server LLM calls, want 0", len(*calls))
			}
			if got := len(roomInternalTasks(t, fx.RoomID)); got != 0 {
				t.Fatalf("unavailable duty agent created %d hidden tasks, want 0", got)
			}
			if got := len(roomMessages(t, fx.RoomID)); got != 30 {
				t.Fatalf("unavailable duty agent added room messages: got %d want 30", got)
			}
		})
	}
}

func TestChatRoomBackendMaintenance_InChatRememberAndForgetWorkOnOldRuntime(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)

	// Human says "记住：..." in a legacy-runtime room: server persists a
	// protected manual memory immediately, no agent task is enqueued.
	_, tasks := sendRoomMessage(t, fx.RoomID, "记住：大王喜欢简洁回答")
	if len(tasks) != 0 {
		t.Fatalf("remember command created agent tasks: %+v", tasks)
	}
	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	if len(memories) != 1 || memories[0].Text != "大王喜欢简洁回答" || !memories[0].Protected || memories[0].Origin != "manual" {
		t.Fatalf("remember command memory = %+v", memories)
	}
	msgs := roomMessages(t, fx.RoomID)
	if len(msgs) != 2 || msgs[1].SenderType != "system" || !strings.Contains(msgs[1].Content, "已记住") {
		t.Fatalf("remember command messages = %+v", msgs)
	}
	var taskCount int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1`, roomUUID).Scan(&taskCount); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	if taskCount != 0 {
		t.Fatalf("remember command created %d chat_room_task rows", taskCount)
	}
	// Duplicate remember is handled without creating a duplicate memory.
	_, tasks = sendRoomMessage(t, fx.RoomID, "记住：大王喜欢简洁回答")
	if len(tasks) != 0 {
		t.Fatalf("duplicate remember created tasks: %+v", tasks)
	}
	memories, _ = testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if len(memories) != 1 {
		t.Fatalf("duplicate remember created duplicate memory: %+v", memories)
	}

	// Human says "忘掉：...": server deletes matching memory, still no agent task.
	_, tasks = sendRoomMessage(t, fx.RoomID, "忘掉：大王喜欢简洁回答")
	if len(tasks) != 0 {
		t.Fatalf("forget command created agent tasks: %+v", tasks)
	}
	memories, _ = testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	for _, m := range memories {
		if m.Text == "大王喜欢简洁回答" {
			t.Fatalf("forget command did not delete memory: %+v", memories)
		}
	}
	msgs = roomMessages(t, fx.RoomID)
	last := msgs[len(msgs)-1]
	if last.SenderType != "system" || !strings.Contains(last.Content, "已忘掉") {
		t.Fatalf("forget command did not post confirmation: %+v", last)
	}
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1`, roomUUID).Scan(&taskCount); err != nil {
		t.Fatalf("count tasks after forget: %v", err)
	}
	if taskCount != 0 {
		t.Fatalf("in-chat memory commands created %d agent tasks, want 0", taskCount)
	}
	_ = service.ChatRoomInternalKindMemoryReview
}
