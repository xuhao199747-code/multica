package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/logger"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Group chat room guardrail defaults (DAWE-69/70).
const (
	chatRoomMaxConcurrentTasks = 2
	chatRoomMaxPerAgentTasks   = 1
	chatRoomMaxAssignments     = 8
	chatRoomMaxReplies         = 2
	chatRoomMaxMemories        = 32
	chatRoomMaxMemoryChars     = 500
	chatRoomMaxReplyChars      = 2000
	chatRoomMessagePageLimit   = 100
)

// ---- Response payloads ----

type ChatRoomMemberResponse struct {
	AgentID             string `json:"agent_id"`
	Name                string `json:"name,omitempty"`
	Role                string `json:"role"`
	Archived            bool   `json:"archived,omitempty"`
	PreviousSessionID   string `json:"previous_session_id,omitempty"`
	SessionContinuedAt  string `json:"session_continued_at,omitempty"`
	ContinuationPending bool   `json:"continuation_pending,omitempty"`
	SessionID           string `json:"-"`
}

type ChatRoomLastMessageResponse struct {
	Content    string `json:"content"`
	SenderType string `json:"sender_type"`
	SenderID   string `json:"sender_id,omitempty"`
	CreatedAt  string `json:"created_at"`
}

type ChatRoomResponse struct {
	ID               string                       `json:"id"`
	WorkspaceID      string                       `json:"workspace_id"`
	SquadID          string                       `json:"squad_id,omitempty"`
	ProjectID        *string                      `json:"project_id,omitempty"`
	CreatorID        string                       `json:"creator_id"`
	LeadAgentID      string                       `json:"lead_agent_id"`
	Title            string                       `json:"title"`
	Instructions     string                       `json:"instructions"`
	Status           string                       `json:"status"`
	NextSequence     int64                        `json:"next_sequence"`
	LastReadSequence int64                        `json:"last_read_sequence"`
	UnreadCount      int                          `json:"unread_count"`
	Pinned           bool                         `json:"pinned"`
	PendingApprovals int                          `json:"pending_approvals"`
	ActiveTasks      int                          `json:"active_tasks"`
	Routing          bool                         `json:"routing"`
	Members          []ChatRoomMemberResponse     `json:"members,omitempty"`
	LastMessage      *ChatRoomLastMessageResponse `json:"last_message,omitempty"`
	Summary          *ChatRoomSummaryResponse     `json:"summary,omitempty"`
	Approvals        []ChatRoomApprovalResponse   `json:"approvals,omitempty"`
	Tasks            []ChatRoomTaskResponse       `json:"tasks,omitempty"`
	CreatedAt        string                       `json:"created_at"`
	UpdatedAt        string                       `json:"updated_at"`
}

type ChatRoomMessageResponse struct {
	ID               string               `json:"id"`
	RoomID           string               `json:"room_id"`
	Sequence         int64                `json:"sequence"`
	SenderType       string               `json:"sender_type"`
	SenderID         string               `json:"sender_id,omitempty"`
	Content          string               `json:"content"`
	ReplyToMessageID string               `json:"reply_to_message_id,omitempty"`
	TaskID           string               `json:"task_id,omitempty"`
	MessageKind      string               `json:"message_kind"`
	Metadata         json.RawMessage      `json:"metadata,omitempty"`
	Attachments      []AttachmentResponse `json:"attachments,omitempty"`
	CreatedAt        string               `json:"created_at"`
}

type ChatRoomMemoryResponse struct {
	ID           string `json:"id"`
	RoomID       string `json:"room_id"`
	Text         string `json:"text"`
	Origin       string `json:"origin"`
	Protected    bool   `json:"protected"`
	Layer        string `json:"layer"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
	Version      int32  `json:"version"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

type ChatRoomSummaryResponse struct {
	Content         string `json:"content"`
	ThroughSequence int64  `json:"through_sequence"`
	Version         int32  `json:"version"`
	UpdatedAt       string `json:"updated_at"`
}

type ChatRoomTaskResponse struct {
	ID              string `json:"id"`
	RoomID          string `json:"room_id"`
	RootTaskID      string `json:"root_task_id"`
	ParentTaskID    string `json:"parent_task_id,omitempty"`
	OwnerAgentID    string `json:"owner_agent_id"`
	AgentTaskID     string `json:"agent_task_id,omitempty"`
	Kind            string `json:"kind"`
	State           string `json:"state"`
	Instruction     string `json:"instruction"`
	ExpectedResult  string `json:"expected_result,omitempty"`
	RequestedByType string `json:"requested_by_type"`
	AssignmentCount int32  `json:"assignment_count"`
	ReplyCount      int32  `json:"reply_count"`
	PauseReason     string `json:"pause_reason,omitempty"`
	WaitReason      string `json:"wait_reason,omitempty"`
	// QueueStatus is the backing agent_task_queue status when the room task
	// is waiting (queued / dispatched / waiting_local_directory) and not yet
	// started, so the client can render the real wait state instead of a
	// generic "queued" label. Empty once the task starts or finishes.
	QueueStatus string `json:"queue_status,omitempty"`
	// Lane is the execution lane backing this room task (DAWE-100):
	// "room_reply" for new-runtime visible member replies, "default" for the
	// legacy shared queue. The web client hides task-style UI for room_reply.
	Lane            string `json:"lane,omitempty"`
	ResultMessageID string `json:"result_message_id,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	CompletedAt     string `json:"completed_at,omitempty"`
}

type ChatRoomApprovalResponse struct {
	ID         string          `json:"id"`
	RoomID     string          `json:"room_id"`
	TaskID     string          `json:"task_id,omitempty"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Summary    string          `json:"summary"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	MessageID  string          `json:"message_id,omitempty"`
	CreatedAt  string          `json:"created_at"`
	ResolvedAt string          `json:"resolved_at,omitempty"`
}

// ---- Converters ----

func chatRoomMessageToResponse(m db.ChatRoomMessage) ChatRoomMessageResponse {
	return chatRoomMessageToResponseWithAttachments(m, nil)
}

func chatRoomMessageToResponseWithAttachments(m db.ChatRoomMessage, attachments []AttachmentResponse) ChatRoomMessageResponse {
	resp := ChatRoomMessageResponse{
		ID:               uuidToString(m.ID),
		RoomID:           uuidToString(m.RoomID),
		Sequence:         m.Sequence,
		SenderType:       m.SenderType,
		SenderID:         uuidToString(m.SenderID),
		Content:          m.Content,
		ReplyToMessageID: uuidToString(m.ReplyToMessageID),
		TaskID:           uuidToString(m.TaskID),
		MessageKind:      m.MessageKind,
		Attachments:      attachments,
		CreatedAt:        timestampToString(m.CreatedAt),
	}
	if len(m.Metadata) > 0 && string(m.Metadata) != "{}" {
		resp.Metadata = json.RawMessage(m.Metadata)
	}
	return resp
}

// groupChatRoomAttachments loads attachments bound to room messages and groups
// them by message id, mirroring groupChatMessageAttachments for 1:1 chat.
func (h *Handler) groupChatRoomAttachments(ctx context.Context, workspaceID string, messageIDs []pgtype.UUID) map[string][]AttachmentResponse {
	if len(messageIDs) == 0 {
		return nil
	}
	rows, err := h.Queries.ListAttachmentsByChatRoomMessageIDs(ctx, parseUUID(workspaceID), messageIDs)
	if err != nil {
		slog.Error("failed to load attachments for room messages", "error", err)
		return nil
	}
	grouped := make(map[string][]AttachmentResponse, len(messageIDs))
	for _, row := range rows {
		mid := uuidToString(row.MessageID)
		grouped[mid] = append(grouped[mid], h.attachmentToResponse(row.Attachment, attachmentURLModeSigned))
	}
	return grouped
}

func chatRoomMemoryToResponse(m db.ChatRoomMemory) ChatRoomMemoryResponse {
	return ChatRoomMemoryResponse{
		ID:           uuidToString(m.ID),
		RoomID:       uuidToString(m.RoomID),
		Text:         m.Text,
		Origin:       m.Origin,
		Protected:    m.Protected,
		Layer:        chatRoomMemoryRowLayer(m),
		SourceTurnID: uuidToString(m.SourceTurnID),
		Version:      m.Version,
		CreatedAt:    timestampToString(m.CreatedAt),
		UpdatedAt:    timestampToString(m.UpdatedAt),
	}
}

func chatRoomSummaryToResponse(s db.ChatRoomSummary) *ChatRoomSummaryResponse {
	if strings.TrimSpace(s.Content) == "" {
		return nil
	}
	return &ChatRoomSummaryResponse{
		Content:         s.Content,
		ThroughSequence: s.ThroughSequence,
		Version:         s.Version,
		UpdatedAt:       timestampToString(s.UpdatedAt),
	}
}

func chatRoomTaskToResponse(t db.ChatRoomTask) ChatRoomTaskResponse {
	return ChatRoomTaskResponse{
		ID:              uuidToString(t.ID),
		RoomID:          uuidToString(t.RoomID),
		RootTaskID:      uuidToString(t.RootTaskID),
		ParentTaskID:    uuidToString(t.ParentTaskID),
		OwnerAgentID:    uuidToString(t.OwnerAgentID),
		AgentTaskID:     uuidToString(t.AgentTaskID),
		Kind:            t.Kind,
		State:           t.State,
		Instruction:     t.Instruction,
		ExpectedResult:  t.ExpectedResult,
		RequestedByType: t.RequestedByType,
		AssignmentCount: t.AssignmentCount,
		ReplyCount:      t.ReplyCount,
		PauseReason:     t.PauseReason,
		ResultMessageID: uuidToString(t.ResultMessageID),
		CreatedAt:       timestampToString(t.CreatedAt),
		UpdatedAt:       timestampToString(t.UpdatedAt),
		CompletedAt:     timestampToString(t.CompletedAt),
	}
}

func chatRoomApprovalToResponse(a db.ChatRoomApproval) ChatRoomApprovalResponse {
	resp := ChatRoomApprovalResponse{
		ID:         uuidToString(a.ID),
		RoomID:     uuidToString(a.RoomID),
		TaskID:     uuidToString(a.TaskID),
		Kind:       a.Kind,
		Status:     a.Status,
		Summary:    a.Summary,
		MessageID:  uuidToString(a.MessageID),
		CreatedAt:  timestampToString(a.CreatedAt),
		ResolvedAt: timestampToString(a.ResolvedAt),
	}
	if len(a.Payload) > 0 && string(a.Payload) != "{}" {
		resp.Payload = json.RawMessage(a.Payload)
	}
	return resp
}

func (h *Handler) publishChatRoom(eventType, workspaceID, creatorID, roomID string, payload any) {
	h.Bus.Publish(events.Event{
		Type:               eventType,
		WorkspaceID:        workspaceID,
		ActorType:          "member",
		ActorID:            creatorID,
		ChatSessionID:      roomID,
		ChatSessionOwnerID: creatorID,
		Payload:            payload,
	})
}

func (h *Handler) loadRoomMemberAgent(ctx context.Context, agentID pgtype.UUID) (db.Agent, error) {
	return h.Queries.GetAgent(ctx, agentID)
}

func normalizeChatRoomReadCursor(room db.ChatRoom) int64 {
	cursor := room.LastReadSequence
	if cursor < 0 {
		return 0
	}
	if cursor > room.NextSequence {
		return room.NextSequence
	}
	return cursor
}

// chatRoomTaskLaneMap loads the agent_task_queue.lane for a set of room tasks
// in one query so responses can tell the web client whether a live reply uses
// the de-taskified room_reply lane or the legacy shared queue.
func (h *Handler) chatRoomTaskLaneMap(ctx context.Context, tasks []db.ChatRoomTask) map[string]string {
	ids := make([]pgtype.UUID, 0, len(tasks))
	for _, t := range tasks {
		if t.AgentTaskID.Valid {
			ids = append(ids, t.AgentTaskID)
		}
	}
	lanes := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return lanes
	}
	rows, err := h.Queries.ListAgentTaskLanes(ctx, ids)
	if err != nil {
		slog.Warn("chat room: load task lanes failed", "room_id", uuidToString(tasks[0].RoomID), "error", err)
		return lanes
	}
	for _, row := range rows {
		lanes[uuidToString(row.ID)] = row.Lane
	}
	return lanes
}

func (h *Handler) buildChatRoomResponse(ctx context.Context, room db.ChatRoom, detail bool) (ChatRoomResponse, error) {
	effectiveRead := normalizeChatRoomReadCursor(room)
	resp := ChatRoomResponse{
		ID:               uuidToString(room.ID),
		WorkspaceID:      uuidToString(room.WorkspaceID),
		SquadID:          uuidToString(room.SquadID),
		ProjectID:        uuidToPtr(room.ProjectID),
		CreatorID:        uuidToString(room.CreatorID),
		LeadAgentID:      uuidToString(room.LeadAgentID),
		Title:            room.Title,
		Instructions:     room.Instructions,
		Status:           room.Status,
		NextSequence:     room.NextSequence,
		LastReadSequence: effectiveRead,
		Pinned:           room.PinnedAt.Valid,
		CreatedAt:        timestampToString(room.CreatedAt),
		UpdatedAt:        timestampToString(room.UpdatedAt),
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return resp, err
	}
	resp.Members = make([]ChatRoomMemberResponse, 0, len(members))
	for _, m := range members {
		if h.agentIsDuty(ctx, m.AgentID) {
			continue
		}
		item := ChatRoomMemberResponse{
			AgentID:             uuidToString(m.AgentID),
			Role:                m.Role,
			SessionID:           m.SessionID.String,
			PreviousSessionID:   m.PreviousSessionID.String,
			SessionContinuedAt:  timestampToString(m.SessionContinuedAt),
			ContinuationPending: m.PendingContinueThrough > 0,
		}
		if agent, aerr := h.Queries.GetAgent(ctx, m.AgentID); aerr == nil {
			item.Name = agent.Name
			item.Archived = agent.ArchivedAt.Valid
		}
		resp.Members = append(resp.Members, item)
	}
	recent, err := h.Queries.ListChatRoomMessagesRecent(ctx, room.ID, 1)
	if err != nil {
		return resp, err
	}
	if len(recent) > 0 {
		last := recent[len(recent)-1]
		resp.LastMessage = &ChatRoomLastMessageResponse{
			Content:    last.Content,
			SenderType: last.SenderType,
			SenderID:   uuidToString(last.SenderID),
			CreatedAt:  timestampToString(last.CreatedAt),
		}
	}
	// Archived rooms are read-only and hidden from the active list, so they
	// never contribute unread — mirrors archived 1:1 sessions (MUL-4360).
	if room.Status != "archived" && effectiveRead < room.NextSequence {
		if unread, uerr := h.Queries.CountChatRoomUnreadMessages(ctx, room.ID, effectiveRead); uerr == nil {
			resp.UnreadCount = unread
		}
	}
	if pending, perr := h.Queries.CountPendingChatRoomApprovals(ctx, room.ID); perr == nil {
		resp.PendingApprovals = int(pending)
	}
	if active, aerr := h.Queries.CountChatRoomActiveTasks(ctx, room.ID); aerr == nil {
		resp.ActiveTasks = int(active)
	}
	// DAWE-99: the assigning indicator reflects the transient lightweight
	// route wait state on the room, never a hidden route task row.
	resp.Routing = roomRoutingPending(room)
	if detail {
		if summary, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil {
			resp.Summary = chatRoomSummaryToResponse(summary)
		}
		if approvals, aerr := h.Queries.ListChatRoomApprovals(ctx, room.ID, false); aerr == nil {
			resp.Approvals = make([]ChatRoomApprovalResponse, 0, len(approvals))
			for _, a := range approvals {
				resp.Approvals = append(resp.Approvals, chatRoomApprovalToResponse(a))
			}
		}
		if tasks, terr := h.Queries.ListVisibleChatRoomTasks(ctx, room.ID, 50); terr == nil {
			lanes := h.chatRoomTaskLaneMap(ctx, tasks)
			resp.Tasks = make([]ChatRoomTaskResponse, 0, len(tasks))
			for _, t := range tasks {
				item := chatRoomTaskToResponse(t)
				item.WaitReason, item.QueueStatus = h.chatRoomTaskWaitInfo(ctx, t)
				item.Lane = lanes[uuidToString(t.AgentTaskID)]
				resp.Tasks = append(resp.Tasks, item)
			}
		}
	}
	return resp, nil
}

// ---- Human-facing room handlers ----

func (h *Handler) humanRoomAccess(w http.ResponseWriter, r *http.Request, userID, workspaceID, roomID string, requireActive bool) (db.ChatRoom, bool) {
	roomUUID, ok := parseUUIDOrBadRequest(w, roomID, "room id")
	if !ok {
		return db.ChatRoom{}, false
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return db.ChatRoom{}, false
	}
	if !h.requireChatOwnerAccess(w, r, userID, workspaceID) {
		return db.ChatRoom{}, false
	}
	room, err := h.Queries.GetChatRoomInWorkspace(r.Context(), roomUUID, wsUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "chat room not found")
		return db.ChatRoom{}, false
	}
	if uuidToString(room.CreatorID) != userID {
		writeError(w, http.StatusForbidden, "not your chat room")
		return db.ChatRoom{}, false
	}
	if requireActive && room.Status != "active" {
		writeError(w, http.StatusBadRequest, "chat room is archived")
		return db.ChatRoom{}, false
	}
	return room, true
}

type createChatRoomRequest struct {
	SquadID      string  `json:"squad_id"`
	Title        string  `json:"title"`
	ProjectID    *string `json:"project_id"`
	Instructions string  `json:"instructions"`
}

func (h *Handler) CreateChatRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	if !h.requireChatOwnerAccess(w, r, userID, workspaceID) {
		return
	}
	var req createChatRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.SquadID) == "" {
		writeError(w, http.StatusBadRequest, "squad_id is required")
		return
	}
	squadUUID, ok := parseUUIDOrBadRequest(w, req.SquadID, "squad_id")
	if !ok {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	squad, err := h.Queries.GetSquadInWorkspace(r.Context(), db.GetSquadInWorkspaceParams{ID: squadUUID, WorkspaceID: wsUUID})
	if err != nil {
		writeError(w, http.StatusNotFound, "squad not found")
		return
	}
	var projectID pgtype.UUID
	if req.ProjectID != nil && strings.TrimSpace(*req.ProjectID) != "" {
		projectID, ok = parseUUIDOrBadRequest(w, strings.TrimSpace(*req.ProjectID), "project_id")
		if !ok {
			return
		}
	}
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	// Validate the lead and snapshot agent members from the squad roster.
	lead, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{ID: squad.LeaderID, WorkspaceID: wsUUID})
	if err != nil || lead.ArchivedAt.Valid {
		writeError(w, http.StatusBadRequest, "squad leader is unavailable")
		return
	}
	if h.agentIsDuty(r.Context(), lead.ID) {
		writeError(w, http.StatusBadRequest, "duty agent cannot lead or join an ordinary group chat room")
		return
	}
	if !h.canInvokeAgent(r.Context(), lead, actorType, actorID, h.invokeOriginatorFromRequest(r, actorType, actorID), workspaceID) {
		writeError(w, http.StatusForbidden, "you do not have access to the squad leader")
		return
	}
	if !h.requireChatProjectVisible(w, r, workspaceID, projectID, lead.ID) {
		return
	}
	squadMembers, err := h.Queries.ListSquadMembers(r.Context(), squadUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load squad members")
		return
	}
	type snapshotMember struct {
		agentID pgtype.UUID
		role    string
	}
	members := []snapshotMember{{agentID: squad.LeaderID, role: "leader"}}
	seen := map[string]bool{uuidToString(squad.LeaderID): true}
	for _, m := range squadMembers {
		if m.MemberType != "agent" {
			continue
		}
		aid := uuidToString(m.MemberID)
		if seen[aid] {
			continue
		}
		agent, aerr := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{ID: m.MemberID, WorkspaceID: wsUUID})
		if aerr != nil || agent.ArchivedAt.Valid || h.agentIsDuty(r.Context(), agent.ID) {
			continue
		}
		if !h.canInvokeAgent(r.Context(), agent, actorType, actorID, h.invokeOriginatorFromRequest(r, actorType, actorID), workspaceID) {
			continue
		}
		seen[aid] = true
		members = append(members, snapshotMember{agentID: m.MemberID, role: "member"})
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = squad.Name
	}
	room, err := h.Queries.CreateChatRoom(r.Context(), db.CreateChatRoomParams{
		ID:           dbid.NewV7(),
		WorkspaceID:  wsUUID,
		ProjectID:    projectID,
		SquadID:      squadUUID,
		CreatorID:    parseUUID(userID),
		LeadAgentID:  squad.LeaderID,
		Title:        title,
		Instructions: req.Instructions,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create chat room")
		return
	}
	for _, m := range members {
		if _, merr := h.Queries.AddChatRoomMember(r.Context(), dbid.NewV7(), room.ID, m.agentID, m.role); merr != nil {
			slog.Warn("chat room member snapshot failed", "room_id", uuidToString(room.ID), "agent_id", uuidToString(m.agentID), "error", merr)
		}
	}
	resp, err := h.buildChatRoomResponse(r.Context(), room, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomListChanged, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusCreated, resp)
}

func (h *Handler) ListChatRooms(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	if !h.requireChatOwnerAccess(w, r, userID, workspaceID) {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	rows, err := h.Queries.ListChatRoomsByCreator(r.Context(), wsUUID, parseUUID(userID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list chat rooms")
		return
	}
	out := make([]ChatRoomResponse, 0, len(rows))
	for _, row := range rows {
		resp, berr := h.buildChatRoomResponse(r.Context(), row.ChatRoom, false)
		if berr != nil {
			continue
		}
		resp.PendingApprovals = int(row.PendingApprovalCount)
		resp.ActiveTasks = int(row.ActiveTaskCount)
		if row.LastMessageAt.Valid {
			resp.LastMessage = &ChatRoomLastMessageResponse{
				Content:    row.LastMessageContent,
				SenderType: row.LastMessageSenderType,
				SenderID:   uuidToString(row.LastMessageSenderID),
				CreatedAt:  timestampToString(row.LastMessageAt),
			}
		}
		out = append(out, resp)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) GetChatRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	resp, err := h.buildChatRoomResponse(r.Context(), room, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type updateChatRoomRequest struct {
	Title        *string `json:"title"`
	Instructions *string `json:"instructions"`
	ProjectID    *string `json:"project_id"`
	ClearProject bool    `json:"clear_project"`
}

func (h *Handler) UpdateChatRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	var req updateChatRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	title := room.Title
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
		if title == "" {
			writeError(w, http.StatusBadRequest, "title cannot be empty")
			return
		}
	}
	instructions := room.Instructions
	if req.Instructions != nil {
		instructions = *req.Instructions
	}
	projectID := room.ProjectID
	if req.ClearProject {
		projectID = pgtype.UUID{}
	} else if req.ProjectID != nil {
		if strings.TrimSpace(*req.ProjectID) == "" {
			projectID = pgtype.UUID{}
		} else {
			pid, pok := parseUUIDOrBadRequest(w, strings.TrimSpace(*req.ProjectID), "project_id")
			if !pok {
				return
			}
			if !h.requireChatProjectVisible(w, r, workspaceID, pid, room.LeadAgentID) {
				return
			}
			projectID = pid
		}
	}
	updated, err := h.Queries.UpdateChatRoom(r.Context(), db.UpdateChatRoomParams{
		ID: room.ID, WorkspaceID: room.WorkspaceID, Title: title, Instructions: instructions, ProjectID: projectID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update chat room")
		return
	}
	resp, err := h.buildChatRoomResponse(r.Context(), updated, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusOK, resp)
}

type setChatRoomPinnedRequest struct {
	Pinned bool `json:"pinned"`
}

// SetChatRoomPinned pins or unpins a group chat room for its creator, mirroring
// SetChatSessionPinned so both row types share ordering and interaction.
func (h *Handler) SetChatRoomPinned(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	var req setChatRoomPinnedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	updated, err := h.Queries.SetChatRoomPinned(r.Context(), room.ID, room.WorkspaceID, req.Pinned)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update chat room")
		return
	}
	resp, err := h.buildChatRoomResponse(r.Context(), updated, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusOK, resp)
}

type setChatRoomArchivedRequest struct {
	Archived bool `json:"archived"`
}

// SetChatRoomArchived archives or unarchives a group chat room for its
// creator. Archiving is the reversible sibling of delete: the room stays in
// the Archived view and SendChatRoomMessage refuses archived rooms, while
// hard delete remains available only from the archived list.
func (h *Handler) SetChatRoomArchived(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	var req setChatRoomArchivedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	updated, err := h.Queries.SetChatRoomArchived(r.Context(), room.ID, room.WorkspaceID, req.Archived)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update chat room")
		return
	}
	if req.Archived {
		h.chatWakeups().EndForArchivedRoom(r.Context(), room.ID)
	}
	resp, err := h.buildChatRoomResponse(r.Context(), updated, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) DeleteChatRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	// Stop every active underlying agent task before deleting the rows.
	tasks, _ := h.Queries.ListChatRoomTasks(r.Context(), room.ID, 200)
	for _, t := range tasks {
		if t.AgentTaskID.Valid && (t.State == "queued" || t.State == "running" || t.State == "paused") {
			if _, err := h.TaskService.CancelTask(r.Context(), t.AgentTaskID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				slog.Warn("chat room delete: cancel task failed", "task_id", uuidToString(t.AgentTaskID), "error", err)
			}
		}
	}
	// Remove attachments bound to this room's messages (and their join rows),
	// collecting storage URLs for cleanup after the rows are gone.
	attachmentURLs, aerr := h.Queries.DeleteChatRoomAttachments(r.Context(), room.ID)
	if aerr != nil {
		slog.Warn("chat room delete: attachment cleanup failed", "room_id", uuidToString(room.ID), "error", aerr)
	}
	if derr := h.chatWakeups().DeleteForRoom(r.Context(), room.ID); derr != nil {
		slog.Warn("chat room delete: delete room wakeups failed", "room_id", uuidToString(room.ID), "error", derr)
	}
	if err := h.Queries.DeleteChatRoomRows(r.Context(), room.ID,
		"chat_room_member", "chat_room_message", "chat_room_task", "chat_room_memory",
		"chat_room_summary", "chat_room_approval", "chat_room_routine_run", "chat_room_routine",
		"chat_room_message_claim", "chat_room_task_fallback"); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete chat room")
		return
	}
	if err := h.Queries.DeleteChatRoom(r.Context(), room.ID, room.WorkspaceID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete chat room")
		return
	}
	if len(attachmentURLs) > 0 {
		h.deleteS3Objects(r.Context(), attachmentURLs)
	}
	h.publishChatRoom(protocol.EventChatRoomListChanged, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	w.WriteHeader(http.StatusNoContent)
}

// ---- Members ----

type addChatRoomMemberRequest struct {
	AgentID string `json:"agent_id"`
}

func (h *Handler) AddChatRoomMember(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	var req addChatRoomMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	agentUUID, ok := parseUUIDOrBadRequest(w, req.AgentID, "agent_id")
	if !ok {
		return
	}
	agent, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{ID: agentUUID, WorkspaceID: room.WorkspaceID})
	if err != nil || agent.ArchivedAt.Valid {
		writeError(w, http.StatusNotFound, "agent not found")
		return
	}
	if h.agentIsDuty(r.Context(), agent.ID) {
		writeError(w, http.StatusBadRequest, "duty agent cannot join group chat rooms")
		return
	}
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	if !h.canInvokeAgent(r.Context(), agent, actorType, actorID, h.invokeOriginatorFromRequest(r, actorType, actorID), workspaceID) {
		writeError(w, http.StatusForbidden, "you do not have access to this agent")
		return
	}
	role := "member"
	if uuidToString(agent.ID) == uuidToString(room.LeadAgentID) {
		role = "leader"
	}
	if _, err := h.Queries.AddChatRoomMember(r.Context(), dbid.NewV7(), room.ID, agent.ID, role); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to add room member")
		return
	}
	resp, err := h.buildChatRoomResponse(r.Context(), room, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusCreated, resp)
}

func (h *Handler) RemoveChatRoomMember(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	agentUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "agentId"), "agent_id")
	if !ok {
		return
	}
	if uuidToString(agentUUID) == uuidToString(room.LeadAgentID) {
		writeError(w, http.StatusBadRequest, "the leader cannot be removed from the room")
		return
	}
	if err := h.Queries.RemoveChatRoomMember(r.Context(), room.ID, agentUUID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to remove room member")
		return
	}
	resp, err := h.buildChatRoomResponse(r.Context(), room, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusOK, resp)
}

// SyncChatRoomMembers manually re-snapshots the room membership from the bound
// squad. A member previously removed by hand is re-added; members hand-added
// from outside the squad stay (the snapshot is additive, not destructive).
func (h *Handler) SyncChatRoomMembers(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	if !room.SquadID.Valid {
		writeError(w, http.StatusBadRequest, "chat room is not bound to a squad")
		return
	}
	squad, err := h.Queries.GetSquadInWorkspace(r.Context(), db.GetSquadInWorkspaceParams{ID: room.SquadID, WorkspaceID: room.WorkspaceID})
	if err != nil {
		writeError(w, http.StatusNotFound, "squad not found")
		return
	}
	if !h.agentIsDuty(r.Context(), squad.LeaderID) {
		if _, err := h.Queries.AddChatRoomMember(r.Context(), dbid.NewV7(), room.ID, squad.LeaderID, "leader"); err != nil {
			slog.Warn("sync room squad leader failed", "room_id", uuidToString(room.ID), "error", err)
		}
	}
	squadMembers, err := h.Queries.ListSquadMembers(r.Context(), squad.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load squad members")
		return
	}
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	for _, m := range squadMembers {
		if m.MemberType != "agent" || uuidToString(m.MemberID) == uuidToString(squad.LeaderID) {
			continue
		}
		agent, aerr := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{ID: m.MemberID, WorkspaceID: room.WorkspaceID})
		if aerr != nil || agent.ArchivedAt.Valid || h.agentIsDuty(r.Context(), agent.ID) {
			continue
		}
		if !h.canInvokeAgent(r.Context(), agent, actorType, actorID, h.invokeOriginatorFromRequest(r, actorType, actorID), workspaceID) {
			continue
		}
		if _, merr := h.Queries.AddChatRoomMember(r.Context(), dbid.NewV7(), room.ID, m.MemberID, "member"); merr != nil {
			slog.Warn("sync room member failed", "room_id", uuidToString(room.ID), "agent_id", uuidToString(m.MemberID), "error", merr)
		}
	}
	resp, err := h.buildChatRoomResponse(r.Context(), room, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chat room")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusOK, resp)
}

// ---- Messages ----

func (h *Handler) ListChatRoomMessages(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	after := int64(0)
	if raw := r.URL.Query().Get("after_sequence"); raw != "" {
		if _, err := fmtSscanInt64(raw, &after); err != nil {
			writeError(w, http.StatusBadRequest, "invalid after_sequence")
			return
		}
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if _, err := fmtSscanInt(raw, &limit); err != nil || limit < 1 || limit > 200 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
	}
	before := int64(0)
	if raw := r.URL.Query().Get("before_sequence"); raw != "" {
		if _, err := fmtSscanInt64(raw, &before); err != nil || before < 0 {
			writeError(w, http.StatusBadRequest, "invalid before_sequence")
			return
		}
	}
	var msgs []db.ChatRoomMessage
	var err error
	hasMore := false
	// Fetch one extra row so has_more is exact at every boundary.
	switch {
	case before > 0:
		msgs, err = h.Queries.ListChatRoomMessagesBefore(r.Context(), room.ID, before, limit+1)
		if len(msgs) > limit {
			hasMore = true
			msgs = msgs[len(msgs)-limit:]
		}
	case after > 0:
		msgs, err = h.Queries.ListChatRoomMessagesAfter(r.Context(), room.ID, after, limit+1)
		if len(msgs) > limit {
			hasMore = true
			msgs = msgs[:limit]
		}
	default:
		msgs, err = h.Queries.ListChatRoomMessagesRecent(r.Context(), room.ID, limit+1)
		if len(msgs) > limit {
			hasMore = true
			msgs = msgs[len(msgs)-limit:]
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list chat room messages")
		return
	}
	messageIDs := make([]pgtype.UUID, len(msgs))
	for i, m := range msgs {
		messageIDs[i] = m.ID
	}
	groupedAtt := h.groupChatRoomAttachments(r.Context(), workspaceID, messageIDs)
	out := make([]ChatRoomMessageResponse, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, chatRoomMessageToResponseWithAttachments(m, groupedAtt[uuidToString(m.ID)]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out, "next_sequence": room.NextSequence, "has_more": hasMore})
}

type sendChatRoomMessageRequest struct {
	Content          string   `json:"content"`
	ReplyToMessageID string   `json:"reply_to_message_id"`
	AttachmentIDs    []string `json:"attachment_ids"`
}

func (h *Handler) SendChatRoomMessage(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	var req sendChatRoomMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	content := strings.TrimSpace(req.Content)
	attachmentIDs, ok := parseUUIDSliceOrBadRequest(w, req.AttachmentIDs, "attachment_ids")
	if !ok {
		return
	}
	// Deduplicate while preserving order: the same attachment id cannot be
	// bound twice to one message.
	seen := make(map[string]bool, len(attachmentIDs))
	uniqueAttachmentIDs := make([]pgtype.UUID, 0, len(attachmentIDs))
	for _, id := range attachmentIDs {
		key := uuidToString(id)
		if seen[key] {
			continue
		}
		seen[key] = true
		uniqueAttachmentIDs = append(uniqueAttachmentIDs, id)
	}
	attachmentIDs = uniqueAttachmentIDs
	if content == "" && len(attachmentIDs) == 0 {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	var replyTo *db.ChatRoomMessage
	var replyToID pgtype.UUID
	if strings.TrimSpace(req.ReplyToMessageID) != "" {
		rid, ok := parseUUIDOrBadRequest(w, strings.TrimSpace(req.ReplyToMessageID), "reply_to_message_id")
		if !ok {
			return
		}
		quoted, qerr := h.Queries.GetChatRoomMessage(r.Context(), rid)
		if qerr != nil || quoted.RoomID != room.ID {
			writeError(w, http.StatusBadRequest, "reply_to_message_id is not a message in this room")
			return
		}
		replyTo = &quoted
		replyToID = rid
	}
	// Validate attachments, allocate the sequence, create the message and bind
	// its attachments in one transaction. If a concurrent send claims one of
	// the same uploads, the unique attachment id constraint trips the link and
	// the rollback removes both the message and any partially inserted links.
	var msg db.ChatRoomMessage
	var eligibleAttachments []db.Attachment
	{
		tx, err := h.TxStarter.Begin(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to send chat room message")
			return
		}
		defer tx.Rollback(r.Context())
		qtx := h.Queries.WithTx(tx)
		if len(attachmentIDs) > 0 {
			eligibleAttachments, err = qtx.ListEligibleChatRoomAttachments(
				r.Context(), parseUUID(workspaceID), "member", parseUUID(userID), attachmentIDs,
			)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to validate attachment_ids")
				return
			}
			if len(eligibleAttachments) != len(attachmentIDs) {
				writeError(w, http.StatusBadRequest, "invalid attachment_ids")
				return
			}
		}
		seq, err := qtx.NextChatRoomSequence(r.Context(), room.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to allocate room sequence")
			return
		}
		msg, err = qtx.CreateChatRoomMessage(r.Context(), db.CreateChatRoomMessageParams{
			ID:               dbid.NewV7(),
			RoomID:           room.ID,
			Sequence:         seq,
			SenderType:       "member",
			SenderID:         parseUUID(userID),
			Content:          content,
			ReplyToMessageID: replyToID,
			MessageKind:      "message",
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to send chat room message")
			return
		}
		if len(attachmentIDs) > 0 {
			linked, lerr := qtx.LinkChatRoomMessageAttachments(r.Context(), msg.ID, room.ID, attachmentIDs)
			if lerr != nil || int(linked) != len(attachmentIDs) {
				writeError(w, http.StatusBadRequest, "invalid attachment_ids")
				return
			}
		}
		if err := tx.Commit(r.Context()); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to send chat room message")
			return
		}
	}
	var attachmentResponses []AttachmentResponse
	if len(attachmentIDs) > 0 {
		attachmentResponses = make([]AttachmentResponse, 0, len(eligibleAttachments))
		for _, a := range eligibleAttachments {
			attachmentResponses = append(attachmentResponses, h.attachmentToResponse(a, attachmentURLModeSigned))
		}
	}
	_, _ = h.Queries.MarkChatRoomRead(r.Context(), room.ID, msg.Sequence)

	message := msg
	messageResp := chatRoomMessageToResponseWithAttachments(msg, attachmentResponses)
	h.publishChatRoom(protocol.EventChatRoomMessage, workspaceID, userID, uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID), "message": messageResp,
	})

	// Explicit in-chat remember/forget works on every runtime version (old
	// 0.13.0 daemons have no room memory CLI). It persists support/manual
	// memories server-side and never enters the leader task queue.
	// Any unstarted hidden maintenance task yields immediately to this user
	// message before routing/dispatch can race with it.
	h.deferChatRoomInternalTasksForUserActivity(r.Context(), room)
	if h.handleHumanChatRoomMemoryCommand(r.Context(), room, content) {
		writeJSON(w, http.StatusCreated, map[string]any{
			"message": messageResp,
			"tasks":   chatRoomTasksToResponse(nil),
			"routing": false,
		})
		return
	}

	// DAWE-99 follow-up: SendChatRoomMessage owns only persistence and returns
	// 201 immediately, matching private chat SendChatMessage latency. Every
	// routing path — deterministic rules and the lightweight runtime model
	// request — runs asynchronously in the background after this response.
	routeContent := content
	if routeContent == "" {
		routeContent = "请查看附件"
	}
	h.startChatRoomRoutingAsync(room, message, parseUUID(userID), routeContent, replyTo)
	writeJSON(w, http.StatusCreated, map[string]any{
		"message": messageResp,
		"tasks":   chatRoomTasksToResponse(nil),
		"routing": false,
	})
}

func chatRoomTasksToResponse(tasks []db.ChatRoomTask) []ChatRoomTaskResponse {
	out := make([]ChatRoomTaskResponse, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, chatRoomTaskToResponse(t))
	}
	return out
}

func (h *Handler) MarkChatRoomRead(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	var req struct {
		Sequence int64 `json:"sequence"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	seq := req.Sequence
	if seq <= 0 {
		seq = room.NextSequence
	}
	clamped, err := h.Queries.MarkChatRoomRead(r.Context(), room.ID, seq)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to mark room read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"last_read_sequence": clamped})
}

// ---- Memories (human) ----

func (h *Handler) ListChatRoomMemories(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	memories, err := h.Queries.ListChatRoomMemories(r.Context(), room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list room memories")
		return
	}
	out := make([]ChatRoomMemoryResponse, 0, len(memories))
	essentialCount, searchableCount := 0, 0
	for _, m := range memories {
		out = append(out, chatRoomMemoryToResponse(m))
		if chatRoomMemoryRowLayer(m) == chatRoomMemoryLayerEssential {
			essentialCount++
		} else {
			searchableCount++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"memories":               out,
		"limit":                  chatRoomMaxMemories,
		"max_chars":              chatRoomMaxMemoryChars,
		"essential_budget_bytes": chatRoomEssentialMemoryBudgetBytes,
		"essential_used_bytes":   chatRoomEssentialMemoryUsageBytes(memories),
		"essential_count":        essentialCount,
		"searchable_count":       searchableCount,
		"searchable_max_items":   chatRoomSearchableMemoryMaxItems,
		"searchable_max_bytes":   chatRoomSearchableMemoryMaxBytes,
	})
}

type memoryRequest struct {
	Text string `json:"text"`
}

func (h *Handler) CreateChatRoomMemory(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	var req memoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	text := strings.TrimSpace(req.Text)
	if err := validateRoomMemoryText(text); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	memories, err := h.Queries.ListChatRoomMemories(r.Context(), room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load room memories")
		return
	}
	if len(memories) >= chatRoomMaxMemories {
		writeError(w, http.StatusConflict, "room memory limit reached")
		return
	}
	created, err := h.Queries.CreateChatRoomMemory(r.Context(), db.CreateChatRoomMemoryParams{
		ID: dbid.NewV7(), RoomID: room.ID, Text: text, Origin: "manual", Protected: true, Layer: chatRoomMemoryLayerEssential,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create room memory")
		return
	}
	if layers, _, lerr := h.reclassifyChatRoomMemoryLayers(r.Context(), room.ID); lerr == nil {
		if layer := layers[uuidToString(created.ID)]; layer != "" {
			created.Layer = layer
		}
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusCreated, chatRoomMemoryToResponse(created))
}

func validateRoomMemoryText(text string) error {
	if text == "" {
		return errors.New("text is required")
	}
	if utf8.RuneCountInString(text) > chatRoomMaxMemoryChars {
		return errors.New("memory text exceeds 500 characters")
	}
	return nil
}

func (h *Handler) UpdateChatRoomMemory(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	memID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "memoryId"), "memory id")
	if !ok {
		return
	}
	var req memoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	text := strings.TrimSpace(req.Text)
	if err := validateRoomMemoryText(text); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := h.Queries.UpdateChatRoomMemoryManual(r.Context(), memID, room.ID, text)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "memory not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to update room memory")
		return
	}
	if layers, _, lerr := h.reclassifyChatRoomMemoryLayers(r.Context(), room.ID); lerr == nil {
		if layer := layers[uuidToString(updated.ID)]; layer != "" {
			updated.Layer = layer
		}
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	writeJSON(w, http.StatusOK, chatRoomMemoryToResponse(updated))
}

func (h *Handler) DeleteChatRoomMemory(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	memID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "memoryId"), "memory id")
	if !ok {
		return
	}
	if err := h.Queries.DeleteChatRoomMemory(r.Context(), memID, room.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete room memory")
		return
	}
	_, _, _ = h.reclassifyChatRoomMemoryLayers(r.Context(), room.ID)
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ClearChatRoomMemories(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	if err := h.Queries.ClearChatRoomMemories(r.Context(), room.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to clear room memories")
		return
	}
	h.publishChatRoom(protocol.EventChatRoomUpdated, workspaceID, userID, uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) requireRoomLogger(r *http.Request) []any {
	return logger.RequestAttrs(r)
}

// Small local parse helpers to avoid importing strconv in multiple places.
func fmtSscanInt(s string, out *int) (int, error) {
	var n int
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("invalid int")
		}
		n = n*10 + int(s[i]-'0')
	}
	*out = n
	return n, nil
}

func fmtSscanInt64(s string, out *int64) (int64, error) {
	var n int64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("invalid int")
		}
		n = n*10 + int64(s[i]-'0')
	}
	*out = n
	return n, nil
}

var _ = time.Now
