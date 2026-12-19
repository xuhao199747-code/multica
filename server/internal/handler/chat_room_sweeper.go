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
	// DefaultChatRoomRouteTaskTimeout bounds the hidden routing turn. Real
	// runtime routing can take ~11s+, so 30s leaves headroom; together with the
	// dedicated 2s route sweeper worst-case fallback is about 32s.
	DefaultChatRoomRouteTaskTimeout = 30 * time.Second
	// ChatRoomRouteSweepInterval is the dedicated short sweep cadence for
	// hidden route tasks. It is independent from the 30s visible-task sweeper
	// so the 30s deadline is enforced within about 32s.
	ChatRoomRouteSweepInterval = 2 * time.Second
	chatRoomSweepBatchSize     = 100
)

// SweepStaleChatRoomTasks fails queued/running room tasks whose last state
// change is older than timeout. It cancels the linked agent task, publishes a
// clear system notice for visible tasks, and refreshes the room list so the UI
// never keeps showing a permanently-running task.
func (h *Handler) SweepStaleChatRoomTasks(ctx context.Context, timeout time.Duration, limit int) int {
	return h.SweepStaleChatRoomTasksWithTimeouts(ctx, timeout, DefaultChatRoomInternalTaskTimeout, limit)
}

// SweepStaleChatRoomRouteTasks is the dedicated short-cadence backstop for
// hidden route tasks. A route task's deadline is measured from creation, not
// last update, so a late claim cannot reset the SLA clock. Any stale route is
// cancelled, failed and idempotently handed to the leader.
func (h *Handler) SweepStaleChatRoomRouteTasks(ctx context.Context, routeTimeout time.Duration, limit int) int {
	if routeTimeout <= 0 {
		routeTimeout = DefaultChatRoomRouteTaskTimeout
	}
	if limit <= 0 {
		limit = chatRoomSweepBatchSize
	}
	routeBefore := time.Now().Add(-routeTimeout)
	tasks, err := h.Queries.ListStaleChatRoomRouteTasks(ctx, routeBefore, limit)
	if err != nil {
		slog.Warn("chat room route sweeper: list stale routes failed", "error", err)
		return 0
	}
	changed := 0
	for _, rt := range tasks {
		if ctx.Err() != nil {
			break
		}
		room, rerr := h.Queries.GetChatRoom(ctx, rt.RoomID)
		if rerr != nil {
			slog.Warn("chat room route sweeper: load room failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", rerr)
			continue
		}
		if rt.AgentTaskID.Valid {
			if _, cerr := h.TaskService.CancelTaskWithReason(ctx, rt.AgentTaskID, "群聊路由判断超时，已交给队长处理。", "timeout"); cerr != nil && !errors.Is(cerr, pgx.ErrNoRows) {
				slog.Warn("chat room route sweeper: cancel agent task failed",
					"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", cerr)
			}
		}
		updated, ok, uerr := h.Queries.FailStaleChatRoomTask(ctx, rt.ID, routeBefore)
		if uerr != nil {
			slog.Warn("chat room route sweeper: fail stale route failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", uerr)
			continue
		}
		if !ok {
			continue
		}
		changed++
		slog.Info("chat room route sweeper: timed out route, falling back to leader",
			"room_id", uuidToString(room.ID), "room_task_id", uuidToString(updated.ID),
			"age", time.Since(updated.CreatedAt.Time).Round(time.Millisecond))
		if claimed, cerr := h.Queries.ClaimChatRoomTaskTerminal(ctx, updated.ID); cerr == nil && claimed {
			h.mergeRoomRouteTaskMetadata(ctx, updated, map[string]any{
				"route_source":          "duty_route",
				"route_fallback_reason": "timeout",
			})
			h.applyRoomRouteFallback(ctx, room, updated)
			h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID),
			})
		}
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
	staleBefore := now.Add(-timeout)
	internalBefore := now.Add(-internalTimeout)
	// Routing shares the short internal timeout when tests/deployments set a
	// tighter one, otherwise uses its own short default.
	routeTimeout := DefaultChatRoomRouteTaskTimeout
	if internalTimeout < routeTimeout {
		routeTimeout = internalTimeout
	}
	routeBefore := now.Add(-routeTimeout)
	tasks, err := h.Queries.ListStaleChatRoomTasks(ctx, internalBefore, routeBefore, staleBefore, limit)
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
		internal := service.IsInternalChatRoomKind(rt.Kind)
		cutoff := staleBefore
		cancelMessage := "这条回复长时间无响应，已自动结束，请重试。"
		if rt.Kind == service.ChatRoomInternalKindRoute {
			cutoff = routeBefore
			cancelMessage = "群聊路由判断超时，已交给队长处理。"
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
			// A timed-out routing decision must never leave the user without a
			// reply: fall back to the leader (idempotent per trigger message).
			if claimed, cerr := h.Queries.ClaimChatRoomTaskTerminal(ctx, updated.ID); cerr == nil && claimed {
				h.mergeRoomRouteTaskMetadata(ctx, updated, map[string]any{
					"route_source":          "duty_route",
					"route_fallback_reason": "timeout",
				})
				h.applyRoomRouteFallback(ctx, room, updated)
			}
			h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID),
			})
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
