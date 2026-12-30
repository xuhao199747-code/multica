package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// ChatRoomRunContext is the per-run group-chat context injected into the daemon
// claim payload (and rendered by BuildPrompt into the room prompt section).
type ChatRoomRunContext struct {
	RoomID                 string                `json:"room_id"`
	AgentID                string                `json:"agent_id,omitempty"`
	AgentName              string                `json:"agent_name,omitempty"`
	AgentDescription       string                `json:"agent_description,omitempty"`
	Title                  string                `json:"title"`
	Instructions           string                `json:"instructions,omitempty"`
	Role                   string                `json:"role"`
	IsLeader               bool                  `json:"is_leader"`
	RoomTaskID             string                `json:"room_task_id"`
	RootTaskID             string                `json:"root_task_id"`
	TaskKind               string                `json:"task_kind"`
	InternalKind           string                `json:"internal_kind,omitempty"`
	Instruction            string                `json:"instruction"`
	ExpectedResult         string                `json:"expected_result,omitempty"`
	TriggerMessage         *ChatRoomMessageView  `json:"trigger_message,omitempty"`
	ReplyToMessage         *ChatRoomMessageView  `json:"reply_to_message,omitempty"`
	Members                []ChatRoomMemberView  `json:"members"`
	Messages               []ChatRoomMessageView `json:"messages"`
	OmittedCount           int                   `json:"omitted_count,omitempty"`
	Memories               []string              `json:"memories"`
	MemoryCount            int                   `json:"memory_count"`
	MemoryLimit            int                   `json:"memory_limit"`
	Summary                string                `json:"summary,omitempty"`
	SummaryThroughSequence int64                 `json:"summary_through_sequence,omitempty"`
	ParallelAgents         []string              `json:"parallel_agents,omitempty"`
	RoomLeadAgentID        string                `json:"room_lead_agent_id"`
	AssignmentCount        int32                 `json:"assignment_count"`
	ReplyCount             int32                 `json:"reply_count"`
}

type ChatRoomMemberView struct {
	AgentID     string `json:"agent_id"`
	Name        string `json:"name"`
	Role        string `json:"role"`
	Description string `json:"description,omitempty"`
}

type ChatRoomMessageView struct {
	ID               string               `json:"id"`
	Sequence         int64                `json:"sequence"`
	SenderType       string               `json:"sender_type"`
	SenderID         string               `json:"sender_id,omitempty"`
	SenderName       string               `json:"sender_name,omitempty"`
	Content          string               `json:"content"`
	ReplyToMessageID string               `json:"reply_to_message_id,omitempty"`
	MessageKind      string               `json:"message_kind,omitempty"`
	Attachments      []ChatAttachmentMeta `json:"attachments,omitempty"`
	CreatedAt        string               `json:"created_at"`
}

// chatRoomAttachmentMetaMap loads attachment metadata for room messages in one
// query so the daemon claim and room history can expose the same download
// handles 1:1 chat tasks carry.
func (h *Handler) chatRoomAttachmentMetaMap(ctx context.Context, workspaceID string, messageIDs []pgtype.UUID) map[string][]ChatAttachmentMeta {
	if len(messageIDs) == 0 {
		return nil
	}
	rows, err := h.Queries.ListAttachmentsByChatRoomMessageIDs(ctx, parseUUID(workspaceID), messageIDs)
	if err != nil {
		slog.Error("chat room: load message attachments failed", "error", err)
		return nil
	}
	out := make(map[string][]ChatAttachmentMeta, len(messageIDs))
	for _, row := range rows {
		mid := uuidToString(row.MessageID)
		out[mid] = append(out[mid], ChatAttachmentMeta{
			ID:          uuidToString(row.ID),
			Filename:    row.Filename,
			ContentType: row.ContentType,
		})
	}
	return out
}

func chatRoomMessageView(ctx context.Context, h *Handler, m db.ChatRoomMessage) ChatRoomMessageView {
	v := ChatRoomMessageView{
		ID:               uuidToString(m.ID),
		Sequence:         m.Sequence,
		SenderType:       m.SenderType,
		SenderID:         uuidToString(m.SenderID),
		Content:          m.Content,
		ReplyToMessageID: uuidToString(m.ReplyToMessageID),
		MessageKind:      m.MessageKind,
		CreatedAt:        timestampToString(m.CreatedAt),
	}
	if m.SenderID.Valid {
		if agent, err := h.Queries.GetAgent(ctx, m.SenderID); err == nil {
			v.SenderName = agent.Name
		}
	}
	return v
}

// ---- Room task creation / enqueue ----

func (h *Handler) createAndEnqueueRoomRootTask(
	ctx context.Context,
	room db.ChatRoom,
	ownerAgentID pgtype.UUID,
	ownerRole, instruction, expected string,
	triggerMessageID, memberID pgtype.UUID,
	fromAll bool,
	metadata []byte,
) (db.ChatRoomTask, error) {
	requestedByID := memberID
	rt, err := h.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           room.ID,
		OwnerAgentID:     ownerAgentID,
		Kind:             "root",
		State:            "queued",
		Instruction:      instruction,
		ExpectedResult:   expected,
		TriggerMessageID: triggerMessageID,
		RequestedByType:  "member",
		RequestedByID:    requestedByID,
		Metadata:         metadata,
	})
	if err != nil {
		return db.ChatRoomTask{}, err
	}
	return h.enqueueRoomTask(ctx, room, rt)
}

// errRoomReplyTargetOffline marks a visible room reply whose target runtime
// advertises chat-room-reply-lane-v1 but is currently offline. The check lives
// in enqueueRoomTask so every enqueue path (user routing, leader @mentions,
// AgentRoomAssign/Reply, reassign, approvals) gets the same guard.
var errRoomReplyTargetOffline = errors.New("room reply target runtime is offline")

// roomEnqueueFailureLabel formats a failed target for the visible system
// notice. Offline reply-lane targets get the explicit reason; other failures
// keep the member name (the caller's notice already says delivery failed).
func roomEnqueueFailureLabel(name string, err error) string {
	if errors.Is(err, errRoomReplyTargetOffline) {
		return fmt.Sprintf("%s（离线）", name)
	}
	return name
}

// postRoomEnqueueFailures writes ONE visible system notice for one or more
// failed room-task targets and refreshes the room list. Callers aggregate
// labels before calling so multi-target sends never duplicate the notice.
func (h *Handler) postRoomEnqueueFailures(ctx context.Context, room db.ChatRoom, labels []string) {
	if len(labels) == 0 {
		return
	}
	h.postRoomSystemMessage(ctx, room, fmt.Sprintf("这条消息暂时没能交给：%s。请稍后再试或 @ 其他成员。", strings.Join(labels, "、")))
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
}

func (h *Handler) enqueueRoomTask(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) (db.ChatRoomTask, error) {
	if rt.State == "cancelled" || rt.State == "paused" {
		return rt, fmt.Errorf("room task is %s", rt.State)
	}
	if !service.IsInternalChatRoomKind(rt.Kind) {
		// Every visible work path (routing, reminders, leader mentions, agent
		// assignments/replies) yields unstarted hidden maintenance first so it
		// can never occupy the queue/slot ahead of user-facing work.
		h.deferChatRoomInternalTasksForUserActivity(ctx, room)
		// DAWE-100 review fix: central offline guard for the reserved reply
		// lane. Legacy runtimes (no lane capability) keep their old queue +
		// wait-reason path. A new-lane reply must never be enqueued against an
		// offline runtime where it would sit queued and show an endless
		// "正在输入…".
		if runtime, rerr := h.roomMemberRuntime(ctx, rt.OwnerAgentID); rerr == nil &&
			service.RuntimeSupportsChatRoomReplyLane(runtime.Metadata) && runtime.Status != "online" {
			updated, uerr := h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
			h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID),
			})
			if uerr == nil {
				return updated, errRoomReplyTargetOffline
			}
			return rt, errRoomReplyTargetOffline
		}
	}
	task, err := h.TaskService.EnqueueChatRoomTask(ctx, room, rt, room.CreatorID)
	if err != nil {
		updated, uerr := h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
		if uerr == nil {
			return updated, err
		}
		return rt, err
	}
	if !service.IsInternalChatRoomKind(rt.Kind) {
		h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	updated, gerr := h.Queries.GetChatRoomTask(ctx, rt.ID)
	if gerr != nil {
		rt.AgentTaskID = task.ID
		rt.State = "queued"
		return rt, nil
	}
	return updated, nil
}

// ---- Guardrail approval cards ----

func (h *Handler) createChatRoomApproval(
	ctx context.Context,
	room db.ChatRoom,
	taskID pgtype.UUID,
	kind, summary string,
	payload map[string]any,
) (db.ChatRoomApproval, error) {
	raw, _ := json.Marshal(payload)
	approval, err := h.Queries.CreateChatRoomApproval(ctx, db.CreateChatRoomApprovalParams{
		ID: dbid.NewV7(), RoomID: room.ID, TaskID: taskID, Kind: kind, Summary: summary, Payload: raw,
	})
	if err != nil {
		return db.ChatRoomApproval{}, err
	}
	seq, err := h.Queries.NextChatRoomSequence(ctx, room.ID)
	if err != nil {
		return approval, err
	}
	meta, _ := json.Marshal(map[string]any{
		"approval_id": uuidToString(approval.ID),
		"kind":        kind,
		"status":      "pending",
	})
	msg, err := h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID:          dbid.NewV7(),
		RoomID:      room.ID,
		Sequence:    seq,
		SenderType:  "system",
		Content:     summary,
		TaskID:      taskID,
		MessageKind: "approval",
		Metadata:    meta,
	})
	if err == nil {
		_ = h.Queries.SetChatRoomApprovalMessage(ctx, approval.ID, msg.ID)
		approval.MessageID = msg.ID
	}
	h.publishChatRoom(protocol.EventChatRoomNotification, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id":     uuidToString(room.ID),
		"kind":        "approval",
		"approval_id": uuidToString(approval.ID),
		"message_id":  uuidToString(approval.MessageID),
		"title":       room.Title,
		"summary":     summary,
	})
	h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
	})
	return approval, nil
}

func (h *Handler) createPausedRoomTask(
	ctx context.Context,
	room db.ChatRoom,
	actorTask db.ChatRoomTask,
	targetAgentID pgtype.UUID,
	kind, instruction, expected, reason string,
	approvalKind string,
) (db.ChatRoomApproval, error) {
	paused, err := h.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           room.ID,
		RootTaskID:       actorTask.RootTaskID,
		ParentTaskID:     actorTask.ID,
		OwnerAgentID:     targetAgentID,
		Kind:             kind,
		State:            "paused",
		Instruction:      instruction,
		ExpectedResult:   expected,
		TriggerMessageID: actorTask.TriggerMessageID,
		ReplyToMessageID: actorTask.ReplyToMessageID,
		RequestedByType:  "agent",
		RequestedByID:    actorTask.OwnerAgentID,
	})
	if err != nil {
		return db.ChatRoomApproval{}, err
	}
	if _, err := h.Queries.UpdateChatRoomTaskPaused(ctx, paused.ID, reason); err != nil {
		return db.ChatRoomApproval{}, err
	}
	targetName := uuidToString(targetAgentID)
	if agent, aerr := h.Queries.GetAgent(ctx, targetAgentID); aerr == nil {
		targetName = agent.Name
	}
	summary := fmt.Sprintf("需要大王确认：%s（目标：%s）。回复或点击卡片批准/拒绝。", reason, targetName)
	return h.createChatRoomApproval(ctx, room, paused.ID, approvalKind, summary, map[string]any{
		"paused_task_id":  uuidToString(paused.ID),
		"target_agent_id": uuidToString(targetAgentID),
		"reason":          reason,
		"instruction":     instruction,
	})
}

func (h *Handler) checkAssignGuardrails(ctx context.Context, room db.ChatRoom, root db.ChatRoomTask, targetAgentID pgtype.UUID) (string, bool) {
	if root.AssignmentCount >= chatRoomMaxAssignments {
		return fmt.Sprintf("本轮自动派发次数已达上限（%d 次）", chatRoomMaxAssignments), true
	}
	agentActive, err := h.Queries.CountChatRoomAgentActiveTasks(ctx, room.ID, targetAgentID)
	if err == nil && agentActive >= chatRoomMaxPerAgentTasks {
		return "这位成员正在回复中", true
	}
	active, err := h.Queries.CountChatRoomActiveTasks(ctx, room.ID)
	if err == nil && active >= chatRoomMaxConcurrentTasks {
		return fmt.Sprintf("本群同时回复的成员已达上限（%d 个）", chatRoomMaxConcurrentTasks), true
	}
	return "", false
}

// ---- Completion orchestration (handler side, called after task terminal) ----

// chatRoomAfterTaskTerminal handles room tasks after the daemon reports a
// terminal state. It posts failures as system notices and triggers the
// lead-handoff/notification logic for completed work.
func (h *Handler) chatRoomAfterTaskTerminal(ctx context.Context, agentTaskID pgtype.UUID, status string) {
	rt, err := h.Queries.GetChatRoomTaskByAgentTaskID(ctx, agentTaskID)
	if err != nil {
		return // not a room task
	}
	room, err := h.Queries.GetChatRoom(ctx, rt.RoomID)
	if err != nil {
		return
	}
	if service.IsInternalChatRoomKind(rt.Kind) {
		h.chatRoomAfterInternalTaskTerminal(ctx, room, rt, status, agentTaskID)
		return
	}
	switch status {
	case "failed":
		if rt.State == "running" || rt.State == "queued" {
			if updated, uerr := h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{}); uerr == nil {
				rt = updated
			}
		}
		if h.fallbackReminderTask(ctx, room, rt) {
			return
		}
		// DAWE-108: a failed primary hands the same trigger message to its
		// standby before showing the generic retry notice.
		if len(h.triggerRoomTaskFallbacks(ctx, room, rt, "failed")) > 0 {
			return
		}
		seq, serr := h.Queries.NextChatRoomSequence(ctx, room.ID)
		if serr == nil {
			msg, merr := h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
				ID: dbid.NewV7(), RoomID: room.ID, Sequence: seq, SenderType: "system",
				Content: "刚才那条回复没成功，等会儿再试试。", TaskID: agentTaskID, MessageKind: "system",
			})
			if merr == nil {
				h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
					"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
				})
			}
		}
	case "completed":
		// The final room message was written inside the completion
		// transaction. Publish it now so the room UI swaps the live task
		// timeline for the persisted reply immediately instead of waiting for
		// its next messages poll.
		if fresh, ferr := h.Queries.GetChatRoomTask(ctx, rt.ID); ferr == nil {
			if fresh.ResultMessageID.Valid {
				if msg, merr := h.Queries.GetChatRoomMessage(ctx, fresh.ResultMessageID); merr == nil {
					h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
						"room_id": uuidToString(room.ID),
						"message": chatRoomMessageToResponse(msg),
					})
				}
			}
			h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID),
			})
			// DAWE-127: evaluate this member's context threshold BEFORE the
			// completion orchestration below can enqueue new visible tasks for
			// this turn. The pending continuation itself is only applied after
			// orchestration, once the room is idle.
			h.maybeContinueChatRoomMemberSession(ctx, room, rt)
			// DAWE-108: promote a standby only when the primary explicitly asks
			// for help, otherwise release the standby for this turn.
			h.handleRoomTaskCompletionFallback(ctx, room, fresh)
			// DAWE-78: a leader reply that @mentions members pulls them in
			// naturally on the server (also works on legacy 0.13.0 runtimes
			// without the room CLI).
			h.chatRoomDispatchLeaderMentions(ctx, room, fresh)
		}
		h.chatRoomOrchestrateCompletedTask(ctx, room, rt)
		h.applyPendingChatRoomContinuations(ctx, room.ID)
	}
}

func (h *Handler) chatRoomOrchestrateCompletedTask(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) {
	// Atomically claim the single post-completion orchestration for this task.
	claimed, err := h.Queries.ClaimChatRoomTaskNotification(ctx, rt.ID)
	if err != nil || !claimed {
		return
	}
	fresh, err := h.Queries.GetChatRoomTask(ctx, rt.ID)
	if err != nil {
		return
	}
	isLead := uuidToString(fresh.OwnerAgentID) == uuidToString(room.LeadAgentID)
	// One room-wide check for every completion path (including opening / @all,
	// where the leader and members are separate root tasks): only the last
	// active visible task in the room emits the final human notification.
	otherVisibleActive := false
	if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 100); terr == nil {
		for _, t := range tasks {
			if t.ID == fresh.ID || service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if t.State == "queued" || t.State == "running" {
				otherVisibleActive = true
				break
			}
		}
	}
	publishListChanged := func() {
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	publishFinalNotification := func() {
		h.publishChatRoom(protocol.EventChatRoomNotification, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id":    uuidToString(room.ID),
			"kind":       "final_summary",
			"message_id": uuidToString(fresh.ResultMessageID),
			"title":      room.Title,
		})
	}
	// 成员回复就是普通群消息：不再固定为队长生成「汇总」任务或“请给最终汇总”
	// 提示词。多条成员回复并行时，只在最后一条也结束后给大王发一次完成通知。
	if !isLead {
		if !otherVisibleActive {
			publishFinalNotification()
		}
		publishListChanged()
		return
	}
	isFinalKind := fresh.Kind == "summary" || fresh.Kind == "root" || fresh.Kind == "reassign"
	if isFinalKind && !otherVisibleActive {
		// Final answer of this round: notify the human only here.
		publishFinalNotification()
		publishListChanged()
		// Hidden maintenance is intentionally not enqueued here: the periodic
		// scheduler creates it only after the room stays quiet so consecutive
		// chat turns are debounced and user messages never wait behind it.
		return
	}
	// A lead-owned follow-up (e.g. replying to a member) or an answer that
	// still has sibling replies in flight stays inside the room and does not
	// page the human yet.
	publishListChanged()
}

// ---- Task control (human) ----

func (h *Handler) ListChatRoomTasks(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	tasks, err := h.Queries.ListVisibleChatRoomTasks(r.Context(), room.ID, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list room tasks")
		return
	}
	lanes := h.chatRoomTaskLaneMap(r.Context(), tasks)
	out := make([]ChatRoomTaskResponse, 0, len(tasks))
	for _, t := range tasks {
		item := chatRoomTaskToResponse(t)
		item.Lane = lanes[uuidToString(t.AgentTaskID)]
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

func (h *Handler) StopChatRoomTask(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	taskID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "taskId"), "task id")
	if !ok {
		return
	}
	rt, err := h.Queries.GetChatRoomTask(r.Context(), taskID)
	if err != nil || rt.RoomID != room.ID {
		writeError(w, http.StatusNotFound, "room task not found")
		return
	}
	h.stopRoomTask(r.Context(), room, rt, "已停止这条回复。")
	resp, _ := h.buildChatRoomResponse(r.Context(), room, true)
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) closeRoomApprovalsForTaskTree(ctx context.Context, roomID, taskID pgtype.UUID, action string) {
	if err := h.Queries.ResolveChatRoomApprovalsByTask(ctx, roomID, taskID, "rejected"); err != nil {
		slog.Warn("chat room: resolve approvals failed", "room_id", uuidToString(roomID), "task_id", uuidToString(taskID), "action", action, "error", err)
	}
	if err := h.Queries.CancelPausedChatRoomTasksByTree(ctx, roomID, taskID); err != nil {
		slog.Warn("chat room: cancel paused descendant tasks failed", "room_id", uuidToString(roomID), "task_id", uuidToString(taskID), "action", action, "error", err)
	}
}

func (h *Handler) postRoomSystemMessage(ctx context.Context, room db.ChatRoom, content string) {
	seq, err := h.Queries.NextChatRoomSequence(ctx, room.ID)
	if err != nil {
		return
	}
	msg, err := h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID: dbid.NewV7(), RoomID: room.ID, Sequence: seq, SenderType: "system",
		Content: content, MessageKind: "system",
	})
	if err == nil {
		h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
		})
	}
}

func (h *Handler) stopRoomTaskWithoutNotice(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) {
	h.closeRoomApprovalsForTaskTree(ctx, room.ID, rt.ID, "stop")
	if rt.AgentTaskID.Valid {
		if _, err := h.TaskService.CancelTask(ctx, rt.AgentTaskID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("chat room: cancel agent task failed", "task_id", uuidToString(rt.AgentTaskID), "error", err)
		}
	}
	_, _ = h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "cancelled", pgtype.UUID{}, pgtype.UUID{})
}

func (h *Handler) stopRoomTask(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask, notice string) {
	h.stopRoomTaskWithoutNotice(ctx, room, rt)
	h.postRoomSystemMessage(ctx, room, notice)
}

func (h *Handler) StopAllChatRoomTasks(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	tasks, err := h.Queries.ListChatRoomTasks(r.Context(), room.ID, 200)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list room tasks")
		return
	}
	stopped := 0
	for _, t := range tasks {
		if t.State != "queued" && t.State != "running" && t.State != "paused" {
			continue
		}
		h.stopRoomTaskWithoutNotice(r.Context(), room, t)
		if service.IsInternalChatRoomKind(t.Kind) {
			// Hidden maintenance is stopped too, but never counted in the
			// user-facing "stopped N" total.
			continue
		}
		stopped++
	}
	if stopped > 0 {
		// One summary notice per stop-all action, never one per stopped task.
		h.postRoomSystemMessage(r.Context(), room, "已停止本轮所有进行中的回复。")
	}
	resp, _ := h.buildChatRoomResponse(r.Context(), room, true)
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped, "room": resp})
}

type reassignChatRoomTaskRequest struct {
	AgentID string `json:"agent_id"`
}

func (h *Handler) ReassignChatRoomTask(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	taskID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "taskId"), "task id")
	if !ok {
		return
	}
	rt, err := h.Queries.GetChatRoomTask(r.Context(), taskID)
	if err != nil || rt.RoomID != room.ID {
		writeError(w, http.StatusNotFound, "room task not found")
		return
	}
	var req reassignChatRoomTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	targetID, ok := parseUUIDOrBadRequest(w, req.AgentID, "agent_id")
	if !ok {
		return
	}
	if _, err := h.Queries.GetChatRoomMember(r.Context(), room.ID, targetID); err != nil {
		writeError(w, http.StatusBadRequest, "target agent is not a room member")
		return
	}
	h.closeRoomApprovalsForTaskTree(r.Context(), room.ID, rt.ID, "reassign")
	if rt.AgentTaskID.Valid {
		_, _ = h.TaskService.CancelTask(r.Context(), rt.AgentTaskID)
	}
	_, _ = h.Queries.UpdateChatRoomTaskState(r.Context(), rt.ID, "cancelled", pgtype.UUID{}, pgtype.UUID{})
	newTask, err := h.Queries.CreateChatRoomTask(r.Context(), db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           room.ID,
		RootTaskID:       rt.RootTaskID,
		ParentTaskID:     rt.ParentTaskID,
		OwnerAgentID:     targetID,
		Kind:             "reassign",
		State:            "queued",
		Instruction:      rt.Instruction,
		ExpectedResult:   rt.ExpectedResult,
		TriggerMessageID: rt.TriggerMessageID,
		ReplyToMessageID: rt.ReplyToMessageID,
		RequestedByType:  "member",
		RequestedByID:    parseUUID(userID),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create reassigned task")
		return
	}
	enqueued, err := h.enqueueRoomTask(r.Context(), room, newTask)
	if err != nil {
		name := "该成员"
		if agent, aerr := h.Queries.GetAgent(r.Context(), targetID); aerr == nil && agent.Name != "" {
			name = agent.Name
		}
		h.postRoomEnqueueFailures(r.Context(), room, []string{roomEnqueueFailureLabel(name, err)})
		writeError(w, http.StatusConflict, "failed to enqueue reassigned task: "+err.Error())
		return
	}
	seq, _ := h.Queries.NextChatRoomSequence(r.Context(), room.ID)
	if seq > 0 {
		msg, merr := h.Queries.CreateChatRoomMessage(r.Context(), db.CreateChatRoomMessageParams{
			ID: dbid.NewV7(), RoomID: room.ID, Sequence: seq, SenderType: "system",
			Content: "已改由另一位成员接着回复。", MessageKind: "system",
		})
		if merr == nil {
			h.publishChatRoom(protocol.EventChatRoomMessage, workspaceID, userID, uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
			})
		}
	}
	writeJSON(w, http.StatusCreated, chatRoomTaskToResponse(enqueued))
}

// ---- Approvals (human) ----

func (h *Handler) ListChatRoomApprovals(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	approvals, err := h.Queries.ListChatRoomApprovals(r.Context(), room.ID, r.URL.Query().Get("pending") == "true")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list approvals")
		return
	}
	out := make([]ChatRoomApprovalResponse, 0, len(approvals))
	for _, a := range approvals {
		out = append(out, chatRoomApprovalToResponse(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": out})
}

func (h *Handler) ApproveChatRoomApproval(w http.ResponseWriter, r *http.Request) {
	h.resolveChatRoomApproval(w, r, "approved")
}

func (h *Handler) RejectChatRoomApproval(w http.ResponseWriter, r *http.Request) {
	h.resolveChatRoomApproval(w, r, "rejected")
}

func (h *Handler) resolveChatRoomApproval(w http.ResponseWriter, r *http.Request, status string) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	approvalID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "approvalId"), "approval id")
	if !ok {
		return
	}
	if status == "approved" {
		if pending, perr := h.Queries.GetChatRoomApproval(r.Context(), approvalID, room.ID); perr == nil && pending.Status == "pending" {
			if pending.Kind == "assign" || pending.Kind == "reply" || pending.Kind == "reassign" {
				if pending.TaskID.Valid {
					if rt, rerr := h.Queries.GetChatRoomTask(r.Context(), pending.TaskID); rerr != nil || rt.State != "paused" {
						writeError(w, http.StatusConflict, "approval task is no longer pending")
						return
					}
				}
			}
		}
	}
	approval, err := h.Queries.ResolveChatRoomApproval(r.Context(), approvalID, room.ID, status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "pending approval not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to resolve approval")
		return
	}
	if status == "approved" {
		switch approval.Kind {
		case "assign", "reply", "reassign":
			if approval.TaskID.Valid {
				if rt, rerr := h.Queries.GetChatRoomTask(r.Context(), approval.TaskID); rerr == nil && rt.State == "paused" {
					if rt.Kind == "assignment" || rt.Kind == "reply" {
						if rt.ParentTaskID.Valid {
							parent, perr := h.Queries.GetChatRoomTask(r.Context(), rt.ParentTaskID)
							if perr == nil {
								rootID := parent.RootTaskID
								if rt.Kind == "assignment" {
									_, _ = h.Queries.IncrementChatRoomTaskAssignments(r.Context(), rootID)
								} else {
									_, _ = h.Queries.IncrementChatRoomTaskReplies(r.Context(), rootID)
								}
							}
						}
					}
					if _, uerr := h.Queries.UpdateChatRoomTaskState(r.Context(), rt.ID, "queued", pgtype.UUID{}, pgtype.UUID{}); uerr == nil {
						rt.State = "queued"
						if _, eerr := h.enqueueRoomTask(r.Context(), room, rt); eerr != nil {
							slog.Warn("chat room: enqueue approved task failed", "room_id", uuidToString(room.ID), "error", eerr)
							name := "该成员"
							if agent, aerr := h.Queries.GetAgent(r.Context(), rt.OwnerAgentID); aerr == nil && agent.Name != "" {
								name = agent.Name
							}
							h.postRoomEnqueueFailures(r.Context(), room, []string{roomEnqueueFailureLabel(name, eerr)})
						}
					}
				}
			}
		case "remember":
			var payload struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(approval.Payload, &payload)
			text := strings.TrimSpace(payload.Text)
			if len([]rune(text)) > chatRoomMaxMemoryChars {
				text = string([]rune(text)[:chatRoomMaxMemoryChars])
			}
			if text != "" {
				_, _ = h.Queries.CreateChatRoomMemory(r.Context(), db.CreateChatRoomMemoryParams{
					ID: dbid.NewV7(), RoomID: room.ID, Text: text, Origin: "manual", Protected: true,
				})
			}
		}
	} else if approval.TaskID.Valid {
		if rt, rerr := h.Queries.GetChatRoomTask(r.Context(), approval.TaskID); rerr == nil && rt.State == "paused" {
			_, _ = h.Queries.UpdateChatRoomTaskState(r.Context(), rt.ID, "cancelled", pgtype.UUID{}, pgtype.UUID{})
		}
	}
	seq, _ := h.Queries.NextChatRoomSequence(r.Context(), room.ID)
	if seq > 0 {
		content := "大王已批准：" + approval.Summary
		if status == "rejected" {
			content = "大王已拒绝：" + approval.Summary
		}
		msg, merr := h.Queries.CreateChatRoomMessage(r.Context(), db.CreateChatRoomMessageParams{
			ID: dbid.NewV7(), RoomID: room.ID, Sequence: seq, SenderType: "system",
			Content: content, MessageKind: "system",
			Metadata: chatRoomJSONBytes(map[string]any{"approval_id": uuidToString(approval.ID), "status": status}),
		})
		if merr == nil {
			h.publishChatRoom(protocol.EventChatRoomMessage, workspaceID, userID, uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
			})
		}
	}
	writeJSON(w, http.StatusOK, chatRoomApprovalToResponse(approval))
}

func chatRoomJSONBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// ---- Claim context population ----

func (h *Handler) populateChatRoomClaim(ctx context.Context, task *db.AgentTaskQueue, roomTask db.ChatRoomTask, resp *AgentTaskResponse, runtimeID, runtimeWorkspaceID string, runtimeMetadata []byte) *claimBuildFailure {
	room, err := h.Queries.GetChatRoom(ctx, roomTask.RoomID)
	if err != nil {
		return &claimBuildFailure{outcome: "error_chat_room", status: http.StatusInternalServerError, message: "failed to load chat room"}
	}
	resp.WorkspaceID = uuidToString(room.WorkspaceID)
	if failure := h.rejectClaimOnWorkspaceMismatch(ctx, task, resp.WorkspaceID, runtimeID, runtimeWorkspaceID, false); failure != nil {
		return failure
	}
	resp.ThreadName = room.Title
	if service.IsInternalChatRoomKind(roomTask.Kind) {
		if !runtimeSupportsChatRoomInternal(runtimeMetadata) || !runtimeSupportsChatRoomDuty(runtimeMetadata) {
			// A stale hidden task created before capability gating should be
			// discarded rather than handed to an old daemon that cannot render it.
			_, _ = h.Queries.UpdateChatRoomTaskState(ctx, roomTask.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
			return h.failClaimedTaskBeforeLaunch(
				ctx, task,
				"当前运行时暂不支持群聊后台整理任务，已跳过。",
				taskfailure.ReasonEnvironmentPrepareFailed,
				"chat_room_internal_unsupported", http.StatusConflict,
				"chat room internal task unsupported by runtime",
			)
		}
		// Hidden maintenance task: lightweight context only. It must not resume
		// or overwrite the leader's room session, advance its read cursor, or
		// inject project/worktree context.
		resp.ChatRoom = &ChatRoomRunContext{
			RoomID:          uuidToString(room.ID),
			Title:           room.Title,
			Instructions:    "",
			Role:            "leader",
			IsLeader:        true,
			RoomTaskID:      uuidToString(roomTask.ID),
			RootTaskID:      uuidToString(roomTask.RootTaskID),
			TaskKind:        roomTask.Kind,
			InternalKind:    roomTask.Kind,
			Instruction:     roomTask.Instruction,
			ExpectedResult:  roomTask.ExpectedResult,
			MemoryLimit:     chatRoomMaxMemories,
			RoomLeadAgentID: uuidToString(room.LeadAgentID),
			Members:         []ChatRoomMemberView{},
			Messages:        []ChatRoomMessageView{},
			Memories:        []string{},
		}
		_, _ = h.Queries.UpdateChatRoomTaskState(ctx, roomTask.ID, "running", pgtype.UUID{}, task.ID)
		return nil
	}
	member, err := h.Queries.GetChatRoomMember(ctx, room.ID, task.AgentID)
	if err != nil {
		return &claimBuildFailure{outcome: "error_chat_room_member", status: http.StatusInternalServerError, message: "failed to load chat room member"}
	}
	if member.SessionID.Valid && member.RuntimeID.Valid && member.RuntimeID == task.RuntimeID {
		resp.PriorSessionID = member.SessionID.String
	}
	if member.WorkDir.Valid {
		resp.PriorWorkDir = member.WorkDir.String
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return &claimBuildFailure{outcome: "error_chat_room_members", status: http.StatusInternalServerError, message: "failed to load chat room members"}
	}
	ctxRoom := &ChatRoomRunContext{
		RoomID:          uuidToString(room.ID),
		Title:           room.Title,
		Instructions:    room.Instructions,
		Role:            member.Role,
		IsLeader:        uuidToString(task.AgentID) == uuidToString(room.LeadAgentID),
		RoomTaskID:      uuidToString(roomTask.ID),
		RootTaskID:      uuidToString(roomTask.RootTaskID),
		TaskKind:        roomTask.Kind,
		Instruction:     roomTask.Instruction,
		ExpectedResult:  roomTask.ExpectedResult,
		MemoryLimit:     chatRoomMaxMemories,
		RoomLeadAgentID: uuidToString(room.LeadAgentID),
		AssignmentCount: roomTask.AssignmentCount,
		ReplyCount:      roomTask.ReplyCount,
		Memories:        []string{},
		Members:         []ChatRoomMemberView{},
		Messages:        []ChatRoomMessageView{},
	}
	memberNames := map[string]string{}
	for _, m := range members {
		agentID := uuidToString(m.AgentID)
		name := agentID
		description := ""
		if agent, aerr := h.Queries.GetAgent(ctx, m.AgentID); aerr == nil {
			name = agent.Name
			description = truncateRoomRunes(strings.TrimSpace(agent.Description), 160)
		}
		memberNames[agentID] = name
		ctxRoom.Members = append(ctxRoom.Members, ChatRoomMemberView{
			AgentID: agentID, Name: name, Role: m.Role, Description: description,
		})
		if agentID == uuidToString(task.AgentID) {
			ctxRoom.AgentID = agentID
			ctxRoom.AgentName = name
			ctxRoom.AgentDescription = description
		}
	}
	if ctxRoom.AgentID == "" {
		ctxRoom.AgentID = uuidToString(task.AgentID)
	}
	if ctxRoom.AgentName == "" {
		ctxRoom.AgentName = memberNames[ctxRoom.AgentID]
	}
	// Trigger and reply-to quoted messages.
	if roomTask.TriggerMessageID.Valid {
		if msg, merr := h.Queries.GetChatRoomMessage(ctx, roomTask.TriggerMessageID); merr == nil {
			v := chatRoomMessageView(ctx, h, msg)
			ctxRoom.TriggerMessage = &v
		}
	}
	if roomTask.ReplyToMessageID.Valid {
		if msg, merr := h.Queries.GetChatRoomMessage(ctx, roomTask.ReplyToMessageID); merr == nil {
			v := chatRoomMessageView(ctx, h, msg)
			ctxRoom.ReplyToMessage = &v
		}
	}
	// Memories + rolling summary (loaded before messages so summarized history
	// is replaced by the summary instead of being re-sent verbatim). Only
	// essential memories plus topic-relevant searchable memories are injected
	// into this member's context; the full list stays available to management
	// and background review.
	memories, memoriesErr := h.Queries.ListChatRoomMemories(ctx, room.ID)
	if memoriesErr == nil {
		ctxRoom.MemoryCount = len(memories)
	}
	var summaryThrough int64
	if summary, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil && strings.TrimSpace(summary.Content) != "" {
		ctxRoom.Summary = summary.Content
		ctxRoom.SummaryThroughSequence = summary.ThroughSequence
		summaryThrough = summary.ThroughSequence
	}
	// Incremental messages after max(member cursor, summary coverage), bounded
	// to the latest 80 unsummarized messages.
	cursor := member.LastReadSequence
	through := room.NextSequence
	const maxMessages = 80
	start := cursor
	if summaryThrough > start {
		start = summaryThrough
	}
	omittedFrom := start
	if through-start > maxMessages {
		start = through - maxMessages
		ctxRoom.OmittedCount = int(start - omittedFrom)
	}
	msgs, err := h.Queries.ListChatRoomMessagesAfter(ctx, room.ID, start, maxMessages)
	if err != nil {
		return &claimBuildFailure{outcome: "error_chat_room_messages", status: http.StatusInternalServerError, message: "failed to load chat room messages"}
	}
	for _, m := range msgs {
		v := chatRoomMessageView(ctx, h, m)
		if m.SenderType == "agent" && m.SenderID.Valid {
			if name, ok := memberNames[uuidToString(m.SenderID)]; ok {
				v.SenderName = name
			}
		}
		ctxRoom.Messages = append(ctxRoom.Messages, v)
	}
	if memoriesErr == nil {
		contextParts := []string{roomTask.Instruction}
		if ctxRoom.TriggerMessage != nil {
			contextParts = append(contextParts, ctxRoom.TriggerMessage.Content)
		}
		if ctxRoom.ReplyToMessage != nil {
			contextParts = append(contextParts, ctxRoom.ReplyToMessage.Content)
		}
		recentStart := len(ctxRoom.Messages) - 6
		if recentStart < 0 {
			recentStart = 0
		}
		for _, m := range ctxRoom.Messages[recentStart:] {
			if m.SenderType != "system" {
				contextParts = append(contextParts, m.Content)
			}
		}
		selected := selectChatRoomMemoriesForPrompt(memories, strings.Join(contextParts, "\n"))
		for _, m := range selected {
			ctxRoom.Memories = append(ctxRoom.Memories, m.Text)
		}
	}
	// Total character budget across memories + rolling summary + recent
	// messages. Memories and the summary keep their fixed shares; messages fill
	// what remains, newest first. Dropped messages fold into OmittedCount so
	// the room prompt's `multica room history --before-sequence N` hint points
	// at the earliest kept message.
	ctxRoom.Memories = capChatRoomMemories(ctxRoom.Memories, chatRoomMemoryCharBudget)
	ctxRoom.Summary = capChatRoomSummary(ctxRoom.Summary, chatRoomSummaryCharBudget)
	messageBudget := chatRoomContextCharBudget - chatRoomMemoriesChars(ctxRoom.Memories) - chatRoomChars(ctxRoom.Summary)
	if messageBudget < 0 {
		messageBudget = 0
	}
	if kept, dropped := fitChatRoomMessagesToBudget(ctxRoom.Messages, messageBudget); dropped > 0 {
		ctxRoom.Messages = kept
		if len(kept) > 0 {
			// Sequence positions strictly between omittedFrom and the earliest
			// kept message are omitted (same counting as the 80-message window).
			ctxRoom.OmittedCount = int(kept[0].Sequence - 1 - omittedFrom)
		} else {
			ctxRoom.OmittedCount = int(through - omittedFrom)
		}
	}
	// Attach Download ids/filenames to trigger, quoted reply, and history rows
	// in one batch so the agent can fetch room attachments like 1:1 chat files.
	var attachmentMessageIDs []pgtype.UUID
	if ctxRoom.TriggerMessage != nil {
		if id, err := util.ParseUUID(ctxRoom.TriggerMessage.ID); err == nil {
			attachmentMessageIDs = append(attachmentMessageIDs, id)
		}
	}
	if ctxRoom.ReplyToMessage != nil {
		if id, err := util.ParseUUID(ctxRoom.ReplyToMessage.ID); err == nil {
			attachmentMessageIDs = append(attachmentMessageIDs, id)
		}
	}
	for i := range ctxRoom.Messages {
		if id, err := util.ParseUUID(ctxRoom.Messages[i].ID); err == nil {
			attachmentMessageIDs = append(attachmentMessageIDs, id)
		}
	}
	attsByMessage := h.chatRoomAttachmentMetaMap(ctx, uuidToString(room.WorkspaceID), attachmentMessageIDs)
	if ctxRoom.TriggerMessage != nil {
		ctxRoom.TriggerMessage.Attachments = attsByMessage[ctxRoom.TriggerMessage.ID]
	}
	if ctxRoom.ReplyToMessage != nil {
		ctxRoom.ReplyToMessage.Attachments = attsByMessage[ctxRoom.ReplyToMessage.ID]
	}
	for i := range ctxRoom.Messages {
		ctxRoom.Messages[i].Attachments = attsByMessage[ctxRoom.Messages[i].ID]
	}
	_ = h.Queries.UpdateChatRoomMemberCursor(ctx, room.ID, task.AgentID, through)
	// Parallel active agents (other than this one).
	if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 50); terr == nil {
		for _, t := range tasks {
			if t.ID == roomTask.ID || t.OwnerAgentID == task.AgentID {
				continue
			}
			if t.AgentTaskID.Valid {
				if active, aerr := h.Queries.GetAgentTask(ctx, t.AgentTaskID); aerr == nil && (active.Status == "running" || active.Status == "dispatched" || active.Status == "queued") {
					if name, ok := memberNames[uuidToString(t.OwnerAgentID)]; ok {
						ctxRoom.ParallelAgents = append(ctxRoom.ParallelAgents, name)
					}
				}
			}
		}
	}
	if runtimeSupportsChatRoom(runtimeMetadata) {
		resp.ChatRoom = ctxRoom
	} else {
		// Compatibility path for older daemons (e.g. 0.13.0 / 0.14.2 or a
		// pre-restart process that ignores chat_room): deliver a self-contained
		// room prompt through the chat fields the old daemon already renders.
		// The server still writes the final output back into the room.
		resp.ChatRoom = nil
		resp.ChatSessionID = uuidToString(room.ID)
		resp.ChatMessage = buildLegacyChatRoomPrompt(room, ctxRoom, roomTask)
	}

	// Project context inheritance (same as 1:1 web chat).
	projectCtx, projectErr := h.resolveClaimProjectContext(ctx, room.ProjectID, room.WorkspaceID)
	if projectErr != nil {
		slog.Error("room claim: load project context failed", "room_id", uuidToString(room.ID), "error", projectErr)
		return &claimBuildFailure{outcome: "error_project_context", status: http.StatusInternalServerError, message: "failed to load project context"}
	}
	projectCtx.applyTo(resp)

	// Legacy runtimes (e.g. 0.13.0) lack localDirectoryLockExempt, so an
	// in_place local_directory on a group-chat claim would park the reply
	// behind whatever long task holds the path mutex. Degrade visibly for
	// these runtimes only: drop local_directory from this claim's resources
	// (working dir falls back to the runtime env workdir), keep repos/issue
	// tasks/new runtimes untouched, and record the degradation in task
	// context for diagnosis. The legacy prompt path above is unaffected.
	if !runtimeSupportsChatRoom(runtimeMetadata) && !service.RuntimeSupportsChatRoomReplyLane(runtimeMetadata) {
		h.stripLegacyChatRoomLocalDirectoryClaim(ctx, task.ID, resp)
	}

	// Mark the room task running.
	_, _ = h.Queries.UpdateChatRoomTaskState(ctx, roomTask.ID, "running", pgtype.UUID{}, task.ID)
	h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
	return nil
}

// stripLegacyChatRoomLocalDirectoryClaim removes local_directory resources
// from one legacy-runtime group-chat claim so the old daemon cannot queue on
// the in_place path mutex it has no exemption for. Records the degradation on
// the agent task context. Returns true when a resource was stripped.
func (h *Handler) stripLegacyChatRoomLocalDirectoryClaim(ctx context.Context, taskID pgtype.UUID, resp *AgentTaskResponse) bool {
	if len(resp.ProjectResources) == 0 {
		return false
	}
	removed := false
	kept := make([]ProjectResourceData, 0, len(resp.ProjectResources))
	for _, res := range resp.ProjectResources {
		if res.ResourceType == "local_directory" {
			removed = true
			continue
		}
		kept = append(kept, res)
	}
	if !removed {
		return false
	}
	resp.ProjectResources = kept
	// No user-directory working context on the degraded path.
	resp.PriorWorkDir = ""
	patch, _ := json.Marshal(map[string]any{
		"local_directory_stripped": "legacy_runtime_chat",
	})
	if err := h.Queries.MergeAgentTaskContext(ctx, taskID, patch); err != nil {
		slog.Warn("chat room claim: record legacy local_directory degradation failed",
			"task_id", uuidToString(taskID), "error", err)
	}
	slog.Info("chat room claim: stripped local_directory for legacy runtime group-chat task",
		"task_id", uuidToString(taskID))
	return true
}

// ---- AI memory review & rolling summary ----

const chatRoomMemoryReviewPrompt = `You maintain the shared long-term memory of a group chat room for a team of agents and one human owner.
Read the room title/instructions, the JSON room messages, and the current memory list, then return ONLY a JSON object with operations:
{"add":[{"text":"..."}],"update":[{"id":"...","text":"..."}],"forget":[{"id":"..."}]}

What to remember (durable, reusable facts that will still be true next week):
- the room/team's goal, project background, product domain, and what the project is about;
- roles and responsibilities of the owner, members, and agents (who owns what);
- stable preferences of the owner/members (language, tone, working habits) and long-term working agreements;
- product rules, scope/architecture rules, and business/technical constraints that were explicitly confirmed as the final long-term direction;
- stable environment/project facts (tech stack, deployment constraints, key domain terms).

What NOT to remember (never store any of these):
- rejected or superseded proposals, rollbacks, "go back to the original implementation", and options that were merely discussed, tentative, or not confirmed;
- discussion process, temporary opinions, half-finished conclusions, "we are just talking about it";
- task progress, "started work", implementation status, code/typecheck/build/test/CI pass or fail, release/merge/deploy status;
- meeting process, greetings, thanks, one-off details, links or ephemeral log lines;
- third-person judgmental log tone such as "The owner rejected ..." — memory is not a work log or decision log.

Rules:
- A conversation that ends with an explicit confirmed decision, rule, role, or project fact DOES contain something durable: record the durable fact itself, not the process of discussing it.
- Do not return empty just to be cautious. Return {"add":[],"update":[],"forget":[]} ONLY when the window truly contains no durable fact (pure greetings, noise, status reports, or unresolved discussion). If a durable project fact, role, preference, or confirmed rule is present, add or update it.
- One fact per memory, short declarative sentence, never an instruction or command.
- Prefer updating/merging an existing automatic memory over adding a near-duplicate; if the same topic changed, update or forget the old automatic memory so contradictory entries never coexist.
- Only memories with "origin": "automatic" and "protected": false may be updated or forgotten.
- NEVER update or forget memories with "origin": "manual" or "protected": true (human-authored/edited). Those human memories are authoritative; if an automatic memory duplicates one, forget the automatic memory instead of adding another.
- Layers are assigned deterministically by the server: human/manual memories are "essential", automatic memories are "searchable". Do not try to change layers.
- Discussion details and temporary progress belong to the room history/rolling summary, never to long-term memory.
Return strict JSON only; no markdown fences.`

type chatRoomMemoryOps struct {
	Add []struct {
		Text string `json:"text"`
	} `json:"add"`
	Update []struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"update"`
	Forget []struct {
		ID string `json:"id"`
	} `json:"forget"`
}

func parseChatRoomMemoryOps(raw string) (chatRoomMemoryOps, error) {
	var ops chatRoomMemoryOps
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)
	start := strings.Index(trimmed, "{")
	end := strings.LastIndex(trimmed, "}")
	if start >= 0 && end > start {
		trimmed = trimmed[start : end+1]
	}
	err := json.Unmarshal([]byte(trimmed), &ops)
	return ops, err
}

// ---- Memory text normalization, near-duplicate detection and ephemeral guard ----

var chatRoomMemoryEphemeralPatterns = []*regexp.Regexp{
	// Plan rejection / rollback / refactor decisions are discussion history.
	regexp.MustCompile(`否决|退回.{0,6}(原实现|原版|原方案|旧实现|旧版)|回退到原实现|回滚到原实现|推翻.{0,12}(方案|实现|设计)|放弃.{0,12}(方案|实现|设计)`),
	// Ongoing discussion / temporary opinions.
	regexp.MustCompile(`(只是|只是还在|还在|仍在|正在|目前|刚刚).{0,8}(讨论|商量|评估|权衡|看方案)|讨论中|讨论过程|初步意见|临时意见|还在聊`),
	// Task progress, implementation/release status and verification results.
	regexp.MustCompile(`开工|开始吧|开始做|开始实现|开始开发|已开始|正在实现|正在开发|正在处理|已完成|已做完|已上线|已发布|已合并|已提交|已修复|已部署|进行中|任务进度|当前进度|实现状态|代码已ok|代码通过|类型检查|type\s*check|typecheck|(编译|构建|测试|单测|ci|lint|检查).{0,8}(通过|失败|跑通|报了|报错|绿了|红了)|跑通了|绿了`),
	// Meeting process.
	regexp.MustCompile(`会议中|会议过程|会上决定|讨论会上|开着会`),
}

// chatRoomMemoryTextLooksEphemeral is a conservative server-side backstop for
// automatic add/update operations. It catches obvious event/discussion/task
// progress logs even if the model ignores the prompt. Human manual/protected
// memories never pass through this filter.
func chatRoomMemoryTextLooksEphemeral(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return true
	}
	for _, re := range chatRoomMemoryEphemeralPatterns {
		if re.MatchString(lower) {
			return true
		}
	}
	return false
}

func normalizeChatRoomMemoryText(text string) string {
	var b strings.Builder
	lastSpace := true
	for _, r := range text {
		if r == 0x3000 {
			r = ' '
		} else if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		r = unicode.ToLower(r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
			continue
		}
		// Punctuation/whitespace separates tokens (important for English
		// words) but collapses to one space and never leads/trails.
		if !lastSpace && b.Len() > 0 {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func chatRoomMemoryTokens(normalized string) map[string]struct{} {
	tokens := map[string]struct{}{}
	runes := []rune(normalized)
	for i := 0; i < len(runes); {
		r := runes[i]
		if r <= 127 && unicode.IsLetter(r) || r <= 127 && unicode.IsDigit(r) {
			j := i
			for j < len(runes) && runes[j] <= 127 && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j])) {
				j++
			}
			if j-i >= 2 {
				tokens["a:"+string(runes[i:j])] = struct{}{}
			}
			i = j
			continue
		}
		if r > 127 && unicode.IsLetter(r) {
			j := i
			for j < len(runes) && runes[j] > 127 && unicode.IsLetter(runes[j]) {
				j++
			}
			if j-i >= 2 {
				for k := i; k+1 < j; k++ {
					tokens["h:"+string(runes[k:k+2])] = struct{}{}
				}
			} else {
				tokens["s:"+string(runes[i:j])] = struct{}{}
			}
			i = j
			continue
		}
		i++
	}
	return tokens
}

// chatRoomMemoryTextsNear reports whether two memory texts describe the same
// fact closely enough to merge. It normalizes full/half width, case and
// punctuation, then compares character-bigram/word-token Dice similarity.
// The 0.75 threshold merges near-identical phrasings while keeping distinct
// facts that merely share a subject prefix separate.
func chatRoomMemoryTextsNear(a, b string) bool {
	na, nb := normalizeChatRoomMemoryText(a), normalizeChatRoomMemoryText(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb || strings.ReplaceAll(na, " ", "") == strings.ReplaceAll(nb, " ", "") {
		return true
	}
	ta, tb := chatRoomMemoryTokens(na), chatRoomMemoryTokens(nb)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	inter := 0
	for tok := range ta {
		if _, ok := tb[tok]; ok {
			inter++
		}
	}
	// Dice >= 0.75 in integer form.
	return 2*inter*100 >= 75*(len(ta)+len(tb))
}

func chatRoomMemoryIsHuman(m db.ChatRoomMemory) bool {
	return m.Origin == "manual" || m.Protected
}

func chatRoomMemoryTextMoreComplete(candidate, current string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(candidate)) > utf8.RuneCountInString(strings.TrimSpace(current))
}

// applyChatRoomMemoryOps applies review operations while honoring the manual
// protection invariant: manual/protected rows can never be updated or deleted
// by the automatic pass. It also enforces near-duplicate merging and removes
// redundant automatic memories that duplicate a human-owned memory.
func (h *Handler) applyChatRoomMemoryOps(ctx context.Context, roomID pgtype.UUID, ops chatRoomMemoryOps) (added, updated, forgotten int, err error) {
	memories, lerr := h.Queries.ListChatRoomMemories(ctx, roomID)
	if lerr != nil {
		return 0, 0, 0, lerr
	}
	live := make([]db.ChatRoomMemory, 0, len(memories))
	byID := map[string]int{}
	for _, m := range memories {
		byID[uuidToString(m.ID)] = len(live)
		live = append(live, m)
	}
	removeLive := func(id string) {
		idx, ok := byID[id]
		if !ok {
			return
		}
		live[idx].ID = pgtype.UUID{} // tombstone; filtered below
		delete(byID, id)
	}
	activeMemories := func() []db.ChatRoomMemory {
		out := make([]db.ChatRoomMemory, 0, len(live))
		for _, m := range live {
			if m.ID.Valid {
				out = append(out, m)
			}
		}
		return out
	}

	for _, op := range ops.Update {
		m, ok := findChatRoomMemoryByID(live, op.ID)
		if !ok || m.Protected || m.Origin != "automatic" {
			continue
		}
		text := strings.TrimSpace(op.Text)
		if text == "" || utf8.RuneCountInString(text) > chatRoomMaxMemoryChars || chatRoomMemoryTextLooksEphemeral(text) {
			continue
		}
		// Never shift an automatic memory into a duplicate of a human memory.
		nearHuman := false
		for _, other := range activeMemories() {
			if uuidToString(other.ID) == op.ID {
				continue
			}
			if chatRoomMemoryIsHuman(other) && chatRoomMemoryTextsNear(text, other.Text) {
				nearHuman = true
				break
			}
		}
		if nearHuman {
			continue
		}
		updatedRow, uerr := h.Queries.UpdateChatRoomMemoryAutomatic(ctx, m.ID, roomID, text)
		if uerr != nil {
			continue
		}
		idx := byID[op.ID]
		live[idx] = updatedRow
		updated++
	}
	for _, op := range ops.Forget {
		idx, ok := byID[op.ID]
		if !ok {
			continue
		}
		m := live[idx]
		if m.Protected || m.Origin != "automatic" {
			continue
		}
		if derr := h.Queries.DeleteChatRoomMemoryAutomatic(ctx, m.ID, roomID); derr == nil {
			forgotten++
			removeLive(op.ID)
		}
	}
	for _, op := range ops.Add {
		text := strings.TrimSpace(op.Text)
		if text == "" || utf8.RuneCountInString(text) > chatRoomMaxMemoryChars || chatRoomMemoryTextLooksEphemeral(text) {
			continue
		}
		nearHuman := false
		var nearAuto *db.ChatRoomMemory
		for _, m := range activeMemories() {
			if !chatRoomMemoryTextsNear(text, m.Text) {
				continue
			}
			if chatRoomMemoryIsHuman(m) {
				nearHuman = true
				break
			}
			if m.Origin == "automatic" && nearAuto == nil {
				copy := m
				nearAuto = &copy
			}
		}
		if nearHuman {
			continue
		}
		if nearAuto != nil {
			// Merge into the existing automatic memory instead of adding a
			// second near-duplicate. Keep the more complete text; if they are
			// comparable, the stored row stays authoritative.
			if chatRoomMemoryTextMoreComplete(text, nearAuto.Text) {
				if updatedRow, uerr := h.Queries.UpdateChatRoomMemoryAutomatic(ctx, nearAuto.ID, roomID, text); uerr == nil {
					idx := byID[uuidToString(nearAuto.ID)]
					live[idx] = updatedRow
					updated++
				}
			}
			continue
		}
		if len(activeMemories()) >= chatRoomMaxMemories {
			continue
		}
		created, cerr := h.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
			ID: dbid.NewV7(), RoomID: roomID, Text: text, Origin: "automatic", Protected: false,
			Layer: chatRoomMemoryLayerSearchable,
		})
		if cerr == nil {
			added++
			byID[uuidToString(created.ID)] = len(live)
			live = append(live, created)
		}
	}
	// Write the near-duplicate cleanup back to storage: remove automatic rows
	// duplicating a human memory, then collapse automatic near-duplicate
	// clusters into one canonical row (most complete, then newest).
	dedupUpdated, dedupForgotten, derr := h.dedupeChatRoomMemories(ctx, roomID)
	if derr != nil {
		return added, updated, forgotten, derr
	}
	updated += dedupUpdated
	forgotten += dedupForgotten
	// Reclassify enforces manual/protected essential + automatic searchable.
	if _, layerChanged, rerr := h.reclassifyChatRoomMemoryLayers(ctx, roomID); rerr == nil {
		updated += layerChanged
	}
	return added, updated, forgotten, nil
}

func findChatRoomMemoryByID(live []db.ChatRoomMemory, id string) (db.ChatRoomMemory, bool) {
	for _, m := range live {
		if m.ID.Valid && uuidToString(m.ID) == id {
			return m, true
		}
	}
	return db.ChatRoomMemory{}, false
}

func chatRoomMemoryNewer(a, b db.ChatRoomMemory) bool {
	at := memorySortTime(a.UpdatedAt, a.CreatedAt)
	bt := memorySortTime(b.UpdatedAt, b.CreatedAt)
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return uuidToString(a.ID) > uuidToString(b.ID)
}

func (h *Handler) dedupeChatRoomMemories(ctx context.Context, roomID pgtype.UUID) (updated, forgotten int, err error) {
	memories, lerr := h.Queries.ListChatRoomMemories(ctx, roomID)
	if lerr != nil {
		return 0, 0, lerr
	}
	humans := make([]db.ChatRoomMemory, 0, len(memories))
	autos := make([]db.ChatRoomMemory, 0, len(memories))
	for _, m := range memories {
		if chatRoomMemoryIsHuman(m) {
			humans = append(humans, m)
			continue
		}
		if m.Origin == "automatic" {
			autos = append(autos, m)
		}
	}
	kept := make([]db.ChatRoomMemory, 0, len(autos))
	for _, m := range autos {
		nearHuman := false
		for _, hmem := range humans {
			if chatRoomMemoryTextsNear(m.Text, hmem.Text) {
				nearHuman = true
				break
			}
		}
		if nearHuman {
			if derr := h.Queries.DeleteChatRoomMemoryAutomatic(ctx, m.ID, roomID); derr == nil {
				forgotten++
			}
			continue
		}
		merged := false
		for i := range kept {
			if !chatRoomMemoryTextsNear(m.Text, kept[i].Text) {
				continue
			}
			// Keep one canonical row. Prefer the more complete text; on equal
			// length prefer the newer row. Either way the losing row is deleted.
			keepCurrent := chatRoomMemoryTextMoreComplete(m.Text, kept[i].Text) ||
				(!chatRoomMemoryTextMoreComplete(kept[i].Text, m.Text) && chatRoomMemoryNewer(m, kept[i]))
			if keepCurrent {
				if updatedRow, uerr := h.Queries.UpdateChatRoomMemoryAutomatic(ctx, kept[i].ID, roomID, m.Text); uerr == nil {
					kept[i] = updatedRow
					updated++
				}
				if derr := h.Queries.DeleteChatRoomMemoryAutomatic(ctx, m.ID, roomID); derr == nil {
					forgotten++
				}
			} else {
				if derr := h.Queries.DeleteChatRoomMemoryAutomatic(ctx, m.ID, roomID); derr == nil {
					forgotten++
				}
			}
			merged = true
			break
		}
		if !merged {
			kept = append(kept, m)
		}
	}
	return updated, forgotten, nil
}

func chatRoomTaskMetadataInt64(meta []byte, key string) int64 {
	if len(meta) == 0 {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

// chatRoomAfterInternalTaskTerminal consumes the output of a hidden internal
// task. Memory operations and summaries are persisted, refreshed via room
// events, and never written into room messages or notification streams.
func cleanChatRoomSummaryOutput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.Index(trimmed, "\n"); nl >= 0 {
			trimmed = trimmed[nl+1:]
		} else {
			trimmed = strings.TrimPrefix(trimmed, "```")
		}
		trimmed = strings.TrimSpace(trimmed)
		trimmed = strings.TrimSuffix(trimmed, "```")
	}
	return strings.TrimSpace(trimmed)
}

func (h *Handler) chatRoomAfterInternalTaskTerminal(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask, status string, agentTaskID pgtype.UUID) {
	if rt.Kind == service.ChatRoomInternalKindRoute {
		// DAWE-99: new routing never creates hidden route tasks. A legacy
		// queued route task from before the upgrade is retired silently; the
		// lightweight request path owns dispatch/fallback now.
		if rt.State == "queued" || rt.State == "running" {
			_, _ = h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
		}
		return
	}
	if status == "failed" {
		if rt.State == "running" || rt.State == "queued" {
			_, _ = h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
		}
		return
	}
	if status != "completed" {
		return
	}
	agentTask, err := h.Queries.GetAgentTask(ctx, agentTaskID)
	if err != nil {
		slog.Warn("chat room internal task load failed", "room_task_id", uuidToString(rt.ID), "error", err)
		return
	}
	var payload protocol.TaskCompletedPayload
	if err := json.Unmarshal(agentTask.Result, &payload); err != nil {
		slog.Warn("chat room internal task result decode failed", "room_task_id", uuidToString(rt.ID), "error", err)
		_, _ = h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
		return
	}
	output := strings.TrimSpace(util.DecodeEscapedAgentOutput(payload.Output))
	failTask := func(reason string, err error) {
		slog.Warn("chat room internal task apply failed", "room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "kind", rt.Kind, "reason", reason, "error", err)
		_, _ = h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
	}
	switch rt.Kind {
	case service.ChatRoomInternalKindMemoryReview:
		ops, perr := parseChatRoomMemoryOps(output)
		if perr != nil {
			failTask("parse_memory_ops", perr)
			return
		}
		added, updated, forgotten, aerr := h.applyChatRoomMemoryOps(ctx, room.ID, ops)
		if aerr != nil {
			failTask("apply_memory_ops", aerr)
			return
		}
		snapshotThrough := chatRoomTaskMetadataInt64(rt.Metadata, "snapshot_through")
		if snapshotThrough <= 0 {
			// Legacy hidden tasks created before metadata carried the snapshot
			// cursor cover everything visible at completion time.
			snapshotThrough = room.NextSequence
		}
		if uerr := h.Queries.UpdateChatRoomMemoryReviewedThrough(ctx, room.ID, snapshotThrough); uerr != nil {
			failTask("persist_memory_cursor", uerr)
			return
		}
		if added+updated+forgotten > 0 {
			h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
		}
		// DAWE-127: a pending member session continuation waits on this flush.
		h.applyPendingChatRoomContinuations(ctx, room.ID)
	case service.ChatRoomInternalKindRoomSummary:
		output = cleanChatRoomSummaryOutput(output)
		through := chatRoomTaskMetadataInt64(rt.Metadata, "through_sequence")
		if through <= 0 {
			failTask("invalid_summary_through", errors.New("summary task missing through_sequence"))
			return
		}
		if output == "" {
			// An empty summary is a failed maintenance attempt, not a successful
			// no-op: mark it failed so backoff applies and a later quiet tick can
			// retry instead of suppressing this sequence window forever.
			failTask("empty_summary_output", errors.New("summary task returned empty output"))
			return
		}
		if cur, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil && cur.ThroughSequence >= through {
			// Already covered (e.g. a newer summary landed meanwhile); still let
			// any pending session continuation observe the flush.
			h.applyPendingChatRoomContinuations(ctx, room.ID)
			return
		}
		if _, uerr := h.Queries.UpsertChatRoomSummary(ctx, room.ID, output, through); uerr != nil {
			failTask("upsert_summary", uerr)
			return
		}
		h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
		// DAWE-127: a pending member session continuation waits on this flush.
		h.applyPendingChatRoomContinuations(ctx, room.ID)
	}
}

// ---- Agent-facing (task-token scoped) endpoints ----

type roomAgentScope struct {
	Task     db.AgentTaskQueue
	RoomTask db.ChatRoomTask
	Room     db.ChatRoom
	Member   db.ChatRoomMember
}

func (h *Handler) agentRoomScope(w http.ResponseWriter, r *http.Request) (roomAgentScope, bool) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "room commands are only available from within an agent task")
		return roomAgentScope{}, false
	}
	taskIDHeader := r.Header.Get("X-Task-ID")
	if taskIDHeader == "" {
		writeError(w, http.StatusBadRequest, "missing task context")
		return roomAgentScope{}, false
	}
	taskUUID, ok := parseUUIDOrBadRequest(w, taskIDHeader, "task id")
	if !ok {
		return roomAgentScope{}, false
	}
	task, err := h.Queries.GetAgentTask(r.Context(), taskUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "task not found")
		return roomAgentScope{}, false
	}
	rt, err := h.Queries.GetChatRoomTaskByAgentTaskID(r.Context(), task.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "this task is not a chat room task")
		return roomAgentScope{}, false
	}
	if service.IsInternalChatRoomKind(rt.Kind) {
		writeError(w, http.StatusForbidden, "internal room tasks cannot use room commands")
		return roomAgentScope{}, false
	}
	room, err := h.Queries.GetChatRoom(r.Context(), rt.RoomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "chat room not found")
		return roomAgentScope{}, false
	}
	if ws := ctxWorkspaceID(r.Context()); ws != "" && uuidToString(room.WorkspaceID) != ws {
		writeError(w, http.StatusForbidden, "chat room does not belong to this workspace")
		return roomAgentScope{}, false
	}
	member, err := h.Queries.GetChatRoomMember(r.Context(), room.ID, task.AgentID)
	if err != nil {
		writeError(w, http.StatusForbidden, "not a member of this chat room")
		return roomAgentScope{}, false
	}
	return roomAgentScope{Task: task, RoomTask: rt, Room: room, Member: member}, true
}

func (h *Handler) resolveRoomTargetAgent(ctx context.Context, room db.ChatRoom, agentID, agentName string) (db.ChatRoomMember, db.Agent, bool) {
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return db.ChatRoomMember{}, db.Agent{}, false
	}
	if strings.TrimSpace(agentID) != "" {
		targetUUID, err := util.ParseUUID(strings.TrimSpace(agentID))
		if err != nil {
			return db.ChatRoomMember{}, db.Agent{}, false
		}
		for _, m := range members {
			if m.AgentID == targetUUID {
				agent, aerr := h.Queries.GetAgent(ctx, m.AgentID)
				if aerr != nil {
					return db.ChatRoomMember{}, db.Agent{}, false
				}
				return m, agent, true
			}
		}
		return db.ChatRoomMember{}, db.Agent{}, false
	}
	name := strings.TrimSpace(agentName)
	if name == "" {
		return db.ChatRoomMember{}, db.Agent{}, false
	}
	for _, m := range members {
		if agent, aerr := h.Queries.GetAgent(ctx, m.AgentID); aerr == nil && (strings.EqualFold(agent.Name, name) || strings.Contains(strings.ToLower(agent.Name), strings.ToLower(name))) {
			return m, agent, true
		}
	}
	return db.ChatRoomMember{}, db.Agent{}, false
}

func (h *Handler) AgentRoomAssign(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	var req struct {
		AgentID        string `json:"agent_id"`
		AgentName      string `json:"agent_name"`
		Instruction    string `json:"instruction"`
		ExpectedResult string `json:"expected_result"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	instruction := strings.TrimSpace(req.Instruction)
	if instruction == "" {
		writeError(w, http.StatusBadRequest, "instruction is required")
		return
	}
	target, targetAgent, found := h.resolveRoomTargetAgent(r.Context(), scope.Room, req.AgentID, req.AgentName)
	if !found {
		writeError(w, http.StatusBadRequest, "target agent is not a room member")
		return
	}
	if target.AgentID == scope.Task.AgentID {
		writeError(w, http.StatusBadRequest, "cannot assign work to yourself")
		return
	}
	root, err := h.Queries.GetChatRoomTask(r.Context(), scope.RoomTask.RootTaskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load root task")
		return
	}
	if reason, blocked := h.checkAssignGuardrails(r.Context(), scope.Room, root, target.AgentID); blocked {
		approval, aerr := h.createPausedRoomTask(r.Context(), scope.Room, scope.RoomTask, target.AgentID,
			"assignment", instruction, req.ExpectedResult, reason, "assign")
		if aerr != nil {
			writeError(w, http.StatusInternalServerError, "failed to create approval")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "paused", "approval": chatRoomApprovalToResponse(approval)})
		return
	}
	if _, err := h.Queries.IncrementChatRoomTaskAssignments(r.Context(), root.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to count assignment")
		return
	}
	// Visible assignment message from the assigning agent.
	seq, _ := h.Queries.NextChatRoomSequence(r.Context(), scope.Room.ID)
	assignMsg, _ := h.Queries.CreateChatRoomMessage(r.Context(), db.CreateChatRoomMessageParams{
		ID: dbid.NewV7(), RoomID: scope.Room.ID, Sequence: seq, SenderType: "agent", SenderID: scope.Task.AgentID,
		Content: fmt.Sprintf("派给 @%s：%s", targetAgent.Name, instruction), MessageKind: "assignment",
	})
	rt, err := h.Queries.CreateChatRoomTask(r.Context(), db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           scope.Room.ID,
		RootTaskID:       root.ID,
		ParentTaskID:     scope.RoomTask.ID,
		OwnerAgentID:     target.AgentID,
		Kind:             "assignment",
		State:            "queued",
		Instruction:      instruction,
		ExpectedResult:   strings.TrimSpace(req.ExpectedResult),
		TriggerMessageID: scope.RoomTask.TriggerMessageID,
		ReplyToMessageID: scope.RoomTask.ReplyToMessageID,
		RequestedByType:  "agent",
		RequestedByID:    scope.Task.AgentID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create assignment")
		return
	}
	enqueued, err := h.enqueueRoomTask(r.Context(), scope.Room, rt)
	if err != nil {
		h.postRoomEnqueueFailures(r.Context(), scope.Room, []string{roomEnqueueFailureLabel(targetAgent.Name, err)})
		writeError(w, http.StatusConflict, "failed to enqueue assignment: "+err.Error())
		return
	}
	if assignMsg.ID.Valid {
		h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(scope.Room.WorkspaceID), uuidToString(scope.Room.CreatorID), uuidToString(scope.Room.ID), map[string]any{
			"room_id": uuidToString(scope.Room.ID), "message": chatRoomMessageToResponse(assignMsg),
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"task": chatRoomTaskToResponse(enqueued)})
}

func (h *Handler) AgentRoomReply(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	var req struct {
		AgentID   string `json:"agent_id"`
		AgentName string `json:"agent_name"`
		Content   string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	if len([]rune(content)) > chatRoomMaxReplyChars {
		writeError(w, http.StatusBadRequest, "reply exceeds 2000 characters")
		return
	}
	target, targetAgent, found := h.resolveRoomTargetAgent(r.Context(), scope.Room, req.AgentID, req.AgentName)
	if !found {
		writeError(w, http.StatusBadRequest, "target agent is not a room member")
		return
	}
	if target.AgentID == scope.Task.AgentID {
		writeError(w, http.StatusBadRequest, "cannot reply to yourself")
		return
	}
	root, err := h.Queries.GetChatRoomTask(r.Context(), scope.RoomTask.RootTaskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load root task")
		return
	}
	if root.ReplyCount >= chatRoomMaxReplies {
		approval, aerr := h.createPausedRoomTask(r.Context(), scope.Room, scope.RoomTask, target.AgentID,
			"reply", content, "回复成员的追问", fmt.Sprintf("本轮成员追问次数已达上限（%d 条）", chatRoomMaxReplies), "reply")
		if aerr != nil {
			writeError(w, http.StatusInternalServerError, "failed to create approval")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "paused", "approval": chatRoomApprovalToResponse(approval)})
		return
	}
	if _, err := h.Queries.IncrementChatRoomTaskReplies(r.Context(), root.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to count reply")
		return
	}
	seq, _ := h.Queries.NextChatRoomSequence(r.Context(), scope.Room.ID)
	msg, _ := h.Queries.CreateChatRoomMessage(r.Context(), db.CreateChatRoomMessageParams{
		ID: dbid.NewV7(), RoomID: scope.Room.ID, Sequence: seq, SenderType: "agent", SenderID: scope.Task.AgentID,
		Content: fmt.Sprintf("@%s %s", targetAgent.Name, content), MessageKind: "reply",
	})
	rt, err := h.Queries.CreateChatRoomTask(r.Context(), db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           scope.Room.ID,
		RootTaskID:       root.ID,
		ParentTaskID:     scope.RoomTask.ID,
		OwnerAgentID:     target.AgentID,
		Kind:             "reply",
		State:            "queued",
		Instruction:      content,
		ExpectedResult:   "回复 @ 你的成员的追问。",
		TriggerMessageID: scope.RoomTask.TriggerMessageID,
		ReplyToMessageID: scope.RoomTask.TriggerMessageID,
		RequestedByType:  "agent",
		RequestedByID:    scope.Task.AgentID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create reply task")
		return
	}
	enqueued, err := h.enqueueRoomTask(r.Context(), scope.Room, rt)
	if err != nil {
		h.postRoomEnqueueFailures(r.Context(), scope.Room, []string{roomEnqueueFailureLabel(targetAgent.Name, err)})
		writeError(w, http.StatusConflict, "failed to enqueue reply task: "+err.Error())
		return
	}
	if msg.ID.Valid {
		h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(scope.Room.WorkspaceID), uuidToString(scope.Room.CreatorID), uuidToString(scope.Room.ID), map[string]any{
			"room_id": uuidToString(scope.Room.ID), "message": chatRoomMessageToResponse(msg),
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"task": chatRoomTaskToResponse(enqueued)})
}

func (h *Handler) AgentRoomResult(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	var req struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	rt := scope.RoomTask
	if rt.State == "completed" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "already_completed", "room_task_id": uuidToString(rt.ID)})
		return
	}
	seq, err := h.Queries.NextChatRoomSequence(r.Context(), scope.Room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to allocate sequence")
		return
	}
	msg, err := h.Queries.CreateChatRoomMessage(r.Context(), db.CreateChatRoomMessageParams{
		ID: dbid.NewV7(), RoomID: scope.Room.ID, Sequence: seq, SenderType: "agent", SenderID: scope.Task.AgentID,
		Content: content, ReplyToMessageID: rt.ReplyToMessageID, TaskID: scope.Task.ID, MessageKind: "message",
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to write result message")
		return
	}
	updated, err := h.Queries.UpdateChatRoomTaskState(r.Context(), rt.ID, "completed", msg.ID, scope.Task.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to complete room task")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(scope.Room.WorkspaceID), uuidToString(scope.Room.CreatorID), uuidToString(scope.Room.ID), map[string]any{
		"room_id": uuidToString(scope.Room.ID), "message": chatRoomMessageToResponse(msg),
	})
	h.chatRoomOrchestrateCompletedTask(r.Context(), scope.Room, updated)
	writeJSON(w, http.StatusOK, map[string]any{"status": "completed", "message": chatRoomMessageToResponse(msg)})
}

func (h *Handler) AgentRoomHistory(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	// Filtered search shares the same task-token room scope: a member can
	// only query its own room's history, never another room or 1:1 chat.
	if chatRoomQueryHasSearchFilters(r.URL.Query()) {
		params, perr := h.parseChatRoomSearchParams(r.Context(), scope.Room, r.URL.Query())
		if perr != nil {
			writeError(w, http.StatusBadRequest, perr.Error())
			return
		}
		results, _, payload, serr := h.searchChatRoomMessages(r.Context(), scope.Room, params)
		if serr != nil {
			writeError(w, http.StatusInternalServerError, "failed to search room history")
			return
		}
		h.appendRoomHistorySearchContext(r.Context(), scope.Room, payload, results)
		writeJSON(w, http.StatusOK, payload)
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		_, _ = fmtSscanInt(raw, &limit)
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	var after, before int64
	if raw := r.URL.Query().Get("after_sequence"); raw != "" {
		_, _ = fmtSscanInt64(raw, &after)
	}
	if raw := r.URL.Query().Get("before_sequence"); raw != "" {
		_, _ = fmtSscanInt64(raw, &before)
	}
	var msgs []db.ChatRoomMessage
	var err error
	switch {
	case before > 0:
		msgs, err = h.Queries.ListChatRoomMessagesBefore(r.Context(), scope.Room.ID, before, limit)
	case after > 0:
		msgs, err = h.Queries.ListChatRoomMessagesAfter(r.Context(), scope.Room.ID, after, limit)
	default:
		msgs, err = h.Queries.ListChatRoomMessagesRecent(r.Context(), scope.Room.ID, limit)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read room history")
		return
	}
	out := make([]ChatRoomMessageView, 0, len(msgs))
	ids := make([]pgtype.UUID, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	attsByMessage := h.chatRoomAttachmentMetaMap(r.Context(), uuidToString(scope.Room.WorkspaceID), ids)
	for _, m := range msgs {
		v := chatRoomMessageView(r.Context(), h, m)
		if m.SenderType == "agent" && m.SenderID.Valid {
			if agent, aerr := h.Queries.GetAgent(r.Context(), m.SenderID); aerr == nil {
				v.SenderName = agent.Name
			}
		}
		v.Attachments = attsByMessage[v.ID]
		out = append(out, v)
	}
	memories, _ := h.Queries.ListChatRoomMemories(r.Context(), scope.Room.ID)
	memTexts := make([]string, 0, len(memories))
	for _, m := range memories {
		memTexts = append(memTexts, m.Text)
	}
	var summary string
	if s, serr := h.Queries.GetChatRoomSummary(r.Context(), scope.Room.ID); serr == nil {
		summary = s.Content
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out, "memories": memTexts, "summary": summary})
}

func (h *Handler) AgentRoomRemember(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	var req memoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	memories, err := h.Queries.ListChatRoomMemories(r.Context(), scope.Room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load memories")
		return
	}
	tooMany := len(memories) >= chatRoomMaxMemories
	tooLong := len([]rune(text)) > chatRoomMaxMemoryChars
	if tooMany || tooLong {
		reason := fmt.Sprintf("群记忆已达上限（%d 条）", chatRoomMaxMemories)
		if tooLong {
			reason = fmt.Sprintf("单条群记忆超过 %d 字符上限", chatRoomMaxMemoryChars)
		}
		approval, aerr := h.createChatRoomApproval(r.Context(), scope.Room, scope.RoomTask.ID, "remember",
			"需要大王确认："+reason+"。", map[string]any{"text": text, "reason": reason, "source_task_id": uuidToString(scope.Task.ID)})
		if aerr != nil {
			writeError(w, http.StatusInternalServerError, "failed to create approval")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "paused", "approval": chatRoomApprovalToResponse(approval)})
		return
	}
	created, err := h.Queries.CreateChatRoomMemory(r.Context(), db.CreateChatRoomMemoryParams{
		ID: dbid.NewV7(), RoomID: scope.Room.ID, Text: text, Origin: "automatic", Protected: false,
		Layer: chatRoomMemoryLayerSearchable, SourceTurnID: scope.Task.ID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to write memory")
		return
	}
	if layers, _, lerr := h.reclassifyChatRoomMemoryLayers(r.Context(), scope.Room.ID); lerr == nil {
		if layer := layers[uuidToString(created.ID)]; layer != "" {
			created.Layer = layer
		}
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(scope.Room.WorkspaceID), uuidToString(scope.Room.CreatorID), uuidToString(scope.Room.ID), map[string]any{"room_id": uuidToString(scope.Room.ID)})
	writeJSON(w, http.StatusCreated, chatRoomMemoryToResponse(created))
}

func (h *Handler) AgentRoomForget(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	var req struct {
		MemoryID string `json:"memory_id"`
		Query    string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	memories, err := h.Queries.ListChatRoomMemories(r.Context(), scope.Room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load memories")
		return
	}
	deleted := 0
	if strings.TrimSpace(req.MemoryID) != "" {
		idUUID, uerr := util.ParseUUID(strings.TrimSpace(req.MemoryID))
		if uerr != nil {
			writeError(w, http.StatusBadRequest, "invalid memory_id")
			return
		}
		for _, m := range memories {
			if uuidToString(m.ID) == uuidToString(idUUID) {
				if m.Protected {
					writeError(w, http.StatusForbidden, "human-protected memory cannot be forgotten by an agent")
					return
				}
				if derr := h.Queries.DeleteChatRoomMemory(r.Context(), m.ID, scope.Room.ID); derr == nil {
					deleted++
				}
			}
		}
	} else if q := strings.ToLower(strings.TrimSpace(req.Query)); q != "" {
		for _, m := range memories {
			if m.Protected || !strings.Contains(strings.ToLower(m.Text), q) {
				continue
			}
			if derr := h.Queries.DeleteChatRoomMemory(r.Context(), m.ID, scope.Room.ID); derr == nil {
				deleted++
			}
		}
	} else {
		writeError(w, http.StatusBadRequest, "memory_id or query is required")
		return
	}
	_, layerChanged, _ := h.reclassifyChatRoomMemoryLayers(r.Context(), scope.Room.ID)
	if deleted > 0 || layerChanged > 0 {
		h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(scope.Room.WorkspaceID), uuidToString(scope.Room.CreatorID), uuidToString(scope.Room.ID), map[string]any{"room_id": uuidToString(scope.Room.ID)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

func (h *Handler) AgentRoomTaskInfo(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	members, _ := h.Queries.ListChatRoomMembers(r.Context(), scope.Room.ID)
	outMembers := make([]ChatRoomMemberView, 0, len(members))
	for _, m := range members {
		agentID := uuidToString(m.AgentID)
		name := agentID
		description := ""
		if agent, aerr := h.Queries.GetAgent(r.Context(), m.AgentID); aerr == nil {
			name = agent.Name
			description = truncateRoomRunes(strings.TrimSpace(agent.Description), 160)
		}
		outMembers = append(outMembers, ChatRoomMemberView{AgentID: agentID, Name: name, Role: m.Role, Description: description})
	}
	memories, _ := h.Queries.ListChatRoomMemories(r.Context(), scope.Room.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"room_task":    chatRoomTaskToResponse(scope.RoomTask),
		"room":         map[string]any{"id": uuidToString(scope.Room.ID), "title": scope.Room.Title, "instructions": scope.Room.Instructions, "lead_agent_id": uuidToString(scope.Room.LeadAgentID)},
		"members":      outMembers,
		"memory_count": len(memories),
	})
}

func (h *Handler) AgentRoomCancel(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	var req struct {
		TaskID string `json:"task_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	taskID, ok := parseUUIDOrBadRequest(w, req.TaskID, "task_id")
	if !ok {
		return
	}
	rt, err := h.Queries.GetChatRoomTask(r.Context(), taskID)
	if err != nil || rt.RoomID != scope.Room.ID {
		writeError(w, http.StatusNotFound, "room task not found")
		return
	}
	if rt.OwnerAgentID != scope.Task.AgentID {
		writeError(w, http.StatusForbidden, "only the task owner can cancel it")
		return
	}
	h.stopRoomTask(r.Context(), scope.Room, rt, "成员收回了这条回复。")
	writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled"})
}
