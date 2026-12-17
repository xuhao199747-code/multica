package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	// ChatRoomInternalQuietPeriod is how long a room must have no visible
	// activity before background memory/summary maintenance is scheduled. It
	// debounces rapid consecutive chat turns and keeps internal work out of the
	// leader's queue immediately after a reply.
	ChatRoomInternalQuietPeriod = 10 * time.Second
	// ChatRoomInternalFailureBackoffBase/Max bound silent retries after a
	// failed or timed-out hidden maintenance task.
	ChatRoomInternalFailureBackoffBase = 2 * time.Minute
	ChatRoomInternalFailureBackoffMax  = 15 * time.Minute

	chatRoomInternalTaskHistoryLimit = 100
	chatRoomMaintenanceBatchSize     = 100
)

// ScheduleChatRoomInternalMaintenance scans active rooms and enqueues at most
// one hidden maintenance task (memory_review or room_summary) for rooms that
// are idle and have been quiet for at least quietPeriod. It is safe to call
// periodically: the partial unique index and the active-internal check prevent
// duplicate or concurrent internal work.
func (h *Handler) ScheduleChatRoomInternalMaintenance(ctx context.Context, now time.Time, quiet time.Duration, limit int) int {
	if quiet <= 0 {
		quiet = ChatRoomInternalQuietPeriod
	}
	if limit <= 0 {
		limit = chatRoomMaintenanceBatchSize
	}
	rooms, err := h.Queries.ListActiveChatRoomsForMaintenance(ctx, limit)
	if err != nil {
		slog.Warn("chat room maintenance: list active rooms failed", "error", err)
		return 0
	}
	enqueued := 0
	for _, room := range rooms {
		if ctx.Err() != nil {
			break
		}
		if h.scheduleChatRoomInternalMaintenance(ctx, room.ID, now, quiet) {
			enqueued++
		}
	}
	return enqueued
}

// scheduleChatRoomInternalMaintenance handles one room. It returns true when a
// hidden internal task was enqueued.
func (h *Handler) scheduleChatRoomInternalMaintenance(ctx context.Context, roomID pgtype.UUID, now time.Time, quiet time.Duration) bool {
	if quiet <= 0 {
		quiet = ChatRoomInternalQuietPeriod
	}
	room, err := h.Queries.GetChatRoom(ctx, roomID)
	if err != nil || room.Status != "active" {
		return false
	}
	if _, ok := h.chatRoomInternalRuntime(ctx, room); !ok {
		return false
	}
	activeVisible, err := h.Queries.CountActiveVisibleChatRoomTasks(ctx, room.ID)
	if err != nil || activeVisible > 0 {
		return false
	}
	activeInternal, err := h.Queries.CountActiveInternalChatRoomTasks(ctx, room.ID)
	if err != nil || activeInternal > 0 {
		// Run one hidden maintenance task at a time so a single turn never
		// dumps both memory_review and room_summary into the leader queue.
		return false
	}
	lastActivity, err := h.Queries.GetChatRoomLastVisibleActivityAt(ctx, room.ID)
	if err != nil {
		return false
	}
	if now.Sub(lastActivity) < quiet {
		return false
	}
	if h.chatRoomMaybeEnqueueInternalAt(ctx, room, service.ChatRoomInternalKindMemoryReview, now) {
		return true
	}
	return h.chatRoomMaybeEnqueueInternalAt(ctx, room, service.ChatRoomInternalKindRoomSummary, now)
}

// preemptChatRoomInternalTasks cancels queued or running hidden maintenance
// tasks for a room so a new human message never queues behind them. Cancelled
// maintenance is re-created with fresh input once the room is quiet again.
func (h *Handler) preemptChatRoomInternalTasks(ctx context.Context, room db.ChatRoom) int {
	tasks, err := h.Queries.ListRecentChatRoomInternalTasks(ctx, room.ID, chatRoomInternalTaskHistoryLimit)
	if err != nil {
		slog.Warn("chat room preempt: list internal tasks failed", "room_id", uuidToString(room.ID), "error", err)
		return 0
	}
	preempted := 0
	for _, rt := range tasks {
		if rt.State != "queued" && rt.State != "running" {
			continue
		}
		if rt.AgentTaskID.Valid {
			if _, cerr := h.TaskService.CancelTaskWithReason(
				ctx, rt.AgentTaskID,
				"群聊有新消息，后台整理任务已让路。",
				"chat_room_preempted",
			); cerr != nil && !errors.Is(cerr, pgx.ErrNoRows) {
				slog.Warn("chat room preempt: cancel agent task failed",
					"room_id", uuidToString(room.ID),
					"room_task_id", uuidToString(rt.ID),
					"agent_task_id", uuidToString(rt.AgentTaskID),
					"error", cerr)
			}
		}
		ok, cerr := h.Queries.CancelActiveChatRoomTask(ctx, rt.ID)
		if cerr != nil {
			slog.Warn("chat room preempt: cancel room task failed",
				"room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", cerr)
			continue
		}
		if ok {
			preempted++
		}
	}
	if preempted > 0 {
		slog.Info("chat room internal tasks preempted for user message",
			"room_id", uuidToString(room.ID), "count", preempted)
	}
	return preempted
}

// chatRoomInternalRuntime returns the leader runtime when it is online and
// supports hidden internal maintenance tasks. Legacy daemons (e.g. 0.13.0)
// must be skipped entirely so internal work never enters their serial queue.
func (h *Handler) chatRoomInternalRuntime(ctx context.Context, room db.ChatRoom) (db.AgentRuntime, bool) {
	leader, err := h.Queries.GetAgent(ctx, room.LeadAgentID)
	if err != nil || leader.ArchivedAt.Valid || !leader.RuntimeID.Valid {
		return db.AgentRuntime{}, false
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, leader.RuntimeID)
	if err != nil || runtime.Status != "online" {
		return db.AgentRuntime{}, false
	}
	if !runtimeSupportsChatRoomInternal(runtime.Metadata) {
		return db.AgentRuntime{}, false
	}
	return runtime, true
}

// chatRoomInternalBackoff reports whether the same kind of hidden task is still
// in exponential failure backoff at now. Cancelled tasks (for example ones
// preempted by a user message) do not count as failures.
func chatRoomInternalBackoff(tasks []db.ChatRoomTask, kind string, now time.Time) (time.Duration, bool) {
	failures := 0
	var lastFailed time.Time
	for _, t := range tasks { // newest first
		if t.Kind != kind {
			continue
		}
		switch t.State {
		case "completed":
			// A completion only resets failures that are older than it. If we
			// already counted a newer failure, stop here and keep that failure's
			// backoff active.
			if failures == 0 {
				return 0, false
			}
			goto backoff
		case "failed":
			if failures == 0 {
				if t.CompletedAt.Valid {
					lastFailed = t.CompletedAt.Time
				} else if t.UpdatedAt.Valid {
					lastFailed = t.UpdatedAt.Time
				}
			}
			failures++
		}
	}
backoff:
	if failures == 0 {
		return 0, false
	}
	delay := ChatRoomInternalFailureBackoffBase
	for i := 1; i < failures && delay < ChatRoomInternalFailureBackoffMax; i++ {
		delay *= 2
	}
	if delay > ChatRoomInternalFailureBackoffMax {
		delay = ChatRoomInternalFailureBackoffMax
	}
	if lastFailed.IsZero() {
		return delay, true
	}
	remaining := delay - now.Sub(lastFailed)
	if remaining > 0 {
		return remaining, true
	}
	return 0, false
}

// chatRoomInternalThroughSequence returns the through_sequence recorded on the
// newest completed hidden task of kind, or 0 when none completed yet.
func chatRoomInternalThroughSequence(tasks []db.ChatRoomTask, kind string) int64 {
	for _, t := range tasks {
		if t.Kind == kind && t.State == "completed" {
			return chatRoomTaskMetadataInt64(t.Metadata, "through_sequence")
		}
	}
	return 0
}

// chatRoomTaskWaitReason explains why a visible queued room task has not
// started yet. The UI uses it to replace a bare "排队中" label with an
// actionable reason (legacy serial runtime, offline runtime, busy agent, etc.).
func (h *Handler) chatRoomTaskWaitReason(ctx context.Context, t db.ChatRoomTask) string {
	if t.State != "queued" {
		return ""
	}
	agent, err := h.Queries.GetAgent(ctx, t.OwnerAgentID)
	if err != nil {
		return ""
	}
	if !agent.RuntimeID.Valid {
		return "该 Agent 尚未绑定运行环境，绑定后会自动开始。"
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, agent.RuntimeID)
	if err != nil {
		return ""
	}
	if runtime.Status != "online" {
		return "该 Agent 所在的电脑离线，上线后会自动开始；请确认那台电脑上的 Multica 已启动。"
	}
	agentRunning, _ := h.Queries.CountRunningTasks(ctx, agent.ID)
	runtimeActive, _ := h.Queries.CountActiveTasksByRuntime(ctx, runtime.ID)
	if !runtimeSupportsChatRoom(runtime.Metadata) {
		if agentRunning > 0 || runtimeActive > 0 {
			return "当前电脑运行的是旧版 Multica，一次只能执行一个任务；等前一个任务结束后会自动开始。"
		}
		return "等待运行环境接收任务"
	}
	if agentRunning > 0 {
		return "该 Agent 正在处理上一条消息，完成后会自动开始。"
	}
	if runtime.MaxConcurrentTasks.Valid && runtimeActive >= int64(runtime.MaxConcurrentTasks.Int32) {
		return fmt.Sprintf("该电脑同时最多运行 %d 个任务，当前名额已满，空出后会自动开始。", runtime.MaxConcurrentTasks.Int32)
	}
	if runtimeActive > 0 {
		return "运行环境正在执行其他任务，空出并发名额后会自动开始。"
	}
	return "等待运行环境接收任务"
}
