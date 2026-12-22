package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/integrations/slack"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// ChatChannelHistoryReader reads a chat session's bound IM-channel history. The
// Slack reader (slack.History) satisfies it; a future platform registers its
// own. Two operations back the two agent commands: ChannelOverview is the
// channel table-of-contents (`multica chat history`), Thread reads one thread's
// messages (`multica chat thread [id]`). Both are scoped server-side to the
// session's own channel (MUL-3871).
type ChatChannelHistoryReader interface {
	ChannelOverview(ctx context.Context, chatSessionID pgtype.UUID, opts channel.HistoryOptions) (channel.HistoryPage, error)
	Thread(ctx context.Context, chatSessionID pgtype.UUID, threadID string, opts channel.HistoryOptions) (channel.HistoryPage, error)
}

type slackTaskSourceReader interface {
	TaskSource(context.Context, db.ChannelTaskDelivery, pgtype.UUID) *protocol.ChatSource
}

// ChatChannelHistoryResponse is the unified payload for both commands — the SAME
// shape no matter which channel backs the session, the agent never sees a
// per-platform API.
type ChatChannelHistoryResponse struct {
	ChannelID   string `json:"channel_id,omitempty"`
	ChannelName string `json:"channel_name,omitempty"`
	Permalink   string `json:"permalink,omitempty"`
	ChannelType string `json:"channel_type"`
	// ThreadID is set on a thread read: which thread the messages belong to.
	ThreadID   string                   `json:"thread_id,omitempty"`
	Messages   []channel.HistoryMessage `json:"messages"`
	NextCursor string                   `json:"next_cursor,omitempty"`
	// Note explains an empty result (e.g. the session is not channel-backed), so
	// the agent gets a clear answer instead of a bare empty list.
	Note string `json:"note,omitempty"`
}

// GetChatChannelHistory serves `multica chat history` — the channel overview:
// recent top-level messages, each thread tagged with its id + reply count (no
// thread contents). The agent drills into a thread with `multica chat thread`.
//
// A chat session that is NOT backed by an IM channel has no channel overview to
// read — its history is the chat_message table itself (web chat, Feishu). For
// those, this endpoint falls back to returning that transcript, so the agent can
// reconstruct the conversation after a lost resume instead of being told nothing
// is readable (see the continuity-notice split in execenv).
func (h *Handler) GetChatChannelHistory(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.chatHistorySession(w, r)
	if !ok {
		return
	}
	if scope.roomID.Valid {
		page, err := h.chatRoomHistory(r, scope)
		if err != nil {
			slog.Error("chat room history read failed", append(logger.RequestAttrs(r),
				"error", err, "room_id", uuidToString(scope.roomID))...)
			writeError(w, http.StatusInternalServerError, "failed to read room history")
			return
		}
		h.respondChatHistory(w, r, scope.sessionID, page, nil)
		return
	}
	var page channel.HistoryPage
	var err error
	if h.SlackHistory == nil {
		// No Slack integration configured, so the session cannot be Slack-backed:
		// serve the stored transcript directly. Without this a no-Slack deployment
		// — the exact one this feature targets — would dead-end on a "no channel
		// integration" note and never reach the transcript.
		page, err = h.chatMessageHistory(r, scope)
	} else {
		page, err = h.SlackHistory.ChannelOverview(r.Context(), scope.sessionID, scope.historyOptions(r))
		if errors.Is(err, slack.ErrNoSlackSession) {
			// Not Slack-backed: read the session's own stored transcript instead.
			page, err = h.chatMessageHistory(r, scope)
		}
	}
	h.respondChatHistory(w, r, scope.sessionID, page, err)
}

// chatMessageHistory reads a chat session's own stored transcript (chat_message)
// as a channel.HistoryPage, oldest-first, honoring the shared ?limit / ?before
// paging contract. It backs `multica chat history` for sessions with no IM
// channel (web chat, Feishu, WeCom, DingTalk), whose history lives only in
// Multica — there is no platform to read back. It pages through the same
// (created_at, id) cursor the frontend's message list uses, so an agent can walk
// a long session back without re-reading the recent window each time.
func (h *Handler) chatMessageHistory(r *http.Request, scope chatHistoryScope) (channel.HistoryPage, error) {
	limit := clampTranscriptLimit(parseHistoryLimit(r.URL.Query().Get("limit")))
	beforeCreatedAt, beforeID := parseTranscriptCursor(r.URL.Query().Get("before"))
	var messages []db.ChatMessage
	var err error
	if scope.contextRevision.Valid {
		messages, err = h.Queries.ListChatMessagesPageForChannelContext(r.Context(), db.ListChatMessagesPageForChannelContextParams{
			ChatSessionID: scope.sessionID, ChannelContextRevision: scope.contextRevision,
			PageLimit: int32(limit), BeforeCreatedAt: beforeCreatedAt, BeforeID: beforeID,
		})
	} else {
		messages, err = h.Queries.ListChatMessagesPage(r.Context(), db.ListChatMessagesPageParams{
			ChatSessionID: scope.sessionID, Limit: int32(limit),
			BeforeCreatedAt: beforeCreatedAt, BeforeID: beforeID,
		})
	}
	if err != nil {
		return channel.HistoryPage{}, err
	}
	// ListChatMessagesPage returns newest-first; the channel contract is
	// oldest-first, so emit the rows in reverse.
	out := make([]channel.HistoryMessage, 0, len(messages))
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		role := channel.HistoryRoleUser
		if m.Role == "assistant" {
			role = channel.HistoryRoleAssistant
		}
		out = append(out, channel.HistoryMessage{
			ID:     uuidToString(m.ID),
			Role:   role,
			Text:   m.Content,
			Author: transcriptAuthor(role),
			TS:     m.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
		})
	}
	// Name the platform the transcript came from. HistoryPage.ChannelType is
	// documented as empty ONLY for a session bound to no channel, so leaving it
	// unset here would tell a Feishu/WeCom/DingTalk agent it is in a web-only
	// chat — and would disagree with the empty-read path below, which already
	// reports the bound platform for the very same session.
	channelType, err := h.sessionChannelType(r.Context(), scope.sessionID)
	if err != nil {
		return channel.HistoryPage{}, fmt.Errorf("%w: %w", errChannelBindingRead, err)
	}
	page := channel.HistoryPage{ChannelType: channelType, Messages: out}
	// Advertise a cursor when a full page came back, so the agent can page to
	// older messages (mirrors the Slack reader's "more may exist" signal).
	if len(messages) == limit && len(out) > 0 {
		oldest := messages[len(messages)-1]
		page.NextCursor = transcriptCursor(oldest.CreatedAt.Time, oldest.ID)
	}
	return page, nil
}

// Transcript paging bounds, mirroring the Slack reader's clamp so an agent
// cannot dump a long session's whole transcript into its context.
const (
	defaultTranscriptLimit = 30
	maxTranscriptLimit     = 50
)

func clampTranscriptLimit(n int) int {
	if n <= 0 {
		return defaultTranscriptLimit
	}
	if n > maxTranscriptLimit {
		return maxTranscriptLimit
	}
	return n
}

// transcriptCursor encodes a (created_at, id) pair into the opaque ?before
// cursor the channel contract uses. The transcript pages by the same
// (created_at, id) tuple as the frontend's message list, so the cursor must
// carry both halves; RFC3339Nano keeps the timestamp lossless and readable to
// an agent that inspects it.
func transcriptCursor(createdAt time.Time, id pgtype.UUID) string {
	return createdAt.UTC().Format(time.RFC3339Nano) + "|" + uuidToString(id)
}

// parseTranscriptCursor splits a ?before cursor back into the (created_at, id)
// tuple ListChatMessagesPage pages by. A missing or malformed cursor returns
// zero values so the read starts at the most recent messages.
func parseTranscriptCursor(before string) (pgtype.Timestamptz, pgtype.UUID) {
	ts, id, ok := strings.Cut(before, "|")
	if !ok {
		return pgtype.Timestamptz{}, pgtype.UUID{}
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}
	}
	uid, err := util.ParseUUID(id)
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}
	}
	return pgtype.Timestamptz{Time: t, Valid: true}, uid
}

// transcriptAuthor labels a chat_message row with the channel vocabulary
// ("Bot" / "User") rather than the raw role string, so an agent reading the
// transcript sees the same author kinds as the Slack path instead of literal
// "user" / "assistant".
func transcriptAuthor(role channel.HistoryRole) string {
	if role == channel.HistoryRoleAssistant {
		return "Bot"
	}
	return "User"
}

// chatRoomHistory reads a group-chat room's own message log as the same
// channel.HistoryPage shape `multica chat history` returns for a chat session.
// Legacy runtimes receive `chat_session_id = room_id` on the claim while the
// stored task has no chat_session_id, so their continuity notice points at
// `multica chat history`; serving the room's messages here makes that command
// return a real history instead of "this task is not a chat task". Messages are
// oldest-first and paged by room sequence (`?limit` + `?before=<sequence>`).
func (h *Handler) chatRoomHistory(r *http.Request, scope chatHistoryScope) (channel.HistoryPage, error) {
	limit := clampTranscriptLimit(parseHistoryLimit(r.URL.Query().Get("limit")))
	beforeSequence := parseRoomHistoryCursor(r.URL.Query().Get("before"))
	var messages []db.ChatRoomMessage
	var err error
	if beforeSequence > 0 {
		messages, err = h.Queries.ListChatRoomMessagesBefore(r.Context(), scope.roomID, beforeSequence, limit)
	} else {
		messages, err = h.Queries.ListChatRoomMessagesRecent(r.Context(), scope.roomID, limit)
	}
	if err != nil {
		return channel.HistoryPage{}, err
	}
	room, err := h.Queries.GetChatRoom(r.Context(), scope.roomID)
	if err != nil {
		return channel.HistoryPage{}, err
	}
	out := make([]channel.HistoryMessage, 0, len(messages))
	for _, m := range messages {
		out = append(out, roomHistoryMessage(r.Context(), h, m))
	}
	page := channel.HistoryPage{
		ChannelID:   uuidToString(room.ID),
		ChannelName: room.Title,
		ChannelType: "room",
		Messages:    out,
	}
	if len(messages) == limit && len(out) > 0 {
		page.NextCursor = strconv.FormatInt(messages[0].Sequence, 10)
	}
	return page, nil
}

// parseRoomHistoryCursor decodes the opaque ?before cursor for room history. A
// missing or malformed cursor returns 0, which starts at the most recent page.
func parseRoomHistoryCursor(before string) int64 {
	seq, err := strconv.ParseInt(strings.TrimSpace(before), 10, 64)
	if err != nil || seq <= 0 {
		return 0
	}
	return seq
}

// roomHistoryMessage maps a chat_room_message row onto the unified channel
// history vocabulary so the old daemon sees the same shape as a chat transcript.
func roomHistoryMessage(ctx context.Context, h *Handler, m db.ChatRoomMessage) channel.HistoryMessage {
	role := channel.HistoryRoleUser
	author := "User"
	switch m.SenderType {
	case "agent":
		role = channel.HistoryRoleAssistant
		author = "Bot"
		if m.SenderID.Valid {
			if agent, err := h.Queries.GetAgent(ctx, m.SenderID); err == nil && strings.TrimSpace(agent.Name) != "" {
				author = agent.Name
			}
		}
	case "system":
		author = "System"
	case "member":
		if m.SenderID.Valid {
			if user, err := h.Queries.GetUser(ctx, m.SenderID); err == nil && strings.TrimSpace(user.Name) != "" {
				author = user.Name
			}
		}
	}
	return channel.HistoryMessage{
		ID:       uuidToString(m.ID),
		Author:   author,
		AuthorID: uuidToString(m.SenderID),
		Role:     role,
		Text:     m.Content,
		TS:       m.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
	}
}

// GetChatThread serves `multica chat thread [id]` — one thread's messages. With
// ?id it reads that specific thread; without, the thread the session is in. The
// channel stays server-pinned to the session, so the id is only a within-channel
// locator.
func (h *Handler) GetChatThread(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.chatHistorySession(w, r)
	if !ok {
		return
	}
	if scope.roomID.Valid {
		writeError(w, http.StatusBadRequest, "group chat rooms do not have chat threads; use `multica chat history` or `multica room history`")
		return
	}
	if h.SlackHistory == nil {
		h.writeNoChannelIntegration(w)
		return
	}
	threadID := r.URL.Query().Get("id")
	page, err := h.SlackHistory.Thread(r.Context(), scope.sessionID, threadID, scope.historyOptions(r))
	h.respondChatHistory(w, r, scope.sessionID, page, err)
}

// chatHistorySession authorizes the request and returns the caller's own chat
// session. It is authorized by the task-scoped token alone: the auth middleware
// deletes client-supplied X-Actor-Source / X-Agent-ID / X-Task-ID from every
// request and re-stamps them only on the mat_ branch (MUL-3428), so a normal
// JWT / mul_ PAT arrives here carrying no task context at all.
//
// The actor check stays anyway, and stays load-bearing: this endpoint returns
// another member's chat history if its task binding is ever wrong, so it names
// the credential it requires rather than inheriting that guarantee silently
// from a middleware two layers away.
type chatHistoryScope struct {
	sessionID       pgtype.UUID
	roomID          pgtype.UUID // set instead of sessionID for legacy group-chat room tasks
	contextRevision pgtype.Int8
	historyStart    string
	historyEnd      string
	boundaryPending bool
}

func (s chatHistoryScope) historyOptions(r *http.Request) channel.HistoryOptions {
	opts := historyOptionsFrom(r)
	opts.BoundaryPending = s.boundaryPending
	opts.After = s.historyStart
	opts.Until = s.historyEnd
	if s.contextRevision.Valid {
		opts.ContextRevision = s.contextRevision.Int64
	}
	return opts
}

func (h *Handler) chatHistorySession(w http.ResponseWriter, r *http.Request) (chatHistoryScope, bool) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "chat history is only available from within an agent task")
		return chatHistoryScope{}, false
	}
	taskIDHeader := r.Header.Get("X-Task-ID")
	if taskIDHeader == "" {
		writeError(w, http.StatusBadRequest, "missing task context")
		return chatHistoryScope{}, false
	}
	taskUUID, err := util.ParseUUID(taskIDHeader)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid task id")
		return chatHistoryScope{}, false
	}
	task, err := h.Queries.GetAgentTask(r.Context(), taskUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "task not found")
		return chatHistoryScope{}, false
	}
	if !task.ChatSessionID.Valid {
		return h.chatRoomHistoryScope(w, r, task)
	}
	// Defense in depth: load the session and confirm it lives in the token's
	// stamped workspace. The token→task binding already guarantees the agent can
	// only reach its own task; this makes a future wiring regression fail closed.
	session, err := h.Queries.GetChatSession(r.Context(), task.ChatSessionID)
	if err != nil {
		writeError(w, http.StatusNotFound, "chat session not found")
		return chatHistoryScope{}, false
	}
	if ws := ctxWorkspaceID(r.Context()); ws != "" && uuidToString(session.WorkspaceID) != ws {
		writeError(w, http.StatusForbidden, "chat session does not belong to this workspace")
		return chatHistoryScope{}, false
	}
	scope := chatHistoryScope{sessionID: task.ChatSessionID, contextRevision: task.ChannelContextRevision}
	if task.ChannelContextRevision.Valid {
		generation, err := h.Queries.GetChannelChatContextGeneration(r.Context(), db.GetChannelChatContextGenerationParams{
			ChatSessionID: task.ChatSessionID, Revision: task.ChannelContextRevision.Int64,
		})
		if err != nil {
			writeError(w, http.StatusNotFound, "chat context generation not found")
			return chatHistoryScope{}, false
		}
		scope.historyStart = generation.HistoryStartMessageID.String
		scope.historyEnd = generation.HistoryEndMessageID.String
		scope.boundaryPending = generation.HistoryBoundaryPending
	}
	return scope, true
}

// chatRoomHistoryScope authorizes a group-chat room task that has no
// chat_session_id (the legacy runtime compatibility path). The task's own
// room_task link, or the server-stamped chat_room_id in its context, selects
// the room; the request cannot name a room, and membership is verified so a
// stale context value can never read another room.
func (h *Handler) chatRoomHistoryScope(w http.ResponseWriter, r *http.Request, task db.AgentTaskQueue) (chatHistoryScope, bool) {
	ctx := r.Context()
	roomID, ok := h.chatHistoryRoomIDForTask(w, r, task)
	if !ok {
		return chatHistoryScope{}, false
	}
	room, err := h.Queries.GetChatRoom(ctx, roomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "chat room not found")
		return chatHistoryScope{}, false
	}
	if ws := ctxWorkspaceID(ctx); ws != "" && uuidToString(room.WorkspaceID) != ws {
		writeError(w, http.StatusForbidden, "chat room does not belong to this workspace")
		return chatHistoryScope{}, false
	}
	if _, err := h.Queries.GetChatRoomMember(ctx, room.ID, task.AgentID); err != nil {
		writeError(w, http.StatusForbidden, "not a member of this chat room")
		return chatHistoryScope{}, false
	}
	return chatHistoryScope{roomID: room.ID}, true
}

// chatHistoryRoomIDForTask resolves which room belongs to this agent task. The
// room_task row is authoritative; a task with no such row may still carry the
// server-stamped chat_room_id context field. Internal maintenance tasks are
// rejected like any other non-chat task.
func (h *Handler) chatHistoryRoomIDForTask(w http.ResponseWriter, r *http.Request, task db.AgentTaskQueue) (pgtype.UUID, bool) {
	roomTask, err := h.Queries.GetChatRoomTaskByAgentTaskID(r.Context(), task.ID)
	switch {
	case err == nil:
		if service.IsInternalChatRoomKind(roomTask.Kind) {
			writeError(w, http.StatusBadRequest, "this task is not a chat task")
			return pgtype.UUID{}, false
		}
		return roomTask.RoomID, true
	case errors.Is(err, pgx.ErrNoRows):
		roomID, internal := chatRoomIDFromTaskContext(task.Context)
		if internal {
			writeError(w, http.StatusBadRequest, "this task is not a chat task")
			return pgtype.UUID{}, false
		}
		if roomID.Valid {
			return roomID, true
		}
		writeError(w, http.StatusBadRequest, "this task is not a chat task")
		return pgtype.UUID{}, false
	default:
		slog.Error("chat history: load room task failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve task room")
		return pgtype.UUID{}, false
	}
}

// chatRoomIDFromTaskContext parses chat_room_id (and the internal marker) out
// of agent_task_queue.context. The bool reports whether the task is an internal
// room maintenance task, which chat history must not expose.
func chatRoomIDFromTaskContext(raw []byte) (pgtype.UUID, bool) {
	if len(raw) == 0 {
		return pgtype.UUID{}, false
	}
	var ctx struct {
		ChatRoomID   string `json:"chat_room_id"`
		InternalKind string `json:"internal_kind"`
	}
	if err := json.Unmarshal(raw, &ctx); err != nil {
		return pgtype.UUID{}, false
	}
	if strings.TrimSpace(ctx.InternalKind) != "" {
		return pgtype.UUID{}, true
	}
	id, err := util.ParseUUID(strings.TrimSpace(ctx.ChatRoomID))
	if err != nil {
		return pgtype.UUID{}, false
	}
	return id, false
}

// respondChatHistory writes the shared response: a note (200) when the session
// is not channel-backed, a 502 on a real read failure, the page otherwise.
func (h *Handler) respondChatHistory(w http.ResponseWriter, r *http.Request, sessionID pgtype.UUID, page channel.HistoryPage, err error) {
	if err != nil {
		if errors.Is(err, slack.ErrNoSlackSession) {
			// One read of the binding, two derived fields. Reading it twice
			// lets an archive land between them and produce a response whose
			// channel_type names a platform while its note says there is no
			// channel.
			channelType, bindingErr := h.sessionChannelType(r.Context(), sessionID)
			if bindingErr != nil {
				slog.Error("chat session channel binding read failed", append(logger.RequestAttrs(r),
					"error", bindingErr, "chat_session_id", uuidToString(sessionID))...)
				writeError(w, http.StatusInternalServerError, "failed to read chat session channel binding")
				return
			}
			writeJSON(w, http.StatusOK, ChatChannelHistoryResponse{
				ChannelType: channelType,
				Messages:    []channel.HistoryMessage{},
				Note:        noHistoryNote(channelType),
			})
			return
		}
		if errors.Is(err, errChannelBindingRead) {
			slog.Error("chat session channel binding read failed", append(logger.RequestAttrs(r),
				"error", err, "chat_session_id", uuidToString(sessionID))...)
			writeError(w, http.StatusInternalServerError, "failed to read chat session channel binding")
			return
		}
		slog.Error("chat channel history read failed", append(logger.RequestAttrs(r),
			"error", err, "chat_session_id", uuidToString(sessionID))...)
		writeError(w, http.StatusBadGateway, "failed to read channel history")
		return
	}
	messages := page.Messages
	if messages == nil {
		messages = []channel.HistoryMessage{}
	}
	writeJSON(w, http.StatusOK, ChatChannelHistoryResponse{
		ChannelType: page.ChannelType,
		ChannelID:   page.ChannelID,
		ChannelName: page.ChannelName,
		Permalink:   page.Permalink,
		ThreadID:    page.ThreadID,
		Messages:    messages,
		NextCursor:  page.NextCursor,
	})
}

func (h *Handler) writeNoChannelIntegration(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, ChatChannelHistoryResponse{
		Messages: []channel.HistoryMessage{},
		Note:     "No chat channel integration is configured on this server.",
	})
}

// historyOptionsFrom reads the shared ?limit / ?before paging params.
func historyOptionsFrom(r *http.Request) channel.HistoryOptions {
	return channel.HistoryOptions{
		Limit:  parseHistoryLimit(r.URL.Query().Get("limit")),
		Before: r.URL.Query().Get("before"),
	}
}

// parseHistoryLimit reads the ?limit query param, ignoring junk (the reader
// clamps the range). 0 means "use the reader's default".
func parseHistoryLimit(raw string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// noHistoryNote explains an empty read in terms the agent can act on. It is a
// pure function of the channel type its caller already resolved, so the note
// and the response's channel_type cannot disagree.
//
// The reader is Slack-only, so every other platform lands here — and the note
// said "this conversation is not connected to a chat channel", which for a
// WeCom, Lark or DingTalk session is simply false. An agent told it is in a
// web-only conversation reasons differently about who can see its answer than
// one told it is in a group whose backlog it cannot read, and that is a
// difference worth not lying about.
func noHistoryNote(channelType string) string {
	if channelType == "" {
		return "This conversation is not connected to a chat channel, so there is no channel history to read."
	}
	return "This conversation is on " + channelType + ", whose backlog this server cannot read. You can see the messages addressed to you in this session, but not the rest of the room."
}

// errChannelBindingRead marks a transcript read whose MESSAGES were fetched but
// whose channel binding could not be. It is not an upstream channel failure, so
// respondChatHistory answers it like the empty-read path answers the same
// failure — one status code for one cause, whether or not the session happened
// to have messages.
var errChannelBindingRead = errors.New("chat session channel binding read failed")

// sessionChannelType names the platform behind a session, or "" when there is
// none. Channel-agnostic on purpose: a per-platform lookup here would go blind
// the next time a channel is added, which is exactly how the note above came
// to be wrong.
//
// Only "no such row" means "no channel". Any other failure is us being unable
// to tell, and answering "" there hands the agent the very note this change
// removes — a WeCom or Lark session told it is web-only, on a 200, because a
// connection blipped. The caller reports that rather than guessing, the same
// way the archive path refuses to guess about the same read.
func (h *Handler) sessionChannelType(ctx context.Context, sessionID pgtype.UUID) (string, error) {
	if h.Queries == nil || !sessionID.Valid {
		return "", nil
	}
	binding, err := h.Queries.GetChannelChatSessionBindingBySessionAny(ctx, sessionID)
	switch {
	case err == nil:
		return binding.ChannelType, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	default:
		return "", err
	}
}
