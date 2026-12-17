package handler

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestChatRoomDB_ClaimOrderPrefersUserTaskOverInternalPriority(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)

	_, userTasks := sendRoomMessage(t, fx.RoomID, "用户消息优先")
	if len(userTasks) != 1 {
		t.Fatalf("send message tasks = %d, want 1", len(userTasks))
	}
	// Seed a hidden internal task at the low-level entry point while the user
	// task is already queued, then verify priority ordering in the DB/claim.
	testHandler.chatRoomMaybeEnqueueInternal(ctx, parseUUID(fx.RoomID), service.ChatRoomInternalKindMemoryReview)
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 1 || !internal[0].AgentTaskID.Valid {
		t.Fatalf("expected queued internal task, got %+v", internal)
	}
	readPriority := func(agentTaskID string) int32 {
		t.Helper()
		var p int32
		if err := testPool.QueryRow(ctx, `SELECT priority FROM agent_task_queue WHERE id = $1`, parseUUID(agentTaskID)).Scan(&p); err != nil {
			t.Fatalf("read task priority: %v", err)
		}
		return p
	}
	if p := readPriority(userTasks[0].AgentTaskID); p != service.ChatRoomUserTaskPriority {
		t.Fatalf("user task priority = %d, want %d", p, service.ChatRoomUserTaskPriority)
	}
	if p := readPriority(uuidToString(internal[0].AgentTaskID)); p != service.ChatRoomInternalTaskPriority {
		t.Fatalf("internal task priority = %d, want %d", p, service.ChatRoomInternalTaskPriority)
	}
	claimed := claimNextRoomTask(t, runtimeID)
	if claimed.ID != userTasks[0].AgentTaskID {
		t.Fatalf("claim picked %s before user task %s", claimed.ID, userTasks[0].AgentTaskID)
	}
	startRoomAgentTask(t, claimed.ID)
	completeRoomAgentTask(t, claimed.ID, "先回复用户", "")
	next := claimNextRoomTask(t, runtimeID)
	if next.ID != uuidToString(internal[0].AgentTaskID) {
		t.Fatalf("claim after user task picked %s, want internal %s", next.ID, internal[0].AgentTaskID)
	}
}

func TestChatRoomDB_UserMessagePreemptsRunningInternalAndBackfillsAfterQuiet(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)

	_, _ = sendRoomMessage(t, fx.RoomID, "第一条消息")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "第一条回复", "sess-lead-preempt")
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet idle room did not schedule internal memory review")
	}
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 1 || internal[0].Kind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected internal memory_review, got %+v", internal)
	}
	internalClaim := claimNextRoomTask(t, runtimeID)
	if internalClaim.ChatRoom == nil || internalClaim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected internal claim, got %+v", internalClaim.ChatRoom)
	}
	startRoomAgentTask(t, internalClaim.ID)
	if got := roomTaskByID(t, uuidToString(internal[0].ID)).State; got != "running" {
		t.Fatalf("internal task state before preempt = %q, want running", got)
	}

	// A human message arrives while internal maintenance is running: it must
	// yield immediately and the user task must be claimable next.
	_, userTasks := sendRoomMessage(t, fx.RoomID, "打断整理的新消息")
	if len(userTasks) != 1 {
		t.Fatalf("new user message tasks = %d, want 1", len(userTasks))
	}
	if got := roomTaskByID(t, uuidToString(internal[0].ID)).State; got != "cancelled" {
		t.Fatalf("running internal task state after user message = %q, want cancelled", got)
	}
	var internalAgentStatus string
	if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, parseUUID(internalClaim.ID)).Scan(&internalAgentStatus); err != nil {
		t.Fatalf("load internal agent task status: %v", err)
	}
	if internalAgentStatus != "cancelled" {
		t.Fatalf("internal agent task status after preempt = %q, want cancelled", internalAgentStatus)
	}
	userClaim := claimNextRoomTask(t, runtimeID)
	if userClaim.ID != userTasks[0].AgentTaskID {
		t.Fatalf("claim after preempt picked %s, want user task %s", userClaim.ID, userTasks[0].AgentTaskID)
	}
	startRoomAgentTask(t, userClaim.ID)
	completeRoomAgentTask(t, userClaim.ID, "第二条回复", "sess-lead-second")

	// After the room stays quiet again, maintenance is backfilled with fresh
	// input and the earlier messages are not lost.
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet scheduler did not backfill internal memory review")
	}
	allInternal := roomInternalTasks(t, fx.RoomID)
	if len(allInternal) != 2 {
		t.Fatalf("expected cancelled + backfilled internal tasks, got %+v", allInternal)
	}
	freshClaim := claimNextRoomTask(t, runtimeID)
	if freshClaim.ChatRoom == nil || freshClaim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected backfilled memory_review claim, got %+v", freshClaim.ChatRoom)
	}
	if freshClaim.ID == internalClaim.ID {
		t.Fatal("backfilled internal task reused the cancelled agent task")
	}
	if !strings.Contains(freshClaim.ChatRoom.Instruction, "打断整理的新消息") || !strings.Contains(freshClaim.ChatRoom.Instruction, "第一条消息") {
		t.Fatalf("backfilled internal instruction lost room messages: %q", freshClaim.ChatRoom.Instruction)
	}
	startRoomAgentTask(t, freshClaim.ID)
	completeRoomAgentTask(t, freshClaim.ID, `{"add":[{"text":"新消息里的关键事实"}],"update":[],"forget":[]}`, "")
	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	found := false
	for _, m := range memories {
		if m.Text == "新消息里的关键事实" {
			found = true
		}
	}
	if !found {
		t.Fatalf("backfilled memory review did not persist memory: %+v", memories)
	}
	if msgs := roomMessages(t, fx.RoomID); len(msgs) != 4 {
		t.Fatalf("preempt/backfill changed visible room messages: got %d, want 4", len(msgs))
	}
}

func TestChatRoomDB_UserMessageCancelsQueuedInternalTask(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)
	_, _ = sendRoomMessage(t, fx.RoomID, "第一条")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "好的", "")
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet scheduler did not enqueue internal task")
	}
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 1 || internal[0].State != "queued" {
		t.Fatalf("expected queued internal task, got %+v", internal)
	}
	_, userTasks := sendRoomMessage(t, fx.RoomID, "第二条")
	if len(userTasks) != 1 {
		t.Fatalf("second user message tasks = %d", len(userTasks))
	}
	if got := roomTaskByID(t, uuidToString(internal[0].ID)).State; got != "cancelled" {
		t.Fatalf("queued internal task state after user message = %q, want cancelled", got)
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ID != userTasks[0].AgentTaskID {
		t.Fatalf("claim got %s, want user task %s", claim.ID, userTasks[0].AgentTaskID)
	}
}

func TestChatRoomDB_InternalSchedulerDebouncesOnQuietWindow(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)
	_, _ = sendRoomMessage(t, fx.RoomID, "刚聊完天")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "收到", "")

	// Immediately after the turn the room is not quiet yet.
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler enqueued internal work during the quiet window")
	}
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 0 {
		t.Fatalf("quiet-window internal tasks = %+v", internal)
	}
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("scheduler did not enqueue internal work after quiet window")
	}
	// A second tick while that task is queued must not add another kind.
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now().Add(time.Minute), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler enqueued concurrent internal work")
	}
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 1 {
		t.Fatalf("expected single queued internal task, got %+v", internal)
	}
}

func TestChatRoomDB_InternalTaskShortTimeoutIsSilent(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)
	_, _ = sendRoomMessage(t, fx.RoomID, "超时也要安静")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "好的", "")
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet scheduler did not enqueue internal task")
	}
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 1 {
		t.Fatalf("internal tasks = %d", len(internal))
	}
	internalClaim := claimNextRoomTask(t, runtimeID)
	if internalClaim.ChatRoom == nil || internalClaim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected internal claim, got %+v", internalClaim.ChatRoom)
	}
	startRoomAgentTask(t, internalClaim.ID)

	var mu sync.Mutex
	var notifications []events.Event
	testHandler.Bus.Subscribe(protocol.EventChatRoomNotification, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if payload["room_id"] == fx.RoomID {
			mu.Lock()
			notifications = append(notifications, e)
			mu.Unlock()
		}
	})
	// Internal tasks use the short 2-minute timeout, not the 15-minute visible
	// timeout: a 3-minute-old internal task is stale while the visible timeout
	// parameter stays 15 minutes.
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET updated_at = now() - interval '3 minutes' WHERE id = $1`, internal[0].ID); err != nil {
		t.Fatalf("backdate internal task: %v", err)
	}
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed < 1 {
		t.Fatalf("short internal timeout sweep changed = %d, want >= 1", changed)
	}
	if got := roomTaskByID(t, uuidToString(internal[0].ID)).State; got != "failed" {
		t.Fatalf("timed-out internal task state = %q, want failed", got)
	}
	var agentStatus string
	if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, parseUUID(internalClaim.ID)).Scan(&agentStatus); err != nil {
		t.Fatalf("load timed-out internal agent task: %v", err)
	}
	if agentStatus != "cancelled" && agentStatus != "failed" {
		t.Fatalf("timed-out internal agent task status = %q", agentStatus)
	}
	if msgs := roomMessages(t, fx.RoomID); len(msgs) != 2 {
		t.Fatalf("internal timeout added visible room messages: %+v", msgs)
	}
	mu.Lock()
	noteCount := len(notifications)
	mu.Unlock()
	if noteCount != 0 {
		t.Fatalf("internal timeout emitted chat room notifications: %d", noteCount)
	}
	// Timeout counts as a failure, so immediate retry is backed off.
	testHandler.chatRoomMaybeEnqueueInternal(ctx, parseUUID(fx.RoomID), service.ChatRoomInternalKindMemoryReview)
	if got := roomInternalTasks(t, fx.RoomID); len(got) != 1 {
		t.Fatalf("timeout retry was not backed off: %+v", got)
	}
}

func TestChatRoomDB_HiddenInternalTaskExcludedFromAgentTaskHistory(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)
	_, userTasks := sendRoomMessage(t, fx.RoomID, "历史里别出现隐藏任务")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "完成", "")
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet scheduler did not enqueue internal task")
	}
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 1 || !internal[0].AgentTaskID.Valid {
		t.Fatalf("expected internal task with agent task id, got %+v", internal)
	}
	tasks, err := testHandler.Queries.ListAgentTasks(ctx, db.ListAgentTasksParams{
		AgentID:         parseUUID(fx.LeadID),
		BeforeCreatedAt: pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true},
		BeforeID:        parseUUID("ffffffff-ffff-ffff-ffff-ffffffffffff"),
		PageLimit:       100,
	})
	if err != nil {
		t.Fatalf("list agent tasks: %v", err)
	}
	sawRoot := false
	for _, task := range tasks {
		if uuidToString(task.ID) == uuidToString(internal[0].AgentTaskID) {
			t.Fatalf("hidden internal task leaked into agent task history: %+v", task)
		}
		if uuidToString(task.ID) == userTasks[0].AgentTaskID {
			sawRoot = true
		}
	}
	if !sawRoot {
		t.Fatalf("visible root task missing from agent task history: %+v", tasks)
	}
	if visible := visibleTaskHistory([]db.AgentTaskQueue{{ID: internal[0].AgentTaskID, Context: []byte(`{"internal_kind":"memory_review"}`)}}); len(visible) != 0 {
		t.Fatalf("visibleTaskHistory kept hidden internal task: %+v", visible)
	}
}

func TestChatRoomDB_QueuedTaskWaitReasonExplainsLegacySerialRuntime(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 0)
	_, tasks := sendRoomMessage(t, fx.RoomID, "为什么在排队")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d", len(tasks))
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	if len(detail.Tasks) != 1 {
		t.Fatalf("detail tasks = %+v", detail.Tasks)
	}
	if detail.Tasks[0].State != "queued" {
		t.Fatalf("task state = %q, want queued", detail.Tasks[0].State)
	}
	if !strings.Contains(detail.Tasks[0].WaitReason, "旧版 Multica") {
		t.Fatalf("queued task wait_reason = %q, want legacy runtime explanation", detail.Tasks[0].WaitReason)
	}
}

func TestChatRoomDB_QueuedTaskWaitReasonExplainsBusyAgent(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)
	_, firstTasks := sendRoomMessage(t, fx.RoomID, "第一条")
	if len(firstTasks) != 1 {
		t.Fatalf("first tasks = %d", len(firstTasks))
	}
	firstClaim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, firstClaim.ID)
	_, secondTasks := sendRoomMessage(t, fx.RoomID, "第二条")
	if len(secondTasks) != 1 {
		t.Fatalf("second tasks = %d", len(secondTasks))
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	for _, task := range detail.Tasks {
		if task.ID == secondTasks[0].ID {
			if !strings.Contains(task.WaitReason, "正在处理上一条消息") {
				t.Fatalf("busy-agent wait_reason = %q", task.WaitReason)
			}
			return
		}
	}
	t.Fatalf("second task missing from detail: %+v", detail.Tasks)
}

func TestChatRoomInternalBackoffExpandsAndResets(t *testing.T) {
	now := time.Now()
	mk := func(kind, state string, ago time.Duration) db.ChatRoomTask {
		at := now.Add(-ago)
		return db.ChatRoomTask{
			Kind:        kind,
			State:       state,
			UpdatedAt:   pgtype.Timestamptz{Time: at, Valid: true},
			CompletedAt: pgtype.Timestamptz{Time: at, Valid: true},
		}
	}
	kind := service.ChatRoomInternalKindMemoryReview
	// One failure 30s ago -> first backoff is 2m, still active.
	if remaining, active := chatRoomInternalBackoff([]db.ChatRoomTask{mk(kind, "failed", 30*time.Second)}, kind, now); !active || remaining <= 0 {
		t.Fatalf("single recent failure backoff = (%v, %v), want active", remaining, active)
	}
	// One failure 3m ago -> backoff elapsed.
	if _, active := chatRoomInternalBackoff([]db.ChatRoomTask{mk(kind, "failed", 3*time.Minute)}, kind, now); active {
		t.Fatal("elapsed failure backoff should not be active")
	}
	// Two recent failures -> 4m backoff, still active at 1m elapsed.
	if remaining, active := chatRoomInternalBackoff([]db.ChatRoomTask{
		mk(kind, "failed", time.Minute),
		mk(kind, "failed", 2*time.Minute),
	}, kind, now); !active || remaining < 2*time.Minute {
		t.Fatalf("two-failure backoff = (%v, %v), want ~3m remaining", remaining, active)
	}
	// A newer completion resets failure backoff.
	if _, active := chatRoomInternalBackoff([]db.ChatRoomTask{
		mk(kind, "completed", 10*time.Second),
		mk(kind, "failed", 20*time.Second),
	}, kind, now); active {
		t.Fatal("completion after failure must reset backoff")
	}
	// Preempted/cancelled rows are not failures.
	if _, active := chatRoomInternalBackoff([]db.ChatRoomTask{
		mk(kind, "cancelled", 10*time.Second),
	}, kind, now); active {
		t.Fatal("cancelled internal task must not count as failure")
	}
}
