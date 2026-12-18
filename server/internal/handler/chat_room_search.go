package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	chatRoomSearchDefaultLimit = 50
	chatRoomSearchMaxLimit     = 200
	chatRoomSnippetRadius      = 60
)

type chatRoomSearchParams struct {
	Query          string
	SenderType     string
	SenderID       pgtype.UUID
	From           pgtype.Timestamptz
	To             pgtype.Timestamptz
	TaskID         pgtype.UUID
	MessageKind    string
	BeforeSequence int64
	AfterSequence  int64
	Limit          int
}

type ChatRoomMessageSearchResult struct {
	ChatRoomMessageResponse
	SenderName string `json:"sender_name,omitempty"`
	Snippet    string `json:"snippet,omitempty"`
}

// chatRoomQueryHasSearchFilters reports whether the query asks for a filtered
// history search rather than the plain cursor history used by older clients.
func chatRoomQueryHasSearchFilters(q url.Values) bool {
	for _, key := range []string{
		"q", "query", "from", "to", "sender", "sender_type", "sender_id",
		"task_id", "kind", "message_kind", "message_kind",
	} {
		if strings.TrimSpace(q.Get(key)) != "" {
			return true
		}
	}
	return false
}

func parseChatRoomSearchTime(raw string, endOfDay bool) (pgtype.Timestamptz, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return pgtype.Timestamptz{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return pgtype.Timestamptz{Time: t.UTC(), Valid: true}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return pgtype.Timestamptz{Time: t.UTC(), Valid: true}, nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		if endOfDay {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		return pgtype.Timestamptz{Time: t.UTC(), Valid: true}, nil
	}
	return pgtype.Timestamptz{}, errors.New("invalid time")
}

func normalizeRoomMessageKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "all":
		return ""
	case "chat", "message":
		return "message"
	case "assignment", "assign", "task":
		return "assignment"
	case "reply", "followup", "follow_up":
		return "reply"
	case "system":
		return "system"
	case "approval":
		return "approval"
	case "result":
		return "result"
	default:
		return strings.ToLower(strings.TrimSpace(kind))
	}
}

// resolveChatRoomSender turns the friendly sender filter (member/agent/system,
// 大王, an agent name, or a UUID) into sender_type/sender_id constrained to
// this room's members so it can never match another room's participant.
func (h *Handler) resolveChatRoomSender(ctx context.Context, room db.ChatRoom, raw string, params *chatRoomSearchParams) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	lower := strings.ToLower(raw)
	switch lower {
	case "member", "human", "user", "大王", "me", "真人":
		params.SenderType = "member"
		return nil
	case "system", "系统":
		params.SenderType = "system"
		return nil
	}
	if id, err := util.ParseUUID(raw); err == nil {
		if id == room.CreatorID {
			params.SenderType = "member"
			params.SenderID = id
			return nil
		}
		members, merr := h.Queries.ListChatRoomMembers(ctx, room.ID)
		if merr == nil {
			for _, m := range members {
				if m.AgentID == id {
					params.SenderType = "agent"
					params.SenderID = id
					return nil
				}
			}
		}
		params.SenderID = id
		return nil
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return err
	}
	var matched []db.ChatRoomMember
	for _, m := range members {
		agent, aerr := h.Queries.GetAgent(ctx, m.AgentID)
		if aerr != nil {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(agent.Name))
		if name == lower || strings.Contains(name, lower) {
			matched = append(matched, m)
		}
	}
	if len(matched) == 1 {
		params.SenderType = "agent"
		params.SenderID = matched[0].AgentID
		return nil
	}
	return errors.New("unknown sender")
}

func (h *Handler) parseChatRoomSearchParams(ctx context.Context, room db.ChatRoom, q url.Values) (chatRoomSearchParams, error) {
	var p chatRoomSearchParams
	p.Query = strings.TrimSpace(q.Get("q"))
	if p.Query == "" {
		p.Query = strings.TrimSpace(q.Get("query"))
	}
	p.SenderType = strings.TrimSpace(strings.ToLower(q.Get("sender_type")))
	if raw := strings.TrimSpace(q.Get("sender_id")); raw != "" {
		id, err := util.ParseUUID(raw)
		if err != nil {
			return p, errors.New("invalid sender_id")
		}
		p.SenderID = id
	}
	if raw := strings.TrimSpace(q.Get("sender")); raw != "" {
		if err := h.resolveChatRoomSender(ctx, room, raw, &p); err != nil {
			return p, err
		}
	}
	if p.SenderType != "" && p.SenderType != "member" && p.SenderType != "agent" && p.SenderType != "system" {
		return p, errors.New("invalid sender_type")
	}
	var err error
	if p.From, err = parseChatRoomSearchTime(q.Get("from"), false); err != nil {
		return p, errors.New("invalid from")
	}
	if p.To, err = parseChatRoomSearchTime(q.Get("to"), true); err != nil {
		return p, errors.New("invalid to")
	}
	if raw := strings.TrimSpace(q.Get("task_id")); raw != "" {
		id, err := util.ParseUUID(raw)
		if err != nil {
			return p, errors.New("invalid task_id")
		}
		p.TaskID = id
	}
	kindRaw := strings.TrimSpace(q.Get("message_kind"))
	if kindRaw == "" {
		kindRaw = strings.TrimSpace(q.Get("kind"))
	}
	p.MessageKind = normalizeRoomMessageKind(kindRaw)
	if p.MessageKind == "result" {
		p.MessageKind = "message"
		if p.SenderType == "" {
			p.SenderType = "agent"
		}
	}
	if raw := strings.TrimSpace(q.Get("before_sequence")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return p, errors.New("invalid before_sequence")
		}
		p.BeforeSequence = v
	}
	if raw := strings.TrimSpace(q.Get("after_sequence")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return p, errors.New("invalid after_sequence")
		}
		p.AfterSequence = v
	}
	p.Limit = chatRoomSearchDefaultLimit
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > chatRoomSearchMaxLimit {
			return p, errors.New("invalid limit")
		}
		p.Limit = v
	}
	return p, nil
}

func roomSearchSnippet(content, query string, radius int) string {
	runes := []rune(content)
	if len(runes) == 0 {
		return ""
	}
	qRunes := []rune(strings.TrimSpace(query))
	if len(qRunes) == 0 {
		if len(runes) <= radius*2 {
			return content
		}
		return string(runes[:radius*2]) + "…"
	}
	lowerContent := strings.ToLower(content)
	lowerQuery := strings.ToLower(string(qRunes))
	byteIdx := strings.Index(lowerContent, lowerQuery)
	matchRune := 0
	if byteIdx > 0 {
		matchRune = utf8.RuneCountInString(content[:byteIdx])
	}
	start := matchRune - radius
	if start < 0 {
		start = 0
	}
	end := matchRune + len(qRunes) + radius
	if end > len(runes) {
		end = len(runes)
	}
	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet = snippet + "…"
	}
	return snippet
}

func (h *Handler) searchChatRoomMessages(ctx context.Context, room db.ChatRoom, params chatRoomSearchParams) ([]ChatRoomMessageSearchResult, bool, map[string]any, error) {
	rows, err := h.Queries.SearchChatRoomMessages(ctx, db.SearchChatRoomMessagesParams{
		RoomID:         room.ID,
		Query:          params.Query,
		SenderType:     params.SenderType,
		SenderID:       params.SenderID,
		From:           params.From,
		To:             params.To,
		TaskID:         params.TaskID,
		MessageKind:    params.MessageKind,
		BeforeSequence: params.BeforeSequence,
		AfterSequence:  params.AfterSequence,
		Limit:          params.Limit + 1,
	})
	if err != nil {
		return nil, false, nil, err
	}
	hasMore := false
	if len(rows) > params.Limit {
		hasMore = true
		rows = rows[:params.Limit]
	}
	ids := make([]pgtype.UUID, len(rows))
	for i, m := range rows {
		ids[i] = m.ID
	}
	atts := h.groupChatRoomAttachments(ctx, uuidToString(room.WorkspaceID), ids)
	results := make([]ChatRoomMessageSearchResult, 0, len(rows))
	for _, m := range rows {
		resp := chatRoomMessageToResponseWithAttachments(m, atts[uuidToString(m.ID)])
		item := ChatRoomMessageSearchResult{
			ChatRoomMessageResponse: resp,
			Snippet:                 roomSearchSnippet(m.Content, params.Query, chatRoomSnippetRadius),
		}
		if m.SenderType == "agent" && m.SenderID.Valid {
			if agent, aerr := h.Queries.GetAgent(ctx, m.SenderID); aerr == nil {
				item.SenderName = agent.Name
			}
		}
		results = append(results, item)
	}
	extra := map[string]any{
		"has_more": hasMore,
		"limit":    params.Limit,
	}
	if len(results) > 0 {
		last := results[len(results)-1]
		if params.AfterSequence > 0 && params.BeforeSequence == 0 {
			extra["next_after_sequence"] = last.Sequence
		} else {
			extra["next_before_sequence"] = last.Sequence
		}
	}
	return results, hasMore, extra, nil
}

// SearchChatRoomMessages serves GET /api/chat/rooms/{roomId}/messages/search.
// It reuses humanRoomAccess so only the room owner can search, and every SQL
// predicate is scoped by room_id.
func (h *Handler) SearchChatRoomMessages(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	params, err := h.parseChatRoomSearchParams(r.Context(), room, r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	results, _, extra, err := h.searchChatRoomMessages(r.Context(), room, params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to search chat room messages")
		return
	}
	extra["results"] = results
	writeJSON(w, http.StatusOK, extra)
}

// appendRoomHistorySearchContext keeps the agent history response compatible:
// existing consumers still read `messages`, `memories` and `summary`.
func (h *Handler) appendRoomHistorySearchContext(ctx context.Context, room db.ChatRoom, payload map[string]any, results []ChatRoomMessageSearchResult) {
	msgs := make([]ChatRoomMessageResponse, 0, len(results))
	for _, item := range results {
		msgs = append(msgs, item.ChatRoomMessageResponse)
	}
	payload["results"] = results
	payload["messages"] = msgs
	memories, _ := h.Queries.ListChatRoomMemories(ctx, room.ID)
	memTexts := make([]string, 0, len(memories))
	for _, m := range memories {
		memTexts = append(memTexts, m.Text)
	}
	payload["memories"] = memTexts
	var summary string
	if s, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil {
		summary = s.Content
	}
	payload["summary"] = summary
}

// jsonRawOrNull is a tiny helper used by tests/response assembly.
func jsonRawOrNull(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
