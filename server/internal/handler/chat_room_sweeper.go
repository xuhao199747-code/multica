package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	// DefaultChatRoomTaskTimeout bounds how long a queued/running visible room
	// task may stay without any real activity (state change, progress callback,
	// or streamed agent message) before the server closes it. It is an idle
	// budget, not a cap on total run time: long tasks that keep reporting
	// progress are allowed to finish.
	DefaultChatRoomTaskTimeout = 15 * time.Minute
	// DefaultChatRoomTaskIdleWarningLead is how long before the idle timeout
	// the sweeper posts a visible heads-up in the room, so a user learns the
	// task is about to be stopped and can retry.
	DefaultChatRoomTaskIdleWarningLead = 3 * time.Minute
	// DefaultChatRoomInternalTaskTimeout bounds hidden memory_review /
	// room_summary tasks that have actually started. Real model runs
	// (especially concurrent ones) can take around two minutes, so 5 minutes
	// leaves room for normal completion while still releasing a truly stuck
	// runtime.
	DefaultChatRoomInternalTaskTimeout = 5 * time.Minute
	// DefaultChatRoomInternalQueueTimeout bounds hidden maintenance tasks that
	// are queued/dispatched/waiting_local_directory but have never started
	// (started_at IS NULL). Past this short upper bound they are silently
	// deferred so they stop holding a serialization slot before any user work.
	DefaultChatRoomInternalQueueTimeout = 60 * time.Second
	chatRoomInternalQueueTimeoutEnv     = "MULTICA_CHAT_ROOM_INTERNAL_QUEUE_TIMEOUT"
	chatRoomTaskIdleWarningLeadEnv      = "MULTICA_CHAT_ROOM_TASK_IDLE_WARNING"
	// ChatRoomReplyOfflineQueuedGrace bounds how long a queued room_reply task
	// may wait after its target runtime goes offline before the sweeper fails
	// it with a visible notice. The sweeper runs every ~30s, so the effective
	// recovery window is grace + one sweep tick.
	ChatRoomReplyOfflineQueuedGrace = 30 * time.Second
	chatRoomSweepBatchSize          = 100
)

func chatRoomInternalQueueTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(chatRoomInternalQueueTimeoutEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return DefaultChatRoomInternalQueueTimeout
}

func chatRoomTaskIdleWarningLead(timeout time.Duration) time.Duration {
	lead := DefaultChatRoomTaskIdleWarningLead
	if raw := strings.TrimSpace(os.Getenv(chatRoomTaskIdleWarningLeadEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			lead = d
		}
	}
	if lead >= timeout {
		lead = timeout / 3
	}
	if lead < 0 {
		lead = 0
	}
	return lead
}

func formatChatRoomDuration(d time.Duration) string {
	if d < time.Minute {
		secs := int(d.Round(time.Second) / time.Second)
		if secs < 1 {
			secs = 1
		}
		return fmt.Sprintf("%d 秒", secs)
	}
	mins := int(d / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf("%d 分钟", mins)
}

// chatRoomTaskIdleWarned reports whether the current no-activity episode was
// already announced to the room. A later progress update moves LastActivityAt
// past the warning timestamp, allowing a fresh warning if the task stalls
// again.
func chatRoomTaskIdleWarned(metadata []byte, lastActivity time.Time) bool {
	if len(metadata) == 0 {
		return false
	}
	var meta struct {
		IdleWarningAt string `json:"idle_warning_at"`
	}
	if err := json.Unmarshal(metadata, &meta); err != nil || meta.IdleWarningAt == "" {
		return false
	}
	warnedAt, err := time.Parse(time.RFC3339Nano, meta.IdleWarningAt)
	if err != nil {
		return false
	}
	return !warnedAt.Before(lastActivity)
}

// SweepStaleChatRoomTasks fails queued/running room tasks whose last real
// activity is older than timeout. It cancels the linked agent task, publishes a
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
		// DAWE-108: an offline primary with a conditional standby hands the
		// same message to that standby before showing a dead-end notice.
		if len(h.triggerRoomTaskFallbacks(ctx, room, updated, "runtime_offline")) > 0 {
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
	changed := 0
	// Step 1: silently defer hidden maintenance tasks that have never started
	// and waited past the short queue bound. They are not failures, emit no
	// room message, and stay invisible so the quiet scheduler can rebuild them.
	queueTimeout := chatRoomInternalQueueTimeout()
	staleUnstarted, uerr := h.Queries.ListStaleUnstartedInternalChatRoomTasks(ctx, now.Add(-queueTimeout), limit)
	if uerr != nil {
		slog.Warn("chat room sweeper: list stale unstarted internal tasks failed", "error", uerr)
	} else {
		for _, rt := range staleUnstarted {
			if ctx.Err() != nil {
				break
			}
			if h.deferChatRoomInternalTask(ctx, rt, "queue_timeout") {
				changed++
			}
		}
	}
	staleBefore := now.Add(-timeout)
	internalBefore := now.Add(-internalTimeout)
	// Legacy hidden route rows (pre-DAWE-99) use the same internal cutoff and
	// are retired silently; new routing never creates them.
	routeBefore := internalBefore
	// DAWE-100: fail queued room_reply tasks whose target runtime has gone
	// offline, with a short grace, before the 15m visible-task timeout.
	changed += h.sweepOfflineQueuedRoomReplyTasks(ctx, now, limit)
	// Visible tasks are listed once they enter the warning window, then either
	// warned or failed depending on their real last-activity age. A task that
	// keeps producing progress never crosses the final cutoff.
	warningLead := chatRoomTaskIdleWarningLead(timeout)
	visibleListBefore := staleBefore
	if warningLead > 0 {
		visibleListBefore = now.Add(-(timeout - warningLead))
	}
	tasks, err := h.Queries.ListStaleChatRoomTasks(ctx, internalBefore, routeBefore, visibleListBefore, limit)
	if err != nil {
		slog.Warn("chat room sweeper: list stale tasks failed", "error", err)
		return changed
	}
	for _, candidate := range tasks {
		if ctx.Err() != nil {
			break
		}
		rt := candidate.ChatRoomTask
		room, err := h.Queries.GetChatRoom(ctx, rt.RoomID)
		if err != nil {
			slog.Warn("chat room sweeper: load room failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", err)
			continue
		}
		internal := service.IsInternalChatRoomKind(rt.Kind)
		cutoff := staleBefore
		cancelMessage := "群聊任务超时，已自动结束。"
		timeoutReason := ""
		notice := ""
		if rt.Kind == service.ChatRoomInternalKindRoute {
			// Legacy hidden route task: never dispatch or fall back from here.
			cutoff = routeBefore
			cancelMessage = "群聊旧版路由任务已下线，已自动结束。"
		} else if internal {
			cutoff = internalBefore
			cancelMessage = "群聊后台整理任务超时，已自动结束。"
		} else {
			idleFor := now.Sub(candidate.LastActivityAt)
			if idleFor < timeout {
				h.warnIdleChatRoomTask(ctx, room, rt, candidate.LastActivityAt, idleFor, timeout, now)
				continue
			}
			timeoutReason, notice = h.chatRoomTaskTimeoutNotice(ctx, rt, timeout)
			cancelMessage = notice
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
			"room_id", uuidToString(updated.RoomID),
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
		if meta, merr := json.Marshal(map[string]string{
			"timeout_reason": timeoutReason,
			"timeout_at":     now.UTC().Format(time.RFC3339),
		}); merr == nil {
			_ = h.Queries.UpdateChatRoomTaskMetadata(ctx, updated.ID, meta)
		}
		if h.fallbackReminderTask(ctx, room, updated) {
			continue
		}
		// DAWE-108: a timed-out primary hands the same trigger message to its
		// standby instead of only asking the user to retry.
		if len(h.triggerRoomTaskFallbacks(ctx, room, updated, "timeout")) > 0 {
			continue
		}
		// DAWE-101/107: notice wording reflects the REAL timeout reason
		// (queue/not-started/offline/idle) instead of always claiming the task
		// was unresponsive.
		h.postRoomSystemMessage(ctx, room, notice)
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	return changed
}

func (h *Handler) warnIdleChatRoomTask(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask, lastActivity time.Time, idleFor, timeout time.Duration, now time.Time) {
	if chatRoomTaskIdleWarned(rt.Metadata, lastActivity) {
		return
	}
	agentName := "该 Agent"
	if agent, aerr := h.Queries.GetAgent(ctx, rt.OwnerAgentID); aerr == nil && agent.Name != "" {
		agentName = agent.Name
	}
	remaining := timeout - idleFor
	if remaining < 0 {
		remaining = 0
	}
	h.postRoomSystemMessage(ctx, room, fmt.Sprintf(
		"%s 的任务已运行 %s，最近 %s没有新的进度输出。若接下来 %s仍无进展，将自动结束；可重新发送消息重试。",
		agentName,
		formatChatRoomDuration(now.Sub(rt.CreatedAt.Time)),
		formatChatRoomDuration(idleFor),
		formatChatRoomDuration(remaining),
	))
	if meta, err := json.Marshal(map[string]string{
		"idle_warning_at": now.UTC().Format(time.RFC3339Nano),
	}); err == nil {
		if uerr := h.Queries.UpdateChatRoomTaskMetadata(ctx, rt.ID, meta); uerr != nil {
			slog.Warn("chat room sweeper: record idle warning failed",
				"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", uerr)
		}
	}
	slog.Info("chat room sweeper: warned idle room task",
		"room_id", uuidToString(rt.RoomID),
		"room_task_id", uuidToString(rt.ID),
		"idle", idleFor.Round(time.Second),
		"timeout", timeout.Round(time.Second),
	)
}

// chatRoomTaskTimeoutNotice classifies why a visible room task is being closed
// and words the user-facing notice to match the real cause. It never claims a
// task that was still producing progress is "unresponsive", and it only points
// at the local Multica app when the runtime itself is actually offline.
func (h *Handler) chatRoomTaskTimeoutNotice(ctx context.Context, rt db.ChatRoomTask, timeout time.Duration) (string, string) {
	agentName := "该 Agent"
	if agent, aerr := h.Queries.GetAgent(ctx, rt.OwnerAgentID); aerr == nil && agent.Name != "" {
		agentName = agent.Name
	}
	reason := "idle_timeout"
	if !rt.AgentTaskID.Valid {
		reason = "queue_timeout"
	} else if agentTask, err := h.Queries.GetAgentTask(ctx, rt.AgentTaskID); err != nil {
		reason = "queue_timeout"
	} else {
		switch agentTask.Status {
		case "queued":
			reason = "queue_timeout"
		case "dispatched", "waiting_local_directory":
			reason = "not_started_timeout"
		case "running":
			if h.chatRoomRuntimeOffline(ctx, agentTask.RuntimeID) {
				reason = "runtime_offline"
			}
		}
	}
	switch reason {
	case "queue_timeout":
		return reason, fmt.Sprintf("%s 的任务排队等待执行超时，已自动取消。可以重试发送消息。", agentName)
	case "not_started_timeout":
		return reason, fmt.Sprintf("%s 的任务已分配但未开始执行，等待超时已自动结束。可以重试发送消息。", agentName)
	case "runtime_offline":
		return reason, fmt.Sprintf("%s 所在的运行环境已离线，任务无法继续，已自动结束。请确认电脑上的 Multica 恢复在线后，重试发送消息。", agentName)
	default:
		return reason, fmt.Sprintf("%s 的任务连续 %s没有新的进度更新，已自动超时结束。可以重试发送消息。", agentName, formatChatRoomDuration(timeout))
	}
}

func (h *Handler) chatRoomRuntimeOffline(ctx context.Context, runtimeID pgtype.UUID) bool {
	if !runtimeID.Valid {
		return false
	}
	runtimeRow, err := h.Queries.GetAgentRuntime(ctx, runtimeID)
	if err != nil {
		return false
	}
	if runtimeRow.Status == "offline" {
		return true
	}
	if !runtimeRow.LastSeenAt.Valid {
		return true
	}
	staleAfter := time.Duration(service.RuntimeHeartbeatStaleSeconds * float64(time.Second))
	return time.Since(runtimeRow.LastSeenAt.Time) > staleAfter
}
