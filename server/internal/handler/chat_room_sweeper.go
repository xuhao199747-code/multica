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
	chatRoomSweepBatchSize     = 100
)

// SweepStaleChatRoomTasks fails queued/running room tasks whose last state
// change is older than timeout. It cancels the linked agent task, publishes a
// clear system notice for visible tasks, and refreshes the room list so the UI
// never keeps showing a permanently-running task.
func (h *Handler) SweepStaleChatRoomTasks(ctx context.Context, timeout time.Duration, limit int) int {
	if timeout <= 0 {
		timeout = DefaultChatRoomTaskTimeout
	}
	if limit <= 0 {
		limit = chatRoomSweepBatchSize
	}
	staleBefore := time.Now().Add(-timeout)
	tasks, err := h.Queries.ListStaleChatRoomTasks(ctx, staleBefore, limit)
	if err != nil {
		slog.Warn("chat room sweeper: list stale tasks failed", "error", err)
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
		// Cancel the underlying agent task first so the runtime stops being
		// counted as busy and any late completion is ignored.
		if rt.AgentTaskID.Valid {
			if _, cerr := h.TaskService.CancelTaskWithReason(
				ctx, rt.AgentTaskID,
				"群聊任务长时间无响应，已自动结束，请重试。",
				"timeout",
			); cerr != nil && !errors.Is(cerr, pgx.ErrNoRows) {
				slog.Warn("chat room sweeper: cancel agent task failed",
					"room_id", uuidToString(rt.RoomID),
					"room_task_id", uuidToString(rt.ID),
					"agent_task_id", uuidToString(rt.AgentTaskID),
					"error", cerr)
			}
		}
		updated, ok, uerr := h.Queries.FailStaleChatRoomTask(ctx, rt.ID, staleBefore)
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
		internal := service.IsInternalChatRoomKind(updated.Kind)
		slog.Info("chat room sweeper: failed stale room task",
			"room_id", uuidToString(rt.RoomID),
			"room_task_id", uuidToString(updated.ID),
			"kind", updated.Kind,
			"age", time.Since(updated.CreatedAt.Time).Round(time.Second),
		)
		if !internal {
			agentName := "该 Agent"
			if agent, aerr := h.Queries.GetAgent(ctx, updated.OwnerAgentID); aerr == nil && agent.Name != "" {
				agentName = agent.Name
			}
			h.postRoomSystemMessage(ctx, room, fmt.Sprintf(
				"%s 的任务长时间无响应，已自动结束。请重试发送消息；如持续无响应，请检查该 Agent 所在电脑上的 Multica 是否正常运行。",
				agentName,
			))
		}
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	return changed
}
