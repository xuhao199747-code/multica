package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/redact"
)

const (
	ChatRoomInternalKindMemoryReview = "memory_review"
	ChatRoomInternalKindRoomSummary  = "room_summary"
	// ChatRoomInternalKindRoute is the legacy hidden route-task kind from
	// DAWE-78. DAWE-99 routes unmentioned messages over a lightweight runtime
	// request and never creates new rows of this kind; it stays recognized so
	// pre-upgrade queued rows stay hidden and are retired by the sweeper.
	ChatRoomInternalKindRoute = "route"

	// ChatRoomUserTaskPriority is the queue priority for human-facing room
	// turns (root / assignment / reply / summary). Hidden internal maintenance
	// tasks get ChatRoomInternalTaskPriority so claim ordering always drains
	// user work before background upkeep.
	ChatRoomUserTaskPriority int32 = 2
	// Route tasks sit above long-running maintenance but below visible user
	// replies, so an idle duty runtime prioritizes routing without preempting chat.
	ChatRoomRouteTaskPriority    int32 = 1
	ChatRoomInternalTaskPriority int32 = 0

	// DAWE-100 reserved execution lane for visible group-chat member replies.
	// Runtime-wide reserved concurrency is independent of the ordinary runtime
	// cap and the per-agent ordinary cap, so reserved capacity never steals
	// ordinary task fairness and ordinary work can never starve member replies.
	// Per-agent replies stay serialized (one active reply per member) via the
	// lane-scoped claim fence; hidden internal maintenance tasks stay on the
	// ordinary lane and cannot consume these slots.
	ChatRoomReplyLaneRuntimeSlots = 4
	ChatRoomReplyLaneAgentSlots   = 1
	// ChatRoomReplyLaneDaemonSlots mirrors the daemon's local reserved slot
	// pool for the room_reply lane (internal/daemon). Keep both in sync.
	ChatRoomReplyLaneDaemonSlots = 4
)

// RuntimeSupportsChatRoomReplyLane reports whether a runtime advertised the
// capability to claim room_reply lane tasks with reserved local slots.
// Runtimes without it (including 0.13.0) keep the legacy shared queue lane.
func RuntimeSupportsChatRoomReplyLane(metadata []byte) bool {
	if len(metadata) == 0 {
		return false
	}
	var m struct {
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal(metadata, &m); err != nil {
		return false
	}
	for _, capability := range m.Capabilities {
		if capability == protocol.DaemonCapabilityChatRoomReplyLaneV1 {
			return true
		}
	}
	return false
}

// IsInternalChatRoomKind reports whether a chat_room_task kind is a hidden
// internal maintenance task executed by the room leader's daemon runtime.
func IsInternalChatRoomKind(kind string) bool {
	return kind == ChatRoomInternalKindMemoryReview || kind == ChatRoomInternalKindRoomSummary || kind == ChatRoomInternalKindRoute
}

// IsInternalChatRoomAgentTask reports whether an agent task belongs to a
// hidden internal chat room task, based on the enqueue-time context marker.
func IsInternalChatRoomAgentTask(task db.AgentTaskQueue) bool {
	if len(task.Context) == 0 {
		return false
	}
	var ctx struct {
		InternalKind string `json:"internal_kind"`
	}
	if err := json.Unmarshal(task.Context, &ctx); err != nil {
		return false
	}
	return IsInternalChatRoomKind(ctx.InternalKind)
}

// EnqueueChatRoomTask creates the agent_task_queue row backing one group-chat
// assignment (a chat_room_task row) and links the two. Room tasks reuse the
// existing daemon task pipeline (claim / start / complete / fail) while keeping
// chat_session_id NULL so they never appear in or pollute a 1:1 chat.
func (s *TaskService) EnqueueChatRoomTask(
	ctx context.Context,
	room db.ChatRoom,
	roomTask db.ChatRoomTask,
	initiatorUserID pgtype.UUID,
) (db.AgentTaskQueue, error) {
	internal := IsInternalChatRoomKind(roomTask.Kind)
	prepared, err := s.PrepareChatTaskEnqueue(ctx, roomTask.OwnerAgentID, initiatorUserID)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	if !internal && s.agentIsDuty(ctx, roomTask.OwnerAgentID) {
		return db.AgentTaskQueue{}, ErrDutyAgentOrdinaryTask
	}
	if internal {
		// Hidden duty tasks never receive per-run MCP/connected-app overlays.
		prepared.runtimeOverlay.Overlay = nil
		prepared.runtimeOverlay.ConnectedApps = nil
	}
	if s.TxStarter == nil {
		return db.AgentTaskQueue{}, errors.New("chat room task enqueue: transaction starter is required")
	}
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("begin chat room task enqueue: %w", err)
	}
	defer tx.Rollback(ctx)
	qtx := s.Queries.WithTx(tx)

	agent, err := qtx.GetAgentForClaimUpdate(ctx, roomTask.OwnerAgentID)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("reload room agent: %w", err)
	}
	if agent.ArchivedAt.Valid {
		return db.AgentTaskQueue{}, ErrChatTaskAgentArchived
	}
	if !internal && s.agentIsDuty(ctx, agent.ID) {
		return db.AgentTaskQueue{}, ErrDutyAgentOrdinaryTask
	}
	if !agent.RuntimeID.Valid {
		return db.AgentTaskQueue{}, ErrChatTaskAgentNoRuntime
	}

	// DAWE-100 capability gate: only a runtime that advertises the reserved
	// room-reply lane gets visible member replies assigned to it. Old runtimes
	// (including 0.13.0) stay on the legacy shared lane and UI, exactly as
	// before this change.
	lane := protocol.TaskLaneDefault
	if !internal {
		if rt, rerr := qtx.GetAgentRuntime(ctx, agent.RuntimeID); rerr == nil && RuntimeSupportsChatRoomReplyLane(rt.Metadata) {
			lane = protocol.TaskLaneRoomReply
		}
	}

	taskContextMap := map[string]string{"chat_room_id": util.UUIDToString(room.ID)}
	if internal {
		taskContextMap["internal_kind"] = roomTask.Kind
	}
	taskContext, _ := json.Marshal(taskContextMap)
	priority := ChatRoomUserTaskPriority
	if internal {
		priority = ChatRoomInternalTaskPriority
		if roomTask.Kind == ChatRoomInternalKindRoute {
			priority = ChatRoomRouteTaskPriority
		}
	}
	task, err := qtx.CreateChatTask(ctx, db.CreateChatTaskParams{
		ID:                   dbid.NewV7(),
		AgentID:              roomTask.OwnerAgentID,
		RuntimeID:            agent.RuntimeID,
		Priority:             priority,
		ChatSessionID:        pgtype.UUID{},
		InitiatorUserID:      initiatorUserID,
		OriginatorUserID:     initiatorUserID,
		AccountableUserID:    prepared.accountableUser,
		ForceFreshSession:    pgtype.Bool{Bool: internal, Valid: true},
		RuntimeMcpOverlay:    prepared.runtimeOverlay.Overlay,
		RuntimeConnectedApps: prepared.runtimeOverlay.ConnectedApps,
		OriginatorSource:     prepared.attrSource,
		TriggerEvidenceKind:  prepared.attrEvidenceKind,
		TriggerEvidenceRefID: room.ID,
		Context:              taskContext,
	})
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("create chat room task: %w", err)
	}
	if lane != protocol.TaskLaneDefault {
		task, err = qtx.SetAgentTaskLane(ctx, db.SetAgentTaskLaneParams{ID: task.ID, Lane: lane})
		if err != nil {
			return db.AgentTaskQueue{}, fmt.Errorf("assign chat room task lane: %w", err)
		}
	}
	if _, err := qtx.SetChatRoomTaskAgentTask(ctx, roomTask.ID, task.ID); err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("link chat room task: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("commit chat room task enqueue: %w", err)
	}
	if internal {
		// Hidden internal maintenance tasks wake the runtime but never count
		// as a human delegation or emit user-visible task activity events.
		s.NotifyTaskEnqueued(ctx, task)
	} else {
		s.FinalizeChatTaskEnqueue(ctx, task)
	}
	return task, nil
}

// completeChatRoomTaskTx writes an agent's final output into the room and
// settles its chat_room_task inside the task-completion transaction. A no-op
// for non-room tasks. If the agent already published a result explicitly with
// `multica room result`, the room task is completed and this leaves it alone.
func (s *TaskService) completeChatRoomTaskTx(
	ctx context.Context,
	qtx *db.Queries,
	task db.AgentTaskQueue,
	result []byte,
	sessionID, workDir string,
) error {
	roomTask, err := qtx.GetChatRoomTaskByAgentTaskID(ctx, task.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load chat room task: %w", err)
	}
	internal := IsInternalChatRoomKind(roomTask.Kind)
	if !internal && (sessionID != "" || workDir != "") {
		var runtimeID pgtype.UUID
		if sessionID != "" {
			runtimeID = task.RuntimeID
		}
		if err := qtx.UpdateChatRoomMemberSession(ctx, roomTask.RoomID, roomTask.OwnerAgentID,
			pgtype.Text{String: sessionID, Valid: sessionID != ""},
			pgtype.Text{String: workDir, Valid: workDir != ""},
			runtimeID); err != nil {
			return fmt.Errorf("update room member session: %w", err)
		}
	}
	if roomTask.State == "completed" || roomTask.State == "cancelled" || roomTask.State == "failed" {
		return nil
	}
	if internal {
		// Internal task output is consumed by the handler (apply memory ops /
		// rolling summary) and never written as a room message.
		if _, err := qtx.UpdateChatRoomTaskState(ctx, roomTask.ID, "completed", pgtype.UUID{}, pgtype.UUID{}); err != nil {
			return fmt.Errorf("complete internal chat room task: %w", err)
		}
		slog.Info("internal chat room task completed",
			"room_id", util.UUIDToString(roomTask.RoomID),
			"room_task_id", util.UUIDToString(roomTask.ID),
			"agent_task_id", util.UUIDToString(task.ID),
			"kind", roomTask.Kind,
		)
		return nil
	}
	var payload protocol.TaskCompletedPayload
	_ = json.Unmarshal(result, &payload)
	body := strings.TrimSpace(redact.Text(util.DecodeEscapedAgentOutput(payload.Output)))
	var resultMessageID pgtype.UUID
	if body != "" {
		seq, err := qtx.NextChatRoomSequence(ctx, roomTask.RoomID)
		if err != nil {
			return fmt.Errorf("allocate room message sequence: %w", err)
		}
		msg, err := qtx.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID:               dbid.NewV7(),
			RoomID:           roomTask.RoomID,
			Sequence:         seq,
			SenderType:       "agent",
			SenderID:         task.AgentID,
			Content:          body,
			ReplyToMessageID: roomTask.ReplyToMessageID,
			TaskID:           task.ID,
			MessageKind:      "message",
		})
		if err != nil {
			return fmt.Errorf("write room result message: %w", err)
		}
		resultMessageID = msg.ID
	}
	if body != "" {
		// DAWE-99: only a visible member-agent reply updates the persisted
		// continuation target. A leader fallback records its source so the
		// next unmentioned message returns to the route layer instead of
		// continuing the fallback leader; reminder-fire replies never become
		// a continuation target either. This single UPDATE keeps agent/time/
		// source consistent across concurrent completions and restarts.
		source := chatRoomTaskCompletionContinuationSource(roomTask)
		if source != "" {
			if err := qtx.UpdateChatRoomLastVisibleReply(ctx, roomTask.RoomID, roomTask.OwnerAgentID, source, time.Now().UTC()); err != nil {
				return fmt.Errorf("update room last visible reply: %w", err)
			}
		}
	}
	if _, err := qtx.UpdateChatRoomTaskState(ctx, roomTask.ID, "completed", resultMessageID, pgtype.UUID{}); err != nil {
		return fmt.Errorf("complete chat room task: %w", err)
	}
	slog.Info("chat room task completed",
		"room_id", util.UUIDToString(roomTask.RoomID),
		"room_task_id", util.UUIDToString(roomTask.ID),
		"agent_task_id", util.UUIDToString(task.ID),
		"has_output", body != "",
	)
	return nil
}

// chatRoomTaskCompletionContinuationSource maps a completed visible room task
// to the continuation source persisted on the room. Empty skips the update.
func chatRoomTaskCompletionContinuationSource(roomTask db.ChatRoomTask) string {
	if len(roomTask.Metadata) == 0 {
		return "member_reply"
	}
	var meta struct {
		RouteMode   string `json:"route_mode"`
		RouteSource string `json:"route_source"`
	}
	if err := json.Unmarshal(roomTask.Metadata, &meta); err != nil {
		return "member_reply"
	}
	switch {
	case meta.RouteMode == "leader_fallback" || meta.RouteSource == "fallback":
		return "leader_fallback"
	case meta.RouteMode == "reminder" || meta.RouteSource == "reminder":
		return ""
	default:
		return "member_reply"
	}
}
