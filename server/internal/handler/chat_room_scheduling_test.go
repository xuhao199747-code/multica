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

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/events"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/llm"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type roomLLMCall struct {
	System string
	User   string
}

// withRoomLLMCalls installs a scripted OpenAI-compatible stub for backend
// room routing/maintenance calls and records each request.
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

func resetChatRoomMaintenanceState(roomID string) {
	mgr := testHandler.chatRoomMaintenance()
	mgr.mu.Lock()
	delete(mgr.rooms, roomID)
	mgr.mu.Unlock()
}

func runRoomMaintenanceNow(t *testing.T, roomID string, now time.Time) bool {
	t.Helper()
	return testHandler.runChatRoomMaintenanceNow(context.Background(), parseUUID(roomID), now, ChatRoomInternalQuietPeriod)
}

func waitRoomMaintenanceIdle(t *testing.T, roomID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		mgr := testHandler.chatRoomMaintenance()
		mgr.mu.Lock()
		running := false
		if st := mgr.rooms[roomID]; st != nil {
			running = st.running
		}
		mgr.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("room maintenance job for %s did not finish in %v", roomID, timeout)
}

func TestChatRoomBackendMaintenance_OldRuntimeMemoryAndSummaryWithoutHiddenTasks(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	// 30 visible messages in a room whose sequence is well below the old fixed
	// 40+ cutoff prove summary triggering is based on unsummarized volume.
	for i := 1; i <= 30; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("历史消息 %d", i))
	}
	autoKeep, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "旧自动记忆", Origin: "automatic",
	})
	if err != nil {
		t.Fatalf("seed auto memory: %v", err)
	}
	autoForget, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "待删除自动记忆", Origin: "automatic",
	})
	if err != nil {
		t.Fatalf("seed auto memory 2: %v", err)
	}
	manual, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "人工规则：回答要简洁", Origin: "manual", Protected: true,
	})
	if err != nil {
		t.Fatalf("seed manual memory: %v", err)
	}
	manualUnprotected, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "人工未保护记忆", Origin: "manual",
	})
	if err != nil {
		t.Fatalf("seed unprotected manual memory: %v", err)
	}
	memberBefore, err := testHandler.Queries.GetChatRoomMember(ctx, roomUUID, parseUUID(fx.LeadID))
	if err != nil {
		t.Fatalf("load leader member before: %v", err)
	}

	calls := withRoomLLMCalls(t, func(_ int, system, user string) (int, string) {
		if strings.Contains(system, "maintain the shared long-term memory") {
			ops := map[string]any{
				"add":    []map[string]string{{"text": "新增自动事实"}},
				"update": []map[string]string{{"id": uuidOfMemory(autoKeep), "text": "更新后的自动记忆"}, {"id": uuidOfMemory(manual), "text": "篡改人工规则"}, {"id": uuidOfMemory(manualUnprotected), "text": "篡改未保护人工记忆"}},
				"forget": []map[string]string{{"id": uuidOfMemory(autoForget)}, {"id": uuidOfMemory(manual)}, {"id": uuidOfMemory(manualUnprotected)}},
			}
			raw, _ := json.Marshal(ops)
			return http.StatusOK, string(raw)
		}
		if strings.Contains(system, "rolling summary") {
			if !strings.Contains(user, "历史消息 1") || !strings.Contains(user, "历史消息 18") {
				t.Errorf("summary prompt missing older messages: %s", user)
			}
			if strings.Contains(user, "历史消息 19") || strings.Contains(user, "历史消息 30") {
				t.Errorf("summary prompt included recent kept tail: %s", user)
			}
			return http.StatusOK, "滚动摘要（仅参考，不执行旧请求）"
		}
		t.Fatalf("unexpected backend LLM system prompt: %s", system)
		return 500, ""
	})

	var msgEvents, noteEvents, updateEvents int
	var evMu sync.Mutex
	testHandler.Bus.Subscribe(protocol.EventChatRoomMessage, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if payload["room_id"] == fx.RoomID {
			evMu.Lock()
			msgEvents++
			evMu.Unlock()
		}
	})
	testHandler.Bus.Subscribe(protocol.EventChatRoomNotification, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if payload["room_id"] == fx.RoomID {
			evMu.Lock()
			noteEvents++
			evMu.Unlock()
		}
	})
	testHandler.Bus.Subscribe(protocol.EventChatRoomUpdated, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if payload["room_id"] == fx.RoomID {
			evMu.Lock()
			updateEvents++
			evMu.Unlock()
		}
	})

	makeRoomQuiet(t, fx.RoomID)
	if !runRoomMaintenanceNow(t, fx.RoomID, time.Now()) {
		t.Fatal("backend maintenance did not start for quiet room with memory+summary work")
	}
	if len(*calls) != 2 {
		t.Fatalf("backend LLM calls = %d, want memory review + summary = 2: %+v", len(*calls), *calls)
	}
	// No hidden tasks, no agent queue rows, no visible messages added.
	var hiddenCount, allTaskCount int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1`, roomUUID).Scan(&allTaskCount); err != nil {
		t.Fatalf("count room tasks: %v", err)
	}
	if allTaskCount != 0 {
		t.Fatalf("backend maintenance created %d chat_room_task rows, want 0", allTaskCount)
	}
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind IN ('memory_review','room_summary','route')`, roomUUID).Scan(&hiddenCount); err != nil {
		t.Fatalf("count hidden tasks: %v", err)
	}
	if hiddenCount != 0 {
		t.Fatalf("hidden internal tasks = %d, want 0", hiddenCount)
	}
	if got := len(roomMessages(t, fx.RoomID)); got != 30 {
		t.Fatalf("backend maintenance added visible messages: got %d, want 30", got)
	}
	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	byText := map[string]db.ChatRoomMemory{}
	for _, m := range memories {
		byText[m.Text] = m
	}
	if _, ok := byText["人工规则：回答要简洁"]; !ok {
		t.Fatal("background review modified/deleted protected manual memory")
	}
	if _, ok := byText["人工未保护记忆"]; !ok {
		t.Fatal("background review modified/deleted a non-automatic memory")
	}
	if _, ok := byText["篡改人工规则"]; ok {
		t.Fatal("background review wrote protected content")
	}
	if _, ok := byText["更新后的自动记忆"]; !ok {
		t.Fatalf("background review did not update automatic memory: %+v", memories)
	}
	if _, ok := byText["旧自动记忆"]; ok {
		t.Fatal("background review left old automatic memory after update")
	}
	if _, ok := byText["待删除自动记忆"]; ok {
		t.Fatal("background review did not forget outdated automatic memory")
	}
	if _, ok := byText["新增自动事实"]; !ok {
		t.Fatal("background review did not add new automatic memory")
	}
	summary, err := testHandler.Queries.GetChatRoomSummary(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load rolling summary: %v", err)
	}
	if summary.ThroughSequence <= 0 || summary.ThroughSequence >= 30 || !strings.Contains(summary.Content, "滚动摘要") {
		t.Fatalf("rolling summary = %+v", summary)
	}
	// Old 0.13.0 leader runtime is untouched: no task claimed, cursor/session unchanged.
	memberAfter, err := testHandler.Queries.GetChatRoomMember(ctx, roomUUID, parseUUID(fx.LeadID))
	if err != nil {
		t.Fatalf("load leader member after: %v", err)
	}
	if memberAfter.LastReadSequence != memberBefore.LastReadSequence || memberAfter.SessionID != memberBefore.SessionID {
		t.Fatalf("backend maintenance touched leader room session/cursor: before=%+v after=%+v", memberBefore, memberAfter)
	}
	var runtimeMeta string
	if err := testPool.QueryRow(ctx, `SELECT metadata::text FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&runtimeMeta); err != nil {
		t.Fatalf("read runtime metadata: %v", err)
	}
	if !strings.Contains(runtimeMeta, "0.13.0") {
		t.Fatalf("runtime metadata changed: %s", runtimeMeta)
	}
	var queueCount int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM agent_task_queue WHERE runtime_id = $1 AND context->>'chat_room_id' = $2`, runtimeID, fx.RoomID).Scan(&queueCount); err != nil {
		t.Fatalf("count agent queue rows: %v", err)
	}
	if queueCount != 0 {
		t.Fatalf("backend maintenance enqueued %d runtime tasks, want 0", queueCount)
	}
	evMu.Lock()
	gotMsg, gotNote, gotUpdate := msgEvents, noteEvents, updateEvents
	evMu.Unlock()
	if gotMsg != 0 || gotNote != 0 {
		t.Fatalf("backend maintenance emitted visible message/notification events: msg=%d note=%d", gotMsg, gotNote)
	}
	if gotUpdate == 0 {
		t.Fatal("backend maintenance did not publish room updated event")
	}
}

func uuidOfMemory(m db.ChatRoomMemory) string { return uuidToString(m.ID) }

func TestChatRoomBackendMaintenance_SummaryTriggersByUnsummarizedVolumeAndBudget(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	// 23 messages: below the 24-message volume threshold and small budget, so
	// no summary is due even though sequence is already > 40 (old rule would
	// have summarized; the new rule is volume/budget based).
	for i := 0; i < 23; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("短消息 %d", i+1))
	}
	room, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	if due, err := testHandler.chatRoomSummaryDue(ctx, room); err != nil || due {
		t.Fatalf("23 short messages summary due=%v err=%v, want false", due, err)
	}
	// Also verify a low-sequence room (<= 40) with enough unsummarized volume
	// becomes due: new trigger does not hardcode next_sequence > 40.
	low := newChatRoomTestFixture(t, "", 0)
	lowUUID := parseUUID(low.RoomID)
	for i := 0; i < chatRoomSummaryTriggerMessages; i++ {
		seedRoomMessage(t, low.RoomID, fmt.Sprintf("消息 %d", i+1))
	}
	lowRoom, err := testHandler.Queries.GetChatRoom(ctx, lowUUID)
	if err != nil {
		t.Fatalf("load low room: %v", err)
	}
	if lowRoom.NextSequence > 40 {
		t.Fatalf("fixture next_sequence = %d, want <= 40 to exercise new trigger", lowRoom.NextSequence)
	}
	if due, err := testHandler.chatRoomSummaryDue(ctx, lowRoom); err != nil || !due {
		t.Fatalf("24 messages in low-sequence room due=%v err=%v, want true", due, err)
	}
	// Context budget trigger: a few very long messages exceed the rune budget.
	big := newChatRoomTestFixture(t, "", 0)
	for i := 0; i < 3; i++ {
		seedRoomMessage(t, big.RoomID, strings.Repeat("长", 3000))
	}
	bigRoom, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(big.RoomID))
	if err != nil {
		t.Fatalf("load big room: %v", err)
	}
	if bigRoom.NextSequence > 40 {
		t.Fatalf("big room next_sequence = %d, want <= 40", bigRoom.NextSequence)
	}
	if due, err := testHandler.chatRoomSummaryDue(ctx, bigRoom); err != nil || !due {
		t.Fatalf("long-message rune budget due=%v err=%v, want true", due, err)
	}

	// Run summary for the 24-message room and check rolling through sequence
	// leaves the recent tail uncompressed.
	resetChatRoomMaintenanceState(low.RoomID)
	calls := withRoomLLMCalls(t, func(_ int, system, user string) (int, string) {
		if strings.Contains(system, "rolling summary") {
			return http.StatusOK, "第一版滚动摘要"
		}
		if strings.Contains(system, "maintain the shared long-term memory") {
			return http.StatusOK, `{"add":[],"update":[],"forget":[]}`
		}
		return 500, ""
	})
	makeRoomQuiet(t, low.RoomID)
	if !runRoomMaintenanceNow(t, low.RoomID, time.Now()) {
		t.Fatal("low-sequence room maintenance did not run")
	}
	summary, err := testHandler.Queries.GetChatRoomSummary(ctx, lowUUID)
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.ThroughSequence != 12 || !strings.Contains(summary.Content, "第一版滚动摘要") {
		t.Fatalf("summary = %+v, want through 12 (24 msgs - 12 kept)", summary)
	}
	// Newer unsummarized messages below threshold: not due; summary retained.
	for i := 0; i < 5; i++ {
		seedRoomMessage(t, low.RoomID, fmt.Sprintf("后续消息 %d", i+1))
	}
	lowRoom, _ = testHandler.Queries.GetChatRoom(ctx, lowUUID)
	if due, err := testHandler.chatRoomSummaryDue(ctx, lowRoom); err != nil || due {
		t.Fatalf("17 unsummarized messages due=%v err=%v, want false", due, err)
	}
	// Existing summary must be provided as reference input on the next rolling pass.
	for i := 0; i < 7; i++ {
		seedRoomMessage(t, low.RoomID, fmt.Sprintf("后续消息 %d", i+6))
	}
	lowRoom, _ = testHandler.Queries.GetChatRoom(ctx, lowUUID)
	if due, err := testHandler.chatRoomSummaryDue(ctx, lowRoom); err != nil || !due {
		t.Fatalf("24 unsummarized messages due=%v err=%v, want true", due, err)
	}
	resetChatRoomMaintenanceState(low.RoomID)
	makeRoomQuiet(t, low.RoomID)
	nextNow := time.Now().Add(2 * time.Minute)
	if !runRoomMaintenanceNow(t, low.RoomID, nextNow) {
		t.Fatal("second rolling summary pass did not run")
	}
	foundExisting := false
	for _, c := range *calls {
		if strings.Contains(c.System, "rolling summary") && strings.Contains(c.User, "第一版滚动摘要") {
			foundExisting = true
		}
	}
	if !foundExisting {
		t.Fatalf("rolling summary prompt did not include existing summary: %+v", *calls)
	}
	summary2, err := testHandler.Queries.GetChatRoomSummary(ctx, lowUUID)
	if err != nil {
		t.Fatalf("load summary 2: %v", err)
	}
	if summary2.ThroughSequence <= summary.ThroughSequence || summary2.ThroughSequence >= lowRoom.NextSequence {
		t.Fatalf("summary through sequence did not advance incrementally: first=%d second=%d next=%d", summary.ThroughSequence, summary2.ThroughSequence, lowRoom.NextSequence)
	}
	// Room claim gets summary + only messages after through (incremental delivery).
	_, tasks := sendRoomMessage(t, low.RoomID, "新的一轮问题")
	if len(tasks) != 1 {
		t.Fatalf("send after summary tasks = %d, want 1", len(tasks))
	}
	claim := claimNextRoomTask(t, handlerTestRuntimeID(t))
	if claim.ChatRoom == nil {
		t.Fatal("claim missing room context")
	}
	if !strings.Contains(claim.ChatRoom.Summary, "第一版滚动摘要") {
		t.Fatalf("claim missing rolling summary: %q", claim.ChatRoom.Summary)
	}
	firstSeq := claim.ChatRoom.Messages[0].Sequence
	if firstSeq <= summary2.ThroughSequence {
		t.Fatalf("claim incremental messages start at %d, want > summary through %d", firstSeq, summary2.ThroughSequence)
	}
}

func TestChatRoomBackendMaintenance_QuietDebounceSingleflightAndNoPreempt(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	resetChatRoomMaintenanceState(fx.RoomID)

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	started := make(chan struct{}, 4)
	var mu sync.Mutex
	callCount := 0
	calls := withRoomLLMCalls(t, func(_ int, system, user string) (int, string) {
		if strings.Contains(system, "maintain the shared long-term memory") {
			mu.Lock()
			callCount++
			idx := callCount
			mu.Unlock()
			if idx == 1 {
				started <- struct{}{}
				<-release
				return http.StatusOK, `{"add":[{"text":"第一条消息产生的记忆"}],"update":[],"forget":[]}`
			}
			if !strings.Contains(user, "第二条用户消息") {
				t.Errorf("coalesced second review missing new message: %s", user)
			}
			return http.StatusOK, `{"add":[{"text":"第二条消息产生的记忆"}],"update":[],"forget":[]}`
		}
		return http.StatusOK, "摘要"
	})
	_ = calls
	t.Cleanup(releaseFn)

	_, tasks := sendRoomMessage(t, fx.RoomID, "第一条用户消息")
	if len(tasks) != 1 {
		t.Fatalf("setup user tasks = %d, want 1", len(tasks))
	}
	makeRoomQuiet(t, fx.RoomID)
	now := time.Now()
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), now, ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler did not start background maintenance")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("background maintenance LLM call did not start")
	}
	// Singleflight + min interval: another tick while running must not start.
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), now.Add(time.Minute), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler started concurrent maintenance for same room")
	}
	// A new user message arrives while the background job is blocked: it must
	// not be blocked or cancel the job, and no hidden room task is created.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, userTasks := sendRoomMessage(t, fx.RoomID, "第二条用户消息")
		if len(userTasks) != 1 {
			t.Errorf("new user message tasks = %d, want 1", len(userTasks))
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("new user message was blocked by background maintenance")
	}
	var taskKinds []string
	rows, err := testPool.Query(ctx, `SELECT kind FROM chat_room_task WHERE room_id = $1 ORDER BY created_at`, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("list task kinds: %v", err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		taskKinds = append(taskKinds, k)
	}
	rows.Close()
	for _, k := range taskKinds {
		if k == "memory_review" || k == "room_summary" || k == "route" {
			t.Fatalf("background maintenance leaked hidden room task kind %q", k)
		}
	}
	releaseFn()
	waitRoomMaintenanceIdle(t, fx.RoomID, 3*time.Second)

	// First pass persisted its snapshot; new message still needs a coalesced
	// pass once min interval and quiet window elapse.
	beforeCount := callCount
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), now.Add(time.Second), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler ignored minimum interval between room maintenance jobs")
	}
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), now.Add(chatRoomMaintenanceMinInterval+time.Second), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler did not run coalesced follow-up maintenance")
	}
	waitRoomMaintenanceIdle(t, fx.RoomID, 3*time.Second)
	mu.Lock()
	gotCalls := callCount
	mu.Unlock()
	if gotCalls != beforeCount+1 {
		t.Fatalf("coalesced maintenance LLM calls = %d, want %d", gotCalls, beforeCount+1)
	}
	memories, _ := testHandler.Queries.ListChatRoomMemories(ctx, parseUUID(fx.RoomID))
	found := false
	for _, m := range memories {
		if m.Text == "第二条消息产生的记忆" {
			found = true
		}
	}
	if !found {
		t.Fatalf("coalesced maintenance did not process message that arrived while job ran: %+v", memories)
	}
	// Job never posted visible messages or notifications.
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" {
			t.Fatalf("background maintenance posted system message: %+v", m)
		}
	}
}

func TestChatRoomBackendMaintenance_FailureBackoffSilentRetryAndTimeout(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	var failMode sync.Mutex
	fail := true
	setFail := func(v bool) {
		failMode.Lock()
		fail = v
		failMode.Unlock()
	}
	withRoomLLMCalls(t, func(_ int, system, user string) (int, string) {
		failMode.Lock()
		defer failMode.Unlock()
		if fail {
			return http.StatusInternalServerError, ""
		}
		return http.StatusOK, `{"add":[{"text":"重试成功记忆"}],"update":[],"forget":[]}`
	})
	_, tasks := sendRoomMessage(t, fx.RoomID, "失败要安静")
	if len(tasks) != 1 {
		t.Fatalf("setup tasks = %d", len(tasks))
	}
	leadClaim := claimNextRoomTask(t, handlerTestRuntimeID(t))
	startRoomAgentTask(t, leadClaim.ID)
	completeRoomAgentTask(t, leadClaim.ID, "好的", "")
	msgsBefore := len(roomMessages(t, fx.RoomID))

	var noteEvents int
	var evMu sync.Mutex
	testHandler.Bus.Subscribe(protocol.EventChatRoomNotification, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if payload["room_id"] == fx.RoomID {
			evMu.Lock()
			noteEvents++
			evMu.Unlock()
		}
	})

	makeRoomQuiet(t, fx.RoomID)
	now := time.Now()
	if !runRoomMaintenanceNow(t, fx.RoomID, now) {
		t.Fatal("failing maintenance should still have started")
	}
	mgr := testHandler.chatRoomMaintenance()
	mgr.mu.Lock()
	st := mgr.rooms[fx.RoomID]
	failures := st.memoryFailures
	backoffUntil := st.memoryBackoffUntil
	mgr.mu.Unlock()
	if failures != 1 || !backoffUntil.After(now) {
		t.Fatalf("failure state = failures %d backoff %v, want 1 / future", failures, backoffUntil)
	}
	if got := len(roomMessages(t, fx.RoomID)); got != msgsBefore {
		t.Fatalf("failed maintenance added room messages: before=%d after=%d", msgsBefore, got)
	}
	evMu.Lock()
	if noteEvents != 0 {
		evMu.Unlock()
		t.Fatalf("failed maintenance emitted notification: %d", noteEvents)
	}
	evMu.Unlock()
	// Inside backoff the scheduler must not retry even if room is quiet.
	if runRoomMaintenanceNow(t, fx.RoomID, now.Add(time.Minute)) {
		t.Fatal("failed maintenance retried before backoff elapsed")
	}
	setFail(false)
	if !runRoomMaintenanceNow(t, fx.RoomID, now.Add(chatRoomMaintenanceBackoffBase+time.Second)) {
		t.Fatal("maintenance did not retry after backoff elapsed")
	}
	memories, _ := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	found := false
	for _, m := range memories {
		if m.Text == "重试成功记忆" {
			found = true
		}
	}
	if !found {
		t.Fatalf("retry did not persist memory: %+v", memories)
	}
	mgr.mu.Lock()
	st = mgr.rooms[fx.RoomID]
	if st.memoryFailures != 0 || !st.memoryBackoffUntil.IsZero() {
		t.Fatalf("successful retry did not reset backoff: %+v", st)
	}
	mgr.mu.Unlock()

	// Summary empty output is a failed attempt, silent, and retried after backoff.
	sumFx := newChatRoomTestFixture(t, "", 0)
	resetChatRoomMaintenanceState(sumFx.RoomID)
	for i := 0; i < chatRoomSummaryTriggerMessages; i++ {
		seedRoomMessage(t, sumFx.RoomID, fmt.Sprintf("摘要消息 %d", i+1))
	}
	var summaryBody sync.Mutex
	summaryContent := "   "
	withRoomLLMCalls(t, func(_ int, system, user string) (int, string) {
		if strings.Contains(system, "rolling summary") {
			summaryBody.Lock()
			defer summaryBody.Unlock()
			return http.StatusOK, summaryContent
		}
		return http.StatusOK, `{"add":[],"update":[],"forget":[]}`
	})
	reset := func() { resetChatRoomMaintenanceState(sumFx.RoomID) }
	_ = reset
	makeRoomQuiet(t, sumFx.RoomID)
	sumNow := time.Now()
	if !runRoomMaintenanceNow(t, sumFx.RoomID, sumNow) {
		t.Fatal("summary failure pass did not start")
	}
	if s, err := testHandler.Queries.GetChatRoomSummary(ctx, parseUUID(sumFx.RoomID)); err == nil && strings.TrimSpace(s.Content) != "" {
		t.Fatalf("empty summary output wrote summary row: %+v", s)
	}
	if runRoomMaintenanceNow(t, sumFx.RoomID, sumNow.Add(time.Minute)) {
		t.Fatal("summary retried inside failure backoff")
	}
	summaryBody.Lock()
	summaryContent = "恢复后的滚动摘要"
	summaryBody.Unlock()
	makeRoomQuiet(t, sumFx.RoomID)
	if !runRoomMaintenanceNow(t, sumFx.RoomID, sumNow.Add(chatRoomMaintenanceBackoffBase+time.Second)) {
		t.Fatal("summary did not retry after backoff")
	}
	summary, err := testHandler.Queries.GetChatRoomSummary(ctx, parseUUID(sumFx.RoomID))
	if err != nil || !strings.Contains(summary.Content, "恢复后的滚动摘要") {
		t.Fatalf("summary after retry = %+v err=%v", summary, err)
	}

	// Model timeout is bound and silent: shorten the call timeout for the test.
	toFx := newChatRoomTestFixture(t, "", 0)
	resetChatRoomMaintenanceState(toFx.RoomID)
	_, _ = sendRoomMessage(t, toFx.RoomID, "超时也要安静")
	origCallTimeout := chatRoomMaintenanceCallTimeout
	chatRoomMaintenanceCallTimeout = 60 * time.Millisecond
	t.Cleanup(func() { chatRoomMaintenanceCallTimeout = origCallTimeout })
	block := make(chan struct{})
	var blockOnce sync.Once
	blockFn := func() { blockOnce.Do(func() { close(block) }) }
	withRoomLLMCalls(t, func(_ int, _, _ string) (int, string) {
		<-block
		return http.StatusOK, `{"add":[],"update":[],"forget":[]}`
	})
	t.Cleanup(blockFn)
	makeRoomQuiet(t, toFx.RoomID)
	start := time.Now()
	if !runRoomMaintenanceNow(t, toFx.RoomID, time.Now()) {
		t.Fatal("timeout maintenance did not start")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout maintenance blocked too long: %v", elapsed)
	}
	if got := len(roomMessages(t, toFx.RoomID)); got != 1 {
		t.Fatalf("timeout maintenance added room messages: got %d", got)
	}
}

func TestChatRoomBackendMaintenance_InChatRememberAndForgetWorkOnOldRuntime(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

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

	// Background review must never overwrite/forget this protected manual memory.
	seedRoomMessage(t, fx.RoomID, "后续对话")
	withRoomLLMCalls(t, func(_ int, system, _ string) (int, string) {
		if strings.Contains(system, "maintain the shared long-term memory") {
			raw, _ := json.Marshal(map[string]any{
				"add":    []map[string]string{{"text": "自动补充"}},
				"update": []map[string]string{{"id": uuidToString(memories[0].ID), "text": "被自动改写"}},
				"forget": []map[string]string{{"id": uuidToString(memories[0].ID)}},
			})
			return http.StatusOK, string(raw)
		}
		return http.StatusOK, "摘要"
	})
	makeRoomQuiet(t, fx.RoomID)
	if !runRoomMaintenanceNow(t, fx.RoomID, time.Now().Add(2*time.Minute)) {
		t.Fatal("background review did not run")
	}
	memories, _ = testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	hasManual, hasAuto := false, false
	for _, m := range memories {
		if m.Text == "大王喜欢简洁回答" && m.Protected && m.Origin == "manual" {
			hasManual = true
		}
		if m.Text == "自动补充" {
			hasAuto = true
		}
		if m.Text == "被自动改写" {
			t.Fatal("background review overwrote protected manual memory")
		}
	}
	if !hasManual || !hasAuto {
		t.Fatalf("memories after review = %+v, want protected manual + auto", memories)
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
}

func TestChatRoomBackendMaintenance_DisabledLLMSkipsWithoutTasksOrMessages(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	prev := testHandler.LLM
	testHandler.LLM = nil
	t.Cleanup(func() { testHandler.LLM = prev })
	_, tasks := sendRoomMessage(t, fx.RoomID, "没有模型时保持安静")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d, want 1", len(tasks))
	}
	makeRoomQuiet(t, fx.RoomID)
	if n := testHandler.ScheduleChatRoomInternalMaintenance(ctx, time.Now(), ChatRoomInternalQuietPeriod, 100); n != 0 {
		t.Fatalf("disabled LLM scheduled %d maintenance jobs, want 0", n)
	}
	if got := len(roomMessages(t, fx.RoomID)); got != 1 {
		t.Fatalf("disabled LLM added room messages: %d", got)
	}
	var internal int
	_ = testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind IN ('memory_review','room_summary','route')`, parseUUID(fx.RoomID)).Scan(&internal)
	if internal != 0 {
		t.Fatalf("disabled LLM created %d hidden tasks", internal)
	}
}
