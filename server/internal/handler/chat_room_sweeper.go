package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	// DefaultChatRoomTaskTimeout bounds how long a queued/running room task may
	// stay without a terminal update before the server closes it. This is the
	// backstop against legacy/online daemons that never report completion; the
	// normal daemon completion path still finishes tasks long before this.
	DefaultChatRoomTaskTimeout = 15 * time.Minute
	// DefaultChatRoomInternalTaskTimeout bounds hidden memory_review /
	// room_summary tasks. Real model runs (especially concurrent ones) can take
	// around two minutes, so 5 minutes leaves room for normal completion while
	// still releasing a truly stuck runtime.
	DefaultChatRoomInternalTaskTimeout = 5 * time.Minute
	// ChatRoomReplyOfflineQueuedGrace bounds how long a queued room_reply task
	// may wait after its target runtime goes offline before the sweeper fails
	// it with a visible notice. The sweeper runs every ~30s, so the effective
	// recovery window is grace + one sweep tick.
	ChatRoomReplyOfflineQueuedGrace = 30 * time.Second
	chatRoomSweepBatchSize          = 100
)

// SweepStaleChatRoomTasks fails queued/running room tasks whose last state
// change is older than timeout. It cancels the linked agent task, publishes a
// clear system notice for visible tasks, and refreshes the room list so the UI
// never keeps showing a permanently-running task.
func (h *Handler) SweepStaleChatRoomTasks(ctx context.Context, timeout time.Duration, limit int) int {
	return h.SweepStaleChatRoomTasksWithTimeouts(ctx, timeout, DefaultChatRoomInternalTaskTimeout, limit)
}

// sweepOfflineQueuedRoomReplyTasks fails queued room_reply tasks (backing agent
// task still queued) whose target runtime has been offline past the short
// grace, cancels the backing agent task, and posts a visible system notice so
// the UI stops showing "正在输入…" for a reply that cannot start.
func (h *Handler) sweepOfflineQueuedRoomReplyTasks(ctx context.Context, now time.Time, limit int) int {
	offlineBefore := now.Add(-ChatRoomReplyOfflineQueuedGrace)
	tasks, err := h.Queries.ListOfflineQueuedRoomReplyTasks(ctx, offlineBefore, limit)
	if err != nil {
		slog.Warn("chat room sweeper: list offline queued room replies failed", "error", err)
		return 0
	}
	changed := 0
	for _, rt := range tasks {
		if ctx.Err() != nil {
			break
		}
		room, err := h.Queries.GetChatRoom(ctx, rt.RoomID)
		if err != nil {
			slog.Warn("chat room sweeper: load room failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", err)
			continue
		}
		cancelMessage := "目标成员当前离线，这条消息还没有送出。"
		if rt.AgentTaskID.Valid {
			if _, cerr := h.TaskService.CancelTaskWithReason(ctx, rt.AgentTaskID, cancelMessage, "runtime_offline"); cerr != nil && !errors.Is(cerr, pgx.ErrNoRows) {
				slog.Warn("chat room sweeper: cancel offline queued agent task failed",
					"room_id", uuidToString(rt.RoomID),
					"room_task_id", uuidToString(rt.ID),
					"agent_task_id", uuidToString(rt.AgentTaskID),
					"error", cerr)
			}
		}
		updated, ok, uerr := h.Queries.FailStaleChatRoomTask(ctx, rt.ID, offlineBefore)
		if uerr != nil {
			slog.Warn("chat room sweeper: fail offline queued room task failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", uerr)
			continue
		}
		if !ok {
			continue
		}
		changed++
		slog.Info("chat room sweeper: failed offline queued room reply",
			"room_id", uuidToString(rt.RoomID),
			"room_task_id", uuidToString(updated.ID),
			"kind", updated.Kind,
			"age", time.Since(updated.UpdatedAt.Time).Round(time.Second),
		)
		if h.fallbackReminderTask(ctx, room, updated) {
			continue
		}
		agentName := "该成员"
		if agent, aerr := h.Queries.GetAgent(ctx, updated.OwnerAgentID); aerr == nil && agent.Name != "" {
			agentName = agent.Name
		}
		h.postRoomSystemMessage(ctx, room, fmt.Sprintf(
			"%s 当前不在线，这条消息还没送出；请等对方上线后再发消息。", agentName))
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	return changed
}

// SweepStaleChatRoomTasksWithTimeouts is SweepStaleChatRoomTasks with separate
// visible/internal task cutoffs, allowing tests and deployments to tune the
// short hidden-maintenance timeout independently.
func (h *Handler) SweepStaleChatRoomTasksWithTimeouts(ctx context.Context, timeout, internalTimeout time.Duration, limit int) int {
	if timeout <= 0 {
		timeout = DefaultChatRoomTaskTimeout
	}
	if internalTimeout <= 0 {
		internalTimeout = DefaultChatRoomInternalTaskTimeout
	}
	if limit <= 0 {
		limit = chatRoomSweepBatchSize
	}
	now := time.Now()
	if _, cerr := h.Queries.ClearStaleChatRoomRoutingStartedAt(ctx, now.Add(-chatRoomRoutingPendingStaleAfter)); cerr != nil {
		slog.Warn("chat room sweeper: clear stale routing state failed", "error", cerr)
	}
	staleBefore := now.Add(-timeout)
	internalBefore := now.Add(-internalTimeout)
	// Legacy hidden route rows (pre-DAWE-99) use the same internal cutoff and
	// are retired silently; new routing never creates them.
	routeBefore := internalBefore
	changed := 0
	// DAWE-100: fail queued room_reply tasks whose target runtime has gone
	// offline, with a short grace, before the 15m visible-task timeout.
	changed += h.sweepOfflineQueuedRoomReplyTasks(ctx, now, limit)
	tasks, err := h.Queries.ListStaleChatRoomTasks(ctx, internalBefore, routeBefore, staleBefore, limit)
	if err != nil {
		slog.Warn("chat room sweeper: list stale tasks failed", "error", err)
		return changed
	}
	for _, rt := range tasks {
		if ctx.Err() != nil {
			break
		}
		room, err := h.Queries.GetChatRoom(ctx, rt.RoomID)
		if err != nil {
			slog.Warn("chat room sweeper: load room failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", err)
			continue
		}
		internal := service.IsInternalChatRoomKind(rt.Kind)
		cutoff := staleBefore
		cancelMessage := "这条回复长时间无响应，已自动结束，请重试。"
		if rt.Kind == service.ChatRoomInternalKindRoute {
			// Legacy hidden route task: never dispatch or fall back from here.
			cutoff = routeBefore
			cancelMessage = "群聊旧版路由任务已下线，已自动结束。"
		} else if internal {
			cutoff = internalBefore
			cancelMessage = "群聊后台整理任务超时，已自动结束。"
		}
		// Cancel the underlying agent task first so the runtime stops being
		// counted as busy and any late completion is ignored.
		if rt.AgentTaskID.Valid {
			if _, cerr := h.TaskService.CancelTaskWithReason(
				ctx, rt.AgentTaskID,
				cancelMessage,
				"timeout",
			); cerr != nil && !errors.Is(cerr, pgx.ErrNoRows) {
				slog.Warn("chat room sweeper: cancel agent task failed",
					"room_id", uuidToString(rt.RoomID),
					"room_task_id", uuidToString(rt.ID),
					"agent_task_id", uuidToString(rt.AgentTaskID),
					"error", cerr)
			}
		}
		updated, ok, uerr := h.Queries.FailStaleChatRoomTask(ctx, rt.ID, cutoff)
		if uerr != nil {
			slog.Warn("chat room sweeper: fail stale room task failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", uerr)
			continue
		}
		if !ok {
			// The task completed or was cancelled while we were processing it.
			continue
		}
		changed++
		slog.Info("chat room sweeper: failed stale room task",
			"room_id", uuidToString(rt.RoomID),
			"room_task_id", uuidToString(updated.ID),
			"kind", updated.Kind,
			"age", time.Since(updated.CreatedAt.Time).Round(time.Second),
		)
		if updated.Kind == service.ChatRoomInternalKindRoute {
			// Legacy pre-DAWE-99 hidden route tasks retire without dispatch;
			// they are invisible and their trigger message was already handled
			// by the new lightweight path after upgrade.
			continue
		}
		if internal {
			// Hidden maintenance failures stay silent and never refresh the UI.
			continue
		}
		if h.fallbackReminderTask(ctx, room, updated) {
			continue
		}
		agentName := "该 Agent"
		if agent, aerr := h.Queries.GetAgent(ctx, updated.OwnerAgentID); aerr == nil && agent.Name != "" {
			agentName = agent.Name
		}
		h.postRoomSystemMessage(ctx, room, fmt.Sprintf(
			"%s 的回复长时间无响应，已自动结束。请重试发送消息；如持续无响应，请检查该 Agent 所在电脑上的 Multica 是否正常运行。",
			agentName,
		))
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	return changed
}
