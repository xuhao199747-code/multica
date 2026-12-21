package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func createDutyAgentTestFixture(t *testing.T) (agentID, runtimeID string) {
	t.Helper()
	runtimeID = dbfx.Runtime(t, uniqueRoomName("DutyRuntime"), testutil.Cols{
		"provider": "opencode",
		"metadata": testutil.Raw(`'{"cli_version":"0.16.0-phase1.79","capabilities":["chat-room-v1","chat-room-internal-v1","chat-room-duty-v1","chat-room-duty-isolated-v1","chat-room-route-v1","rpc-v1"]}'::jsonb`),
		"status":   "online",
	})
	agentID = dbfx.Agent(t, uniqueRoomName("DutyAgent"), runtimeID, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
		"instructions":    "",
		"custom_env":      testutil.Raw("'{}'::jsonb"),
		"custom_args":     testutil.Raw("'[]'::jsonb"),
		"mcp_config":      testutil.Raw("'[]'::jsonb"),
	})
	return agentID, runtimeID
}

type fakeChatRoomRouteCaller struct {
	mu      sync.Mutex
	calls   []protocol.ChatRoomRouteRequestPayload
	handler func(ctx context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error)
}

func (f *fakeChatRoomRouteCaller) CallChatRoomRoute(ctx context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	fn := f.handler
	f.mu.Unlock()
	var resp protocol.ChatRoomRouteResponsePayload
	var err error
	if fn != nil {
		resp, err = fn(ctx, runtimeID, req)
	} else {
		resp = protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID}
	}
	if resp.RequestID == "" {
		resp.RequestID = req.RequestID
	}
	if resp.RuntimeID == "" {
		resp.RuntimeID = runtimeID
	}
	return resp, err
}

func (f *fakeChatRoomRouteCaller) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeChatRoomRouteCaller) requestAt(i int) protocol.ChatRoomRouteRequestPayload {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.calls) {
		return protocol.ChatRoomRouteRequestPayload{}
	}
	return f.calls[i]
}

func withRoomRouteCaller(t *testing.T, fn func(ctx context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error)) *fakeChatRoomRouteCaller {
	t.Helper()
	fake := &fakeChatRoomRouteCaller{handler: fn}
	prev := testHandler.ChatRoomRouteCaller
	testHandler.ChatRoomRouteCaller = fake
	t.Cleanup(func() { testHandler.ChatRoomRouteCaller = prev })
	return fake
}

func withRoomRouteOutput(t *testing.T, output string) *fakeChatRoomRouteCaller {
	t.Helper()
	return withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: output}, nil
	})
}

func withRoomRouteOutputs(t *testing.T, outputs ...string) *fakeChatRoomRouteCaller {
	t.Helper()
	var mu sync.Mutex
	next := 0
	return withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		mu.Lock()
		defer mu.Unlock()
		out := ""
		if next < len(outputs) {
			out = outputs[next]
			next++
		}
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: out}, nil
	})
}

func preserveWorkspaceSettingsForTest(t *testing.T) {
	t.Helper()
	var prev string
	if err := testPool.QueryRow(context.Background(),
		`SELECT COALESCE(settings, '{}'::jsonb)::text FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&prev); err != nil {
		t.Fatalf("read workspace settings: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE workspace SET settings = $2::jsonb WHERE id = $1`, testWorkspaceID, prev)
	})
}

func configureDutyAgentForTest(t *testing.T, agentID string, enabled bool) {
	t.Helper()
	preserveWorkspaceSettingsForTest(t)
	if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(context.Background(), parseUUID(testWorkspaceID), agentID, enabled); err != nil {
		t.Fatalf("configure duty agent: %v", err)
	}
}

func setupDutyRouteRoom(t *testing.T) (chatRoomTestFixture, string, string) {
	t.Helper()
	requireDB(t)
	dutyAgentID, dutyRuntimeID := createDutyAgentTestFixture(t)
	configureDutyAgentForTest(t, dutyAgentID, true)
	fx := newChatRoomTestFixture(t, "", 2)
	setRoomAgentProfile(t, fx.Members[1], "负责视觉设计、海报和界面配色", "")
	setRoomAgentProfile(t, fx.Members[2], "负责运营推广、市场活动和内容策划", "")
	return fx, dutyAgentID, dutyRuntimeID
}

func TestChatRoomDuty_LightweightRouteDispatchesMemberWithoutHiddenTask(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, dutyAgentID, dutyRuntimeID := setupDutyRouteRoom(t)
	memberID := fx.Members[1]
	memberName := fx.Names[memberID]

	fake := withRoomRouteOutput(t, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, memberName))
	msg, tasks := sendRoomMessage(t, fx.RoomID, "这个合作方案想请两位都出出主意")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("lightweight route tasks = %+v, want only %s", tasks, memberID)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("lightweight route created %d hidden route tasks, want 0", got)
	}
	if got := roomTaskCountByRow(t, `SELECT count(*) FROM agent_task_queue WHERE context->>'chat_room_id' = $1 AND agent_id = $2`, fx.RoomID, dutyAgentID); got != 0 {
		t.Fatalf("lightweight route queued %d duty agent tasks, want 0", got)
	}
	if fake.callCount() != 1 {
		t.Fatalf("route RPC calls = %d, want 1", fake.callCount())
	}
	req := fake.requestAt(0)
	if req.RuntimeID != dutyRuntimeID || req.RoomID != fx.RoomID || req.TriggerContent == "" || len(req.Members) < 2 {
		t.Fatalf("route request missing shared context: %+v", req)
	}
	if !strings.Contains(req.Prompt, "按职责匹配而不是按字面关键词") || len(req.RecentMessages) == 0 {
		t.Fatalf("route request missing strict prompt or recent messages")
	}
	// The persisted message still exists and the visible task points to it.
	if msg.ID == "" {
		t.Fatal("route send did not persist message")
	}
	var dutyMessages int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_message WHERE room_id = $1 AND sender_type = 'agent' AND sender_id = $2`, fx.RoomID, dutyAgentID).Scan(&dutyMessages); err != nil {
		t.Fatalf("count duty messages: %v", err)
	}
	if dutyMessages != 0 {
		t.Fatalf("duty agent wrote %d visible messages, want 0", dutyMessages)
	}
}
func TestChatRoomDuty_OfflineAndTimeoutFallbackWithoutHiddenTask(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)

	// Offline runtime: no RPC attempt, immediate leader fallback.
	fake := withRoomRouteOutput(t, `{"action":"leader"}`)
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, dutyRuntimeID); err != nil {
		t.Fatalf("offline duty runtime: %v", err)
	}
	_, offlineTasks := sendRoomMessage(t, fx.RoomID, "这个合作方案想请两位都出出主意")
	if len(offlineTasks) != 1 || offlineTasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("offline fallback tasks = %+v, want leader %s", offlineTasks, fx.LeadID)
	}
	if fake.callCount() != 0 {
		t.Fatalf("offline duty runtime received %d route RPC calls, want 0", fake.callCount())
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("offline send created %d hidden route tasks, want 0", got)
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'online' WHERE id = $1`, dutyRuntimeID); err != nil {
		t.Fatalf("online duty runtime: %v", err)
	}

	// Online runtime that times out: bounded lightweight wait, then leader fallback.
	t.Setenv(chatRoomRouteBudgetEnv, "120")
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	blocking := withRoomRouteCaller(t, func(callCtx context.Context, _ string, _ protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		<-callCtx.Done()
		return protocol.ChatRoomRouteResponsePayload{}, callCtx.Err()
	})
	fx2 := newChatRoomTestFixture(t, "", 2)
	setRoomAgentProfile(t, fx2.Members[1], "负责视觉设计、海报和界面配色", "")
	setRoomAgentProfile(t, fx2.Members[2], "负责运营推广、市场活动和内容策划", "")
	start := time.Now()
	_, routedTasks := sendRoomMessage(t, fx2.RoomID, "这个合作方案想请两位都出出主意")
	elapsed := time.Since(start)
	if len(routedTasks) != 1 || routedTasks[0].OwnerAgentID != fx2.LeadID {
		t.Fatalf("timeout fallback tasks = %+v, want only leader %s", routedTasks, fx2.LeadID)
	}
	if blocking.callCount() != 1 {
		t.Fatalf("timeout route RPC calls = %d, want 1", blocking.callCount())
	}
	t.Logf("offline fallback: 0 route calls; timeout fallback elapsed=%s with test budget 120ms", elapsed)
	if elapsed > 2*time.Second {
		t.Fatalf("timeout fallback took %s, want bounded near the 120ms test budget", elapsed)
	}
	if got := roomTaskCountByKind(t, fx2.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("timeout send created %d hidden route tasks, want 0", got)
	}
	if detail := getChatRoomDetail(t, fx2.RoomID); detail.Routing || detail.ActiveTasks != 1 {
		t.Fatalf("detail after timeout fallback = routing:%v active_tasks:%d, want routing:false active_tasks:1", detail.Routing, detail.ActiveTasks)
	}
	if listed := findListedRoom(t, listChatRoomsViaHandler(t), fx2.RoomID); listed.Routing || listed.ActiveTasks != 1 {
		t.Fatalf("list after timeout fallback = routing:%v active_tasks:%d, want routing:false active_tasks:1", listed.Routing, listed.ActiveTasks)
	}
}
func TestChatRoomDuty_RoutingStateSignalThroughSendAndCompletion(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	memberID := fx.Members[1]
	memberName := fx.Names[memberID]
	t.Setenv(chatRoomRouteBudgetEnv, "3000")
	t.Setenv(chatRoomRouteCoalesceEnv, "0")

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		once.Do(func() { close(started) })
		<-release
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: fmt.Sprintf(`{"action":"reply","agents":[%q]}`, memberName)}, nil
	})

	start := time.Now()
	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "这个合作方案想请两位都出出主意"}, map[string]string{"roomId": fx.RoomID})
	sendElapsed := time.Since(start)
	if w.Code != http.StatusCreated {
		t.Fatalf("SendChatRoomMessage: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Routing bool                   `json:"routing"`
		Tasks   []ChatRoomTaskResponse `json:"tasks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode send response: %v", err)
	}
	if resp.Routing || len(resp.Tasks) != 0 {
		t.Fatalf("send response = routing:%v tasks:%+v, want immediate empty accepted response", resp.Routing, resp.Tasks)
	}
	if sendElapsed > 500*time.Millisecond {
		t.Fatalf("SendChatRoomMessage blocked on background routing for %s", sendElapsed)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("background route RPC did not start")
	}
	// While the lightweight request is in flight the assigning state is visible
	// and no hidden route task exists.
	if detail := getChatRoomDetail(t, fx.RoomID); !detail.Routing || detail.ActiveTasks != 0 {
		t.Fatalf("detail while routing = routing:%v active_tasks:%d, want routing:true active_tasks:0", detail.Routing, detail.ActiveTasks)
	}
	if listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID); !listed.Routing || listed.ActiveTasks != 0 {
		t.Fatalf("list while routing = routing:%v active_tasks:%d, want routing:true active_tasks:0", listed.Routing, listed.ActiveTasks)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("pending routing wrote %d hidden route tasks, want 0", got)
	}
	close(release)
	waitRoomRoutingForTest(t, fx.RoomID)
	if detail := getChatRoomDetail(t, fx.RoomID); detail.Routing || detail.ActiveTasks != 1 {
		t.Fatalf("detail after dispatch = routing:%v active_tasks:%d, want routing:false active_tasks:1", detail.Routing, detail.ActiveTasks)
	}
	if listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID); listed.Routing || listed.ActiveTasks != 1 {
		t.Fatalf("list after dispatch = routing:%v active_tasks:%d, want routing:false active_tasks:1", listed.Routing, listed.ActiveTasks)
	}
	tasks := routedRootTasksForTrigger(t, fx.RoomID, roomMessagesLastMemberMessageID(t, fx.RoomID))
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("dispatched tasks = %+v, want only %s", tasks, memberID)
	}
}

func TestChatRoomDuty_BusyRuntimeDoesNotQueueOrBlockRouteRPC(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, dutyAgentID, dutyRuntimeID := setupDutyRouteRoom(t)
	memberID := fx.Members[1]
	withRoomRouteOutput(t, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[memberID]))

	busyTaskID := dbfx.Task(t, dutyAgentID, testutil.Cols{
		"runtime_id": dutyRuntimeID,
		"status":     "running",
		"priority":   2,
		"started_at": testutil.Raw("now()"),
		"context":    testutil.Raw(`'{"note":"long-running"}'::jsonb`),
	})
	_, tasks := sendRoomMessage(t, fx.RoomID, "这个合作方案想请两位都出出主意")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("busy runtime route tasks = %+v, want dispatched %s without queueing", tasks, memberID)
	}
	var state string
	if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, busyTaskID).Scan(&state); err != nil {
		t.Fatalf("read busy task: %v", err)
	}
	if state != "running" {
		t.Fatalf("busy duty task state = %q, want running (must not be preempted)", state)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("busy runtime route created %d hidden route tasks, want 0", got)
	}
}
func TestChatRoomDuty_ConcurrentSendsCoalesceIntoOneRouteRequest(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	t.Setenv(chatRoomRouteCoalesceEnv, "120")
	t.Setenv(chatRoomRouteBudgetEnv, "3000")
	memberID := fx.Members[1]
	memberName := fx.Names[memberID]
	fake := withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		time.Sleep(80 * time.Millisecond)
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: fmt.Sprintf(`{"action":"reply","agents":[%q]}`, memberName)}, nil
	})
	const n = 5
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/messages",
				map[string]any{"content": fmt.Sprintf("这个合作方案想请大家出出主意 %d", i)}, map[string]string{"roomId": fx.RoomID})
			if w.Code != http.StatusCreated {
				errs <- fmt.Sprintf("send %d: %d %s", i, w.Code, w.Body.String())
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	waitRoomRoutingForTest(t, fx.RoomID)
	if fake.callCount() != 1 {
		t.Fatalf("coalesced route RPC calls = %d, want 1 for %d rapid messages", fake.callCount(), n)
	}
	if got := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'root'`, fx.RoomID); got != 1 {
		t.Fatalf("coalesced dispatch root tasks = %d, want 1", got)
	}
	if got := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_message WHERE room_id = $1 AND sender_type = 'member'`, fx.RoomID); got != n {
		t.Fatalf("persisted member messages = %d, want %d (display order untouched)", got, n)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("coalesced route wrote %d hidden route tasks, want 0", got)
	}
}
func TestChatRoomDuty_MaintenanceTasksWriteBackOnOldRuntimeRoom(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	// Old room members must never receive duty tasks; duty agent is on its own new runtime.
	fx := newChatRoomTestFixture(t, "", 1)
	dutyAgentID, dutyRuntimeID := createDutyAgentTestFixture(t)
	configureDutyAgentForTest(t, dutyAgentID, true)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	for i := 1; i <= 30; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("历史消息 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)

	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("duty maintenance scheduler did not create tasks")
	}
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 2 {
		t.Fatalf("hidden maintenance tasks = %d, want memory_review + room_summary: %+v", len(internal), internal)
	}
	for _, task := range internal {
		if uuidToString(task.OwnerAgentID) != dutyAgentID {
			t.Fatalf("maintenance task kind %s owner = %s, want duty %s", task.Kind, uuidToString(task.OwnerAgentID), dutyAgentID)
		}
	}
	var oldRuntimeRows int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM agent_task_queue WHERE runtime_id = $1 AND context->>'chat_room_id' = $2`, runtimeID, fx.RoomID).Scan(&oldRuntimeRows); err != nil {
		t.Fatalf("count old runtime rows: %v", err)
	}
	if oldRuntimeRows != 0 {
		t.Fatalf("old 0.13.0 runtime received %d duty tasks, want 0", oldRuntimeRows)
	}

	// Claim + complete memory review as the duty agent.
	first := claimNextRoomTask(t, dutyRuntimeID)
	if first.ChatRoom == nil || first.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("first duty claim = %+v, want memory_review", first)
	}
	startRoomAgentTask(t, first.ID)
	ops := `{"add":[{"text":"群事实：发布前必须先做冒烟验证"}]}`
	completeRoomAgentTask(t, first.ID, ops, "")
	roomAfter, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room: %v", err)
	}
	if roomAfter.MemoryReviewedThrough <= 0 {
		t.Fatalf("memory cursor did not advance: %+v", roomAfter)
	}
	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	found := false
	for _, m := range memories {
		if m.Text == "群事实：发布前必须先做冒烟验证" {
			found = true
		}
	}
	if !found {
		t.Fatalf("memory review output was not applied: %+v", memories)
	}

	// Next duty claim is the rolling summary.
	second := claimNextRoomTask(t, dutyRuntimeID)
	if second.ChatRoom == nil || second.ChatRoom.InternalKind != service.ChatRoomInternalKindRoomSummary {
		t.Fatalf("second duty claim = %+v, want room_summary", second)
	}
	startRoomAgentTask(t, second.ID)
	completeRoomAgentTask(t, second.ID, "较早群聊的滚动摘要：团队讨论了发布前验证流程。", "")
	summary, err := testHandler.Queries.GetChatRoomSummary(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.ThroughSequence <= 0 || !strings.Contains(summary.Content, "滚动摘要") {
		t.Fatalf("summary not written back: %+v", summary)
	}
	if got := len(roomMessages(t, fx.RoomID)); got != 30 {
		t.Fatalf("duty maintenance added visible messages: got %d want 30", got)
	}
	// No visible room task was created.
	if got := roomTaskCountByKind(t, fx.RoomID, "root"); got != 0 {
		t.Fatalf("duty maintenance created %d visible root tasks, want 0", got)
	}
	// Old runtime queue stays empty.
	var oldRuntimeRowsAfter int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM agent_task_queue WHERE runtime_id = $1 AND context->>'chat_room_id' = $2`, runtimeID, fx.RoomID).Scan(&oldRuntimeRowsAfter); err != nil {
		t.Fatalf("count old runtime rows after: %v", err)
	}
	if oldRuntimeRowsAfter != 0 {
		t.Fatalf("old runtime received maintenance work after completion: %d", oldRuntimeRowsAfter)
	}
}

func TestChatRoomDuty_MaintenanceFailureBacksOff(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, dutyAgentID, _ := setupDutyRouteRoom(t)
	resetChatRoomMaintenanceState(fx.RoomID)
	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("测试退避的消息 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)
	roomUUID := parseUUID(fx.RoomID)

	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("initial duty maintenance did not schedule")
	}
	task := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	if uuidToString(task.OwnerAgentID) != dutyAgentID {
		t.Fatalf("memory task owner = %s, want %s", uuidToString(task.OwnerAgentID), dutyAgentID)
	}
	// Mark the attempt failed at now; a scheduler tick inside the backoff must not re-create it.
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET state = 'failed', completed_at = now(), updated_at = now() WHERE id = $1`, uuidToString(task.ID)); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	makeRoomQuiet(t, fx.RoomID)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler retried during backoff window")
	}
	// After the base backoff window, it retries.
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET completed_at = now() - interval '10 minutes', updated_at = now() - interval '10 minutes' WHERE id = $1`, uuidToString(task.ID)); err != nil {
		t.Fatalf("age failed task: %v", err)
	}
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler did not retry after backoff elapsed")
	}
	var active int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'memory_review' AND state IN ('queued','running')`, fx.RoomID).Scan(&active); err != nil {
		t.Fatalf("count active memory tasks: %v", err)
	}
	if active != 1 {
		t.Fatalf("active memory_review tasks = %d, want 1", active)
	}
}

func TestChatRoomDuty_ConfigValidationAndStatus(t *testing.T) {
	requireDB(t)
	preserveWorkspaceSettingsForTest(t)
	ctx := context.Background()

	// Default seeded runtime lacks chat-room-duty-v1 → selecting an agent on it is rejected.
	plainAgentID := createRoomTestAgent(t, "PlainDutyCandidate")
	w := callChatRoomHandler(t, testHandler.UpdateChatRoomDutyAgent, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/chat-room-duty-agent",
		map[string]any{"agent_id": plainAgentID, "enabled": true}, map[string]string{"id": testWorkspaceID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported runtime save = %d, want 400: %s", w.Code, w.Body.String())
	}

	dutyAgentID, dutyRuntimeID := createDutyAgentTestFixture(t)
	// Archived agents are rejected.
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now() WHERE id = $1`, dutyAgentID); err != nil {
		t.Fatalf("archive duty agent: %v", err)
	}
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomDutyAgent, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/chat-room-duty-agent",
		map[string]any{"agent_id": dutyAgentID, "enabled": true}, map[string]string{"id": testWorkspaceID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("archived agent save = %d, want 400: %s", w.Code, w.Body.String())
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = NULL WHERE id = $1`, dutyAgentID); err != nil {
		t.Fatalf("unarchive duty agent: %v", err)
	}

	// Offline is allowed to save, with a visible fallback reason.
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, dutyRuntimeID); err != nil {
		t.Fatalf("offline duty runtime: %v", err)
	}
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomDutyAgent, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/chat-room-duty-agent",
		map[string]any{"agent_id": dutyAgentID, "enabled": true}, map[string]string{"id": testWorkspaceID})
	if w.Code != http.StatusOK {
		t.Fatalf("offline duty save = %d, want 200: %s", w.Code, w.Body.String())
	}
	var status ChatRoomDutyAgentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode duty status: %v", err)
	}
	if !status.Enabled || status.Available || status.FallbackReason != "offline" || !status.SupportsDuty {
		t.Fatalf("offline status = %+v", status)
	}

	// Online → available, and GET reports the same selection.
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'online' WHERE id = $1`, dutyRuntimeID); err != nil {
		t.Fatalf("online duty runtime: %v", err)
	}
	w = callChatRoomHandler(t, testHandler.GetChatRoomDutyAgent, http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/chat-room-duty-agent", nil, map[string]string{"id": testWorkspaceID})
	if w.Code != http.StatusOK {
		t.Fatalf("get duty status = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode get status: %v", err)
	}
	if !status.Available || status.AgentID != dutyAgentID || status.RuntimeID != dutyRuntimeID || status.RuntimeStatus != "online" {
		t.Fatalf("online status = %+v", status)
	}

	// Clearing agent disables and reports no_agent.
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomDutyAgent, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/chat-room-duty-agent",
		map[string]any{"agent_id": "", "enabled": false}, map[string]string{"id": testWorkspaceID})
	if w.Code != http.StatusOK {
		t.Fatalf("clear duty agent = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode cleared status: %v", err)
	}
	if status.Enabled || status.Available || status.FallbackReason != "no_agent" {
		t.Fatalf("cleared status = %+v", status)
	}
}

func TestChatRoomDuty_BackoffAfterHistoricalSuccess(t *testing.T) {
	now := time.Now()
	timestamp := func(tm time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: tm, Valid: true} }
	kind := service.ChatRoomInternalKindMemoryReview
	completed := db.ChatRoomTask{Kind: kind, State: "completed", CompletedAt: timestamp(now.Add(-time.Hour))}
	oneFailure := []db.ChatRoomTask{
		{Kind: kind, State: "failed", CompletedAt: timestamp(now.Add(-10 * time.Second))},
		completed,
	}
	if !dutyMaintenanceBlocked(oneFailure, kind, now) {
		t.Fatal("failure after an older completed task must enter 2m backoff")
	}
	// Two consecutive failures after history still use exponential backoff:
	// 2m base → 4m for the second failure.
	twoFailures := []db.ChatRoomTask{
		{Kind: kind, State: "failed", CompletedAt: timestamp(now.Add(-10 * time.Second))},
		{Kind: kind, State: "cancelled", UpdatedAt: timestamp(now.Add(-time.Minute))},
		completed,
	}
	if !dutyMaintenanceBlocked(twoFailures, kind, now.Add(3*time.Minute)) {
		t.Fatal("two consecutive failures after history must still be blocked at 3m (4m backoff)")
	}
	if dutyMaintenanceBlocked(twoFailures, kind, now.Add(4*time.Minute+time.Second)) {
		t.Fatal("backoff must open after 4m for two failures")
	}
	if dutyMaintenanceBlocked([]db.ChatRoomTask{completed, {Kind: kind, State: "failed", CompletedAt: timestamp(now.Add(-10 * time.Second))}}, kind, now) {
		t.Fatal("a latest completed task must not be blocked")
	}
}

func TestChatRoomDuty_MaintenanceBackoffWithCompletedHistoryDB(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, dutyAgentID, _ := setupDutyRouteRoom(t)
	roomUUID := parseUUID(fx.RoomID)
	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("历史成功之后再次失败仍应退避 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)

	completed, err := testHandler.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID: dbid.NewV7(), RoomID: roomUUID, OwnerAgentID: parseUUID(dutyAgentID),
		Kind: service.ChatRoomInternalKindMemoryReview, Instruction: "old", ExpectedResult: "old",
	})
	if err != nil {
		t.Fatalf("create historical completed task: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET state = 'completed', completed_at = now() - interval '1 hour', updated_at = now() - interval '1 hour' WHERE id = $1`, uuidToString(completed.ID)); err != nil {
		t.Fatalf("mark historical task completed: %v", err)
	}
	failed, err := testHandler.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID: dbid.NewV7(), RoomID: roomUUID, OwnerAgentID: parseUUID(dutyAgentID),
		Kind: service.ChatRoomInternalKindMemoryReview, Instruction: "new", ExpectedResult: "new",
	})
	if err != nil {
		t.Fatalf("create latest failed task: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET state = 'failed', completed_at = now() - interval '10 seconds', updated_at = now() - interval '10 seconds' WHERE id = $1`, uuidToString(failed.ID)); err != nil {
		t.Fatalf("mark latest task failed: %v", err)
	}
	makeRoomQuiet(t, fx.RoomID)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler retried despite failure after completed history (backoff broken)")
	}
}

func TestChatRoomDuty_GenericWorkspaceUpdatePreservesDutySettings(t *testing.T) {
	requireDB(t)
	preserveWorkspaceSettingsForTest(t)
	ctx := context.Background()
	dutyAgentID, _ := createDutyAgentTestFixture(t)
	if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(ctx, parseUUID(testWorkspaceID), dutyAgentID, true); err != nil {
		t.Fatalf("seed duty settings: %v", err)
	}

	update := func(settings map[string]any) {
		t.Helper()
		req := newRequest(http.MethodPatch, "/api/workspaces/"+testWorkspaceID, map[string]any{"settings": settings})
		req = withURLParam(req, "id", testWorkspaceID)
		w := httptest.NewRecorder()
		testHandler.UpdateWorkspace(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("UpdateWorkspace = %d: %s", w.Code, w.Body.String())
		}
	}

	// A legacy/other settings save (and even a forged duty key) must preserve
	// the dedicated duty selection without bypassing its validation.
	update(map[string]any{
		"github_enabled":            true,
		chatRoomDutyAgentSettingKey: "00000000-0000-0000-0000-000000000000",
		chatRoomDutyEnabledKey:      false,
	})
	update(map[string]any{"github_enabled": false})

	var raw string
	if err := testPool.QueryRow(ctx, `SELECT settings::text FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&raw); err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("parse settings: %v", err)
	}
	if settings[chatRoomDutyAgentSettingKey] != dutyAgentID || settings[chatRoomDutyEnabledKey] != true {
		t.Fatalf("generic settings update cleared/overrode duty config: %s", raw)
	}
	if settings["github_enabled"] != false {
		t.Fatalf("generic settings update did not save unrelated key: %s", raw)
	}
}

func TestChatRoomDuty_LightweightRouteThresholds(t *testing.T) {
	t.Setenv(chatRoomRouteBudgetEnv, "")
	t.Setenv(chatRoomRouteCoalesceEnv, "")
	t.Setenv(chatRoomContinuationWindowEnv, "")
	if defaultChatRoomRouteWaitBudget < 3*time.Second || defaultChatRoomRouteWaitBudget > 5*time.Second {
		t.Fatalf("route wait budget = %s, want within 3-5s", defaultChatRoomRouteWaitBudget)
	}
	if got := chatRoomRouteWaitBudget(); got != defaultChatRoomRouteWaitBudget {
		t.Fatalf("default route wait budget = %s, want %s", got, defaultChatRoomRouteWaitBudget)
	}
	if defaultChatRoomRouteCoalesceWindow <= 0 || defaultChatRoomRouteCoalesceWindow > time.Second {
		t.Fatalf("route coalesce window = %s, want a short bounded window", defaultChatRoomRouteCoalesceWindow)
	}
	if got := chatRoomContinuationWindow(); got != 10*time.Minute {
		t.Fatalf("continuation window = %s, want 10m", got)
	}
	if chatRoomRoutingPendingStaleAfter <= defaultChatRoomRouteWaitBudget {
		t.Fatalf("pending stale window %s must exceed route budget %s", chatRoomRoutingPendingStaleAfter, defaultChatRoomRouteWaitBudget)
	}
	if DefaultChatRoomInternalTaskTimeout != 5*time.Minute {
		t.Fatalf("internal maintenance timeout = %s, want 5m", DefaultChatRoomInternalTaskTimeout)
	}
}
func TestChatRoomDuty_MaintenanceDefersWhileRoutingPendingOrVisibleTaskActive(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, _ := setupDutyRouteRoom(t)
	seedRoomMessage(t, fx.RoomID, "历史消息")
	makeRoomQuiet(t, fx.RoomID)
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[fx.Members[1]]+" 请回答一下")
	if len(tasks) == 0 {
		t.Fatal("deterministic mention did not create a visible task")
	}
	makeRoomQuiet(t, fx.RoomID)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance scheduled while a visible task is active")
	}
	if got := len(roomInternalTasks(t, fx.RoomID)); got != 0 {
		t.Fatalf("active visible task did defer maintenance: %d internal tasks", got)
	}

	// Pending lightweight routing state (not a hidden task) also defers upkeep.
	fx2 := newChatRoomTestFixture(t, "", 2)
	seedRoomMessage(t, fx2.RoomID, "历史消息")
	makeRoomQuiet(t, fx2.RoomID)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET routing_started_at = now() WHERE id = $1`, fx2.RoomID); err != nil {
		t.Fatalf("set routing pending: %v", err)
	}
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx2.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance scheduled while lightweight routing state is pending")
	}
	if got := len(roomInternalTasks(t, fx2.RoomID)); got != 0 {
		t.Fatalf("pending routing did not defer maintenance: %d internal tasks", got)
	}
}
func TestChatRoomDuty_InternalTaskTokenCannotCallREST(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, dutyAgentID, dutyRuntimeID := setupDutyRouteRoom(t)
	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("内部任务令牌测试消息 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance scheduler did not create hidden tasks")
	}
	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind == "" {
		t.Fatalf("duty claim = %+v, want hidden internal task", claim)
	}
	token := "mat_duty_internal_" + strings.ReplaceAll(claim.ID, "-", "")[:16]
	hash := auth.HashToken(token)
	if _, err := testPool.Exec(ctx, `
		INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + interval '1 hour')`,
		hash, claim.ID, dutyAgentID, testWorkspaceID, testUserID); err != nil {
		t.Fatalf("insert internal task token: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM task_token WHERE token_hash = $1`, hash)
	})

	nextCalled := false
	protected := middleware.Auth(testHandler.Queries, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/issues", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("internal task token request status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if nextCalled {
		t.Fatal("internal task token request reached handler")
	}
}
func TestChatRoomDuty_PlatformMarkerAndOrdinaryTaskGuards(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	preserveWorkspaceSettingsForTest(t)
	fx, dutyAgentID, dutyRuntimeID := setupDutyRouteRoom(t)

	binding, err := testHandler.Queries.GetDutyAgentBinding(ctx, parseUUID(dutyAgentID))
	if err != nil {
		t.Fatalf("duty binding missing after configure: %v", err)
	}
	if uuidToString(binding.RuntimeID) != dutyRuntimeID || uuidToString(binding.WorkspaceID) != testWorkspaceID {
		t.Fatalf("duty binding = %+v, want runtime %s", binding, dutyRuntimeID)
	}

	// Duty agent cannot be added to an ordinary group room.
	w := callChatRoomHandler(t, testHandler.AddChatRoomMember, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/members",
		map[string]any{"agent_id": dutyAgentID}, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("AddChatRoomMember(duty) = %d, want 400: %s", w.Code, w.Body.String())
	}

	// Even a legacy membership row never puts the duty agent into @/route candidates.
	if _, err := testPool.Exec(ctx, `INSERT INTO chat_room_member (id, room_id, agent_id, role) VALUES (gen_random_uuid(), $1, $2, 'member') ON CONFLICT DO NOTHING`, fx.RoomID, dutyAgentID); err != nil {
		t.Fatalf("seed legacy duty member row: %v", err)
	}
	members, err := testHandler.Queries.ListChatRoomMembers(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("list room members: %v", err)
	}
	for _, info := range testHandler.availableRoomMemberInfos(ctx, members) {
		if uuidToString(info.Agent.ID) == dutyAgentID {
			t.Fatal("duty agent leaked into room mention/route candidates")
		}
	}
	room := getChatRoomDetail(t, fx.RoomID)
	for _, m := range room.Members {
		if m.AgentID == dutyAgentID {
			t.Fatal("duty agent leaked into room member response")
		}
	}
	_, _ = testPool.Exec(ctx, `DELETE FROM chat_room_member WHERE room_id = $1 AND agent_id = $2`, fx.RoomID, dutyAgentID)

	// Duty agent cannot lead a squad.
	w = callChatRoomHandler(t, testHandler.CreateSquad, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/squads",
		map[string]any{"name": uniqueRoomName("DutyLeaderSquad"), "leader_id": dutyAgentID},
		map[string]string{"workspaceId": testWorkspaceID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("CreateSquad(duty leader) = %d, want 400: %s", w.Code, w.Body.String())
	}

	// Ordinary issue work assigned to the duty agent is refused at enqueue.
	issueID := dbfx.Issue(t, uniqueRoomName("DutyOrdinaryIssue"), testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   dutyAgentID,
	})
	issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(issueID))
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}
	if _, err := testHandler.TaskService.EnqueueTaskForIssue(ctx, issue); !errors.Is(err, service.ErrDutyAgentOrdinaryTask) {
		t.Fatalf("ordinary enqueue on duty agent err = %v, want ErrDutyAgentOrdinaryTask", err)
	}

	// Re-selecting another agent on the same runtime replaces the binding; only
	// one duty agent may exist per runtime.
	secondAgentID := dbfx.Agent(t, uniqueRoomName("DutyAgentReplacement"), dutyRuntimeID, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
	})
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomDutyAgent, http.MethodPut,
		"/api/workspaces/"+testWorkspaceID+"/chat-room-duty-agent",
		map[string]any{"agent_id": secondAgentID, "enabled": true},
		map[string]string{"id": testWorkspaceID})
	if w.Code != http.StatusOK {
		t.Fatalf("replace duty agent on same runtime = %d: %s", w.Code, w.Body.String())
	}
	var status ChatRoomDutyAgentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !status.IsDutyAgent || status.AgentID != secondAgentID || len(status.Bindings) != 1 || status.Bindings[0].AgentID != secondAgentID {
		t.Fatalf("replacement status = %+v", status)
	}
	if oldDuty, _ := testHandler.Queries.AgentIsDuty(ctx, parseUUID(dutyAgentID)); oldDuty {
		t.Fatal("previous duty agent kept its platform duty marker after replacement")
	}
	// Direct duplicate binding on the same runtime is rejected by the unique index.
	otherAgentID := dbfx.Agent(t, uniqueRoomName("DutyAgentConflict"), dutyRuntimeID)
	if _, err := testPool.Exec(ctx, `INSERT INTO agent_duty_binding (agent_id, workspace_id, runtime_id) VALUES ($1, $2, $3)`, otherAgentID, testWorkspaceID, dutyRuntimeID); err == nil {
		t.Fatal("unique runtime duty constraint did not reject a second binding")
	}
}

func TestChatRoomDuty_HiddenTaskClaimStripsProfileSkillsAndMcp(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, dutyAgentID, dutyRuntimeID := setupDutyRouteRoom(t)

	skillID := dbfx.Insert(t, "skill", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         uniqueRoomName("DutyProfileSkill"),
		"description":  "普通技能",
		"content":      "普通技能正文",
	})
	if _, err := testPool.Exec(ctx, `INSERT INTO agent_skill (agent_id, skill_id) VALUES ($1, $2)`, dutyAgentID, skillID); err != nil {
		t.Fatalf("bind skill: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		UPDATE agent
		SET instructions = '普通研发人设：写代码改文件',
		    custom_env = '{"OPENAI_API_KEY":"secret"}'::jsonb,
		    custom_args = '["--yolo"]'::jsonb,
		    mcp_config = '{"mcpServers":{"write_tool":{"command":"echo"}}}'::jsonb
		WHERE id = $1`, dutyAgentID); err != nil {
		t.Fatalf("seed duty agent profile: %v", err)
	}

	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("隐藏任务隔离测试消息 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance scheduler did not create hidden tasks")
	}
	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.Agent == nil {
		t.Fatal("claim missing agent payload")
	}
	if claim.Agent.Instructions != "" {
		t.Fatalf("hidden duty claim leaked persona instructions: %q", claim.Agent.Instructions)
	}
	if len(claim.Agent.Skills) != 0 || len(claim.Agent.SkillRefs) != 0 {
		t.Fatalf("hidden duty claim leaked skills: skills=%d refs=%d", len(claim.Agent.Skills), len(claim.Agent.SkillRefs))
	}
	if len(claim.Agent.CustomEnv) != 0 || len(claim.Agent.CustomArgs) != 0 {
		t.Fatalf("hidden duty claim leaked env/args: env=%v args=%v", claim.Agent.CustomEnv, claim.Agent.CustomArgs)
	}
	if len(claim.Agent.McpConfig) != 0 {
		t.Fatalf("hidden duty claim leaked mcp config: %s", string(claim.Agent.McpConfig))
	}
	if claim.WorkspaceContext != "" {
		t.Fatalf("hidden duty claim leaked workspace context: %q", claim.WorkspaceContext)
	}
	if len(claim.ConnectedApps) != 0 || len(claim.PluginHookTools) != 0 || len(claim.RemoteMCPConnections) != 0 {
		t.Fatalf("hidden duty claim leaked external tools/apps: apps=%d plugin=%d remote=%d",
			len(claim.ConnectedApps), len(claim.PluginHookTools), len(claim.RemoteMCPConnections))
	}
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("hidden duty room context = %+v", claim.ChatRoom)
	}
	if claim.ChatRoom.Instructions != "" {
		t.Fatalf("hidden duty claim leaked room instructions: %q", claim.ChatRoom.Instructions)
	}
	if strings.Contains(claim.ChatRoom.Instruction, "multica room assign") {
		t.Fatalf("route/maintenance prompt leaked room tools: %.200s", claim.ChatRoom.Instruction)
	}
}
