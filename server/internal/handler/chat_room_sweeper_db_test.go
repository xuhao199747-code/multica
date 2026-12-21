package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func roomTaskMetadataString(meta []byte, key string) string {
	if len(meta) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

// ageRoomTaskForSweep makes a room task and its backing agent task look like
// they have been without fresh activity for age.
func ageRoomTaskForSweep(t *testing.T, roomTaskID, agentTaskID string, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	past := time.Now().Add(-age)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET updated_at = $2, created_at = LEAST(created_at, $2) WHERE id = $1`, roomTaskID, past); err != nil {
		t.Fatalf("age room task: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue
		SET started_at = CASE WHEN started_at IS NULL THEN started_at ELSE $2::timestamptz END,
		    dispatched_at = CASE WHEN dispatched_at IS NULL THEN dispatched_at ELSE $2::timestamptz END,
		    created_at = $2::timestamptz
		WHERE id = $1`, agentTaskID, past); err != nil {
		t.Fatalf("age agent task: %v", err)
	}
}

func reportRoomTaskProgress(t *testing.T, taskID, summary string) {
	t.Helper()
	req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/"+taskID+"/progress", map[string]any{
		"summary": summary,
		"step":    1,
		"total":   3,
	}), "taskId", taskID)
	testutil.Call(t, testHandler.ReportTaskProgress, req).Want(http.StatusOK)
}

func reportRoomTaskMessage(t *testing.T, taskID string, seq int, typ, content string) {
	t.Helper()
	req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/"+taskID+"/messages", map[string]any{
		"messages": []map[string]any{{
			"seq":     seq,
			"type":    typ,
			"tool":    "Read",
			"content": content,
		}},
	}), "taskId", taskID)
	testutil.Call(t, testHandler.ReportTaskMessages, req).Want(http.StatusOK)
}

func TestChatRoomDB_LongRunningRoomTaskWithProgressIsNotSwept(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)

	_, tasks := sendRoomMessage(t, fx.RoomID, "长任务只要持续有进度就不能被超时误杀")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d, want 1", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)

	// Past the old fixed 15-minute cutoff, but the task is still alive and
	// producing progress callbacks.
	ageRoomTaskForSweep(t, tasks[0].ID, claim.ID, 30*time.Minute)
	reportRoomTaskProgress(t, claim.ID, "仍然在执行步骤 2/4")
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed != 0 {
		t.Fatalf("sweep after fresh progress changed=%d, want 0", changed)
	}
	if rt := roomTaskByID(t, tasks[0].ID); rt.State != "running" {
		t.Fatalf("room task state after progress = %q, want running", rt.State)
	}

	// Streamed task output is also real progress and refreshes activity.
	ageRoomTaskForSweep(t, tasks[0].ID, claim.ID, 30*time.Minute)
	reportRoomTaskMessage(t, claim.ID, 1, "tool_use", "正在读取文件")
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed != 0 {
		t.Fatalf("sweep after fresh task message changed=%d, want 0", changed)
	}
	if rt := roomTaskByID(t, tasks[0].ID); rt.State != "running" {
		t.Fatalf("room task state after message = %q, want running", rt.State)
	}
	agentTask, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(claim.ID))
	if err != nil {
		t.Fatalf("load agent task: %v", err)
	}
	if agentTask.Status != "running" {
		t.Fatalf("agent task status = %q, want running", agentTask.Status)
	}
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" && strings.Contains(m.Content, "自动结束") {
			t.Fatalf("live long-running task received a timeout notice: %q", m.Content)
		}
	}
}

func TestChatRoomDB_IdleRoomTaskWarnsThenFailsWithAccurateNotice(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)

	_, tasks := sendRoomMessage(t, fx.RoomID, "真正没有进度的任务要先预告再结束")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d, want 1", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)

	// 13 minutes idle is inside the default 3-minute warning window before
	// the 15-minute idle timeout.
	ageRoomTaskForSweep(t, tasks[0].ID, claim.ID, 13*time.Minute)
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed != 0 {
		t.Fatalf("warning sweep changed=%d, want 0 (only warning)", changed)
	}
	if rt := roomTaskByID(t, tasks[0].ID); rt.State != "running" {
		t.Fatalf("room task state during warning = %q, want running", rt.State)
	}
	if got := roomTaskMetadataString(roomTaskByID(t, tasks[0].ID).Metadata, "idle_warning_at"); got == "" {
		t.Fatal("idle warning timestamp not recorded in metadata")
	}
	warnings := 0
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" && strings.Contains(m.Content, "没有新的进度输出") {
			warnings++
			if !strings.Contains(m.Content, "将自动结束") {
				t.Fatalf("warning notice missing heads-up wording: %q", m.Content)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("idle warning notices = %d, want 1; messages=%+v", warnings, roomMessages(t, fx.RoomID))
	}
	// Repeating the sweep during the same idle episode must not spam the room.
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed != 0 {
		t.Fatalf("repeat warning sweep changed=%d, want 0", changed)
	}
	warnings = 0
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" && strings.Contains(m.Content, "没有新的进度输出") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("repeat sweep duplicated warning: count=%d", warnings)
	}

	// Once the idle budget is exhausted, the task is failed and cancelled.
	ageRoomTaskForSweep(t, tasks[0].ID, claim.ID, 16*time.Minute)
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed < 1 {
		t.Fatalf("timeout sweep changed=%d, want >= 1", changed)
	}
	rt := roomTaskByID(t, tasks[0].ID)
	if rt.State != "failed" || !rt.CompletedAt.Valid {
		t.Fatalf("idle room task not failed: %+v", rt)
	}
	if got := roomTaskMetadataString(rt.Metadata, "timeout_reason"); got != "idle_timeout" {
		t.Fatalf("timeout_reason=%q, want idle_timeout", got)
	}
	agentTask, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(claim.ID))
	if err != nil {
		t.Fatalf("load agent task: %v", err)
	}
	if agentTask.Status != "cancelled" && agentTask.Status != "failed" {
		t.Fatalf("agent task status=%q, want cancelled/failed", agentTask.Status)
	}
	foundFinal := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType != "system" {
			continue
		}
		if strings.Contains(m.Content, "长时间无响应") || strings.Contains(m.Content, "检查该 Agent 所在电脑上的 Multica") {
			t.Fatalf("timeout notice uses misleading wording: %q", m.Content)
		}
		if strings.Contains(m.Content, "连续 15 分钟没有新的进度更新") && strings.Contains(m.Content, "可以重试发送消息") {
			foundFinal = true
		}
	}
	if !foundFinal {
		t.Fatalf("missing accurate idle-timeout notice with retry hint: %+v", roomMessages(t, fx.RoomID))
	}
}

func TestChatRoomDB_RunningRoomTaskOnOfflineRuntimeGetsOfflineNotice(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	var oldStatus string
	var oldLastSeen pgtype.Timestamptz
	if err := testPool.QueryRow(ctx, `SELECT status, last_seen_at FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&oldStatus, &oldLastSeen); err != nil {
		t.Fatalf("load runtime state: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET status = $2, last_seen_at = $3 WHERE id = $1`, runtimeID, oldStatus, oldLastSeen)
	})
	fx := newChatRoomTestFixture(t, "", 0)
	_, tasks := sendRoomMessage(t, fx.RoomID, "运行时离线导致的失联")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d, want 1", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'offline', last_seen_at = now() - interval '10 minutes' WHERE id = $1`, runtimeID); err != nil {
		t.Fatalf("mark runtime offline: %v", err)
	}
	ageRoomTaskForSweep(t, tasks[0].ID, claim.ID, 30*time.Minute)

	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed < 1 {
		t.Fatalf("offline runtime sweep changed=%d, want >= 1", changed)
	}
	rt := roomTaskByID(t, tasks[0].ID)
	if rt.State != "failed" {
		t.Fatalf("room task state=%q, want failed", rt.State)
	}
	if got := roomTaskMetadataString(rt.Metadata, "timeout_reason"); got != "runtime_offline" {
		t.Fatalf("timeout_reason=%q, want runtime_offline", got)
	}
	found := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType != "system" {
			continue
		}
		if strings.Contains(m.Content, "长时间无响应") {
			t.Fatalf("offline notice should not say 无响应: %q", m.Content)
		}
		if strings.Contains(m.Content, "运行环境已离线") && strings.Contains(m.Content, "重试发送消息") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing accurate offline notice: %+v", roomMessages(t, fx.RoomID))
	}
}

func TestChatRoomDB_QueuedRoomTaskTimeoutGetsQueueNotice(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)

	_, tasks := sendRoomMessage(t, fx.RoomID, "一直没人领取的排队任务")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d, want 1", len(tasks))
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET updated_at = now() - interval '30 minutes' WHERE id = $1`, tasks[0].ID); err != nil {
		t.Fatalf("age queued room task: %v", err)
	}
	if tasks[0].AgentTaskID != "" {
		if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET created_at = now() - interval '30 minutes' WHERE id = $1`, tasks[0].AgentTaskID); err != nil {
			t.Fatalf("age queued agent task: %v", err)
		}
	}
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed < 1 {
		t.Fatalf("queued timeout sweep changed=%d, want >= 1", changed)
	}
	rt := roomTaskByID(t, tasks[0].ID)
	if rt.State != "failed" {
		t.Fatalf("queued room task state=%q, want failed", rt.State)
	}
	if got := roomTaskMetadataString(rt.Metadata, "timeout_reason"); got != "queue_timeout" {
		t.Fatalf("timeout_reason=%q, want queue_timeout", got)
	}
	found := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType != "system" {
			continue
		}
		if strings.Contains(m.Content, "长时间无响应") {
			t.Fatalf("queue timeout notice should not say 无响应: %q", m.Content)
		}
		if strings.Contains(m.Content, "排队等待执行超时") && strings.Contains(m.Content, "重试发送消息") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing accurate queue notice: %+v", roomMessages(t, fx.RoomID))
	}
}
