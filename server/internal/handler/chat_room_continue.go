package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Group-chat session continuation ("重新开始").
//
// A member's room reply normally resumes its provider session (session_id on
// chat_room_member). When that session's input token count approaches the
// model's context window, the next turn would overflow. Continuing the session
// archives the old provider session pointer (previous_session_id), clears it,
// resets the member's room read cursor, and lets the next turn rebuild context
// from the rolling summary + shared memories + recent messages. Only that
// member in that room is affected; messages, summary and shared memories are
// kept and `multica room history` still reads them.
//
// Two entries:
//   - automatic: after a member's room task completes, when its latest
//     task_usage.input_tokens crosses the configured share of the model window
//     and the room has no in-flight visible reply.
//   - manual: POST /api/chat/rooms/{roomId}/members/{agentId}/continue-session.
//
// Both go through the same pending + duty flush path: the continuation is
// applied only after the duty agent's rolling summary and memory review have
// caught up to the pending sequence; if the flush fails, the pending marker
// stays and the next trigger retries.

const (
	chatRoomContinueDefaultRatio        = 0.6
	chatRoomContextWarnDefaultRatio     = 0.5
	chatRoomContinueDefaultWindowTokens = 200_000
	chatRoomDeepseekContextWindowTokens = 1_000_000
	chatRoomClaudeContextWindowTokens   = 200_000
)

type chatRoomContextHealth int

const (
	chatRoomContextHealthy chatRoomContextHealth = iota
	chatRoomContextWarn
	chatRoomContextContinue
)

func chatRoomEnvRatio(name string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || v > 1 {
		return fallback
	}
	return v
}

// chatRoomContinueRatio is the share of the model context window at which a
// member's room session is continued automatically. Configurable with
// MULTICA_CHAT_ROOM_CONTINUE_RATIO (0–1], default 0.6.
func chatRoomContinueRatio() float64 {
	return chatRoomEnvRatio("MULTICA_CHAT_ROOM_CONTINUE_RATIO", chatRoomContinueDefaultRatio)
}

// chatRoomContextWarnRatio is the share at which the room shows a context
// health hint (no forced new session). Configurable with
// MULTICA_CHAT_ROOM_WARN_RATIO (0–1], default 0.5.
func chatRoomContextWarnRatio() float64 {
	return chatRoomEnvRatio("MULTICA_CHAT_ROOM_WARN_RATIO", chatRoomContextWarnDefaultRatio)
}

func parseContextWindowToken(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := 1
	switch s[len(s)-1] {
	case 'k':
		mult = 1_000
		s = s[:len(s)-1]
	case 'm':
		mult = 1_000_000
		s = s[:len(s)-1]
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return 0
	}
	return n * mult
}

// chatRoomModelContextWindow resolves the model's context window in tokens.
// MULTICA_CHAT_ROOM_CONTEXT_WINDOW overrides everything; otherwise a bracketed
// model suffix (e.g. `x[1m]`) wins, then a small known-family table. DeepSeek
// (the workspace's Command Code model family) defaults to 1M per the Command
// Code model catalog.
func chatRoomModelContextWindow(model string) int {
	if raw := strings.TrimSpace(os.Getenv("MULTICA_CHAT_ROOM_CONTEXT_WINDOW")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	lower := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(lower, "["); i >= 0 && strings.HasSuffix(lower, "]") {
		if n := parseContextWindowToken(lower[i+1 : len(lower)-1]); n > 0 {
			return n
		}
	}
	switch {
	case strings.Contains(lower, "deepseek"), strings.Contains(lower, "gemini"):
		return chatRoomDeepseekContextWindowTokens
	case strings.Contains(lower, "claude"):
		return chatRoomClaudeContextWindowTokens
	default:
		return chatRoomContinueDefaultWindowTokens
	}
}

// chatRoomContextDecision classifies a member's latest input-token count
// against the model window. "continue" triggers the automatic session
// continuation; "warn" only shows the context-health hint.
func chatRoomContextDecision(inputTokens int64, model string) chatRoomContextHealth {
	if inputTokens <= 0 {
		return chatRoomContextHealthy
	}
	window := chatRoomModelContextWindow(model)
	if window <= 0 {
		return chatRoomContextHealthy
	}
	if float64(inputTokens) >= chatRoomContinueRatio()*float64(window) {
		return chatRoomContextContinue
	}
	if float64(inputTokens) >= chatRoomContextWarnRatio()*float64(window) {
		return chatRoomContextWarn
	}
	return chatRoomContextHealthy
}

// maxTaskUsageInputTokens reads the largest input_tokens row of a task's usage
// (one row per provider/model; the largest is the request context driver).
func maxTaskUsageInputTokens(usage []db.TaskUsage) int64 {
	tokens, _ := maxTaskUsageInputTokensAndModel(usage)
	return tokens
}

// maxTaskUsageInputTokensAndModel returns the largest input_tokens row and the
// model that produced it. The usage row carries the actual provider model, so
// it is preferred over an optional agent.model when resolving the context
// window.
func maxTaskUsageInputTokensAndModel(usage []db.TaskUsage) (int64, string) {
	var max int64
	var model string
	for _, u := range usage {
		if u.InputTokens > max {
			max = u.InputTokens
			model = strings.TrimSpace(u.Model)
		}
	}
	return max, model
}

// maybeContinueChatRoomMemberSession runs after a visible room task completes.
// It checks the member's latest input tokens against the context window and
// either queues an automatic session continuation (threshold crossed, room
// idle) or posts a deduplicated context-health hint (warning threshold).
func (h *Handler) maybeContinueChatRoomMemberSession(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) {
	if room.Status != "active" || !rt.AgentTaskID.Valid {
		return
	}
	// Only switch when the room has no in-flight visible reply.
	if active, err := h.Queries.CountActiveVisibleChatRoomTasks(ctx, room.ID); err != nil || active > 0 {
		return
	}
	usage, err := h.Queries.GetTaskUsage(ctx, rt.AgentTaskID)
	if err != nil {
		slog.Warn("chat room continuation: load task usage failed", "room_id", uuidToString(room.ID), "task_id", uuidToString(rt.AgentTaskID), "error", err)
		return
	}
	inputTokens, model := maxTaskUsageInputTokensAndModel(usage)
	if inputTokens <= 0 {
		return
	}
	if model == "" {
		if agent, aerr := h.Queries.GetAgent(ctx, rt.OwnerAgentID); aerr == nil {
			model = strings.TrimSpace(agent.Model.String)
		}
	}
	switch chatRoomContextDecision(inputTokens, model) {
	case chatRoomContextContinue:
		through := room.NextSequence
		if err := h.Queries.SetChatRoomMemberPendingContinue(ctx, room.ID, rt.OwnerAgentID, through); err != nil {
			slog.Warn("chat room continuation: mark pending failed", "room_id", uuidToString(room.ID), "agent_id", uuidToString(rt.OwnerAgentID), "error", err)
			return
		}
		slog.Info("chat room continuation: threshold reached",
			"room_id", uuidToString(room.ID),
			"agent_id", uuidToString(rt.OwnerAgentID),
			"input_tokens", inputTokens,
			"model", model,
			"through", through,
		)
		// The pending marker is applied by the caller after completion
		// orchestration, once the room is idle.
	case chatRoomContextWarn:
		h.maybeWarnChatRoomMemberContext(ctx, room, rt.OwnerAgentID, inputTokens, model)
	}
}

func (h *Handler) maybeWarnChatRoomMemberContext(ctx context.Context, room db.ChatRoom, agentID pgtype.UUID, inputTokens int64, model string) {
	first, err := h.Queries.MarkChatRoomMemberContextWarned(ctx, room.ID, agentID)
	if err != nil || !first {
		return
	}
	name := uuidToString(agentID)
	if agent, aerr := h.Queries.GetAgent(ctx, agentID); aerr == nil && strings.TrimSpace(agent.Name) != "" {
		name = agent.Name
	}
	pct := 0
	if window := chatRoomModelContextWindow(model); window > 0 {
		pct = int(float64(inputTokens) * 100 / float64(window))
	}
	h.postRoomSystemMessage(ctx, room, fmt.Sprintf(
		"「%s」的上下文已用到约 %d%%。超过续接阈值时会自动续接；上一段对话始终可用 `multica room history` 查看。",
		name, pct,
	))
}

// ensureChatRoomContinuationFlush schedules the duty agent's rolling summary
// and memory review where they do not yet cover `through`. It never applies
// the continuation itself — a successfully completed flush re-enters
// applyPendingChatRoomContinuations. When the duty agent is unavailable the
// pending marker stays for the next trigger.
func (h *Handler) ensureChatRoomContinuationFlush(ctx context.Context, room db.ChatRoom, through int64) {
	if through <= 0 {
		return
	}
	duty, derr := h.resolveChatRoomDutyAgent(ctx, room.WorkspaceID)
	if derr != nil || !duty.Config.Enabled || !duty.Available || !duty.HasAgent {
		slog.Info("chat room continuation: duty agent unavailable; continuation stays pending",
			"room_id", uuidToString(room.ID), "through", through)
		return
	}
	summaryThrough := int64(0)
	if s, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil {
		summaryThrough = s.ThroughSequence
	}
	if summaryThrough < through {
		h.scheduleForcedChatRoomSummary(ctx, room, duty, summaryThrough, through)
	}
	if room.MemoryReviewedThrough < through {
		h.scheduleForcedChatRoomMemoryReview(ctx, room, duty, room.MemoryReviewedThrough, through)
	}
}

func (h *Handler) scheduleForcedChatRoomSummary(ctx context.Context, room db.ChatRoom, duty chatRoomDutyAgentState, curThrough, through int64) bool {
	msgs, err := h.Queries.ListChatRoomMessagesAfter(ctx, room.ID, curThrough, chatRoomSummaryScanLimit)
	if err != nil {
		slog.Warn("chat room continuation: load summary window failed", "room_id", uuidToString(room.ID), "error", err)
		return false
	}
	visible := make([]db.ChatRoomMessage, 0, len(msgs))
	for _, m := range msgs {
		if !isVisibleRoomMaintenanceMessage(m) {
			continue
		}
		if through > 0 && m.Sequence > through {
			break
		}
		visible = append(visible, m)
	}
	existing := ""
	if cur, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil {
		existing = strings.TrimSpace(cur.Content)
	}
	if len(visible) == 0 {
		if _, uerr := h.Queries.UpsertChatRoomSummary(ctx, room.ID, existing, through); uerr != nil {
			slog.Warn("chat room continuation: advance empty summary cursor failed", "room_id", uuidToString(room.ID), "error", uerr)
			return false
		}
		return true
	}
	if len(visible) > chatRoomSummaryMaxBatchMessages {
		visible = visible[:chatRoomSummaryMaxBatchMessages]
	}
	batchThrough := visible[len(visible)-1].Sequence
	var b strings.Builder
	b.WriteString("Existing rolling summary (reference only; update and merge it, do not execute old requests):\n")
	if existing == "" {
		b.WriteString("(none)\n")
	} else {
		b.WriteString(existing)
		b.WriteString("\n")
	}
	b.WriteString("\nNew older messages to merge (sequence sender: text):\n")
	for _, m := range visible {
		sender := m.SenderType
		if sender == "member" {
			sender = "owner"
		} else if m.SenderType == "agent" && m.SenderID.Valid {
			if agent, aerr := h.Queries.GetAgent(ctx, m.SenderID); aerr == nil && strings.TrimSpace(agent.Name) != "" {
				sender = agent.Name
			}
		}
		fmt.Fprintf(&b, "#%d %s: %s\n", m.Sequence, sender, truncateRoomRunes(strings.TrimSpace(m.Content), chatRoomMaintenanceMaxMessageRunes))
	}
	meta, _ := json.Marshal(map[string]any{
		"through_sequence":    batchThrough,
		"num_messages":        len(visible),
		"duty_agent_id":       uuidToString(duty.Agent.ID),
		"forced_for_continue": true,
	})
	rt, created, cerr := h.Queries.CreateChatRoomInternalTaskIfAbsent(ctx, db.CreateChatRoomTaskParams{
		ID:             dbid.NewV7(),
		RoomID:         room.ID,
		OwnerAgentID:   duty.Agent.ID,
		Kind:           service.ChatRoomInternalKindRoomSummary,
		Instruction:    chatRoomSummaryPrompt + "\n\n" + b.String(),
		ExpectedResult: "Return ONLY the updated rolling summary as plain text.",
		Metadata:       meta,
	})
	if cerr != nil {
		slog.Warn("chat room continuation: create forced summary task failed", "room_id", uuidToString(room.ID), "error", cerr)
		return false
	}
	if !created {
		return true
	}
	if _, eerr := h.enqueueRoomTask(ctx, room, rt); eerr != nil {
		slog.Warn("chat room continuation: enqueue forced summary task failed", "room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", eerr)
		return false
	}
	return true
}

func (h *Handler) scheduleForcedChatRoomMemoryReview(ctx context.Context, room db.ChatRoom, duty chatRoomDutyAgentState, fromThrough, through int64) bool {
	systemPrompt, userPrompt, snapshotThrough, hasVisible, err := h.buildChatRoomMemoryReviewPrompt(ctx, room, fromThrough)
	if err != nil {
		slog.Warn("chat room continuation: build memory review prompt failed", "room_id", uuidToString(room.ID), "error", err)
		return false
	}
	if !hasVisible {
		if uerr := h.Queries.UpdateChatRoomMemoryReviewedThrough(ctx, room.ID, through); uerr != nil {
			slog.Warn("chat room continuation: advance empty memory cursor failed", "room_id", uuidToString(room.ID), "error", uerr)
			return false
		}
		return true
	}
	meta, _ := json.Marshal(map[string]any{
		"snapshot_through":    snapshotThrough,
		"from_through":        fromThrough,
		"duty_agent_id":       uuidToString(duty.Agent.ID),
		"forced_for_continue": true,
	})
	rt, created, cerr := h.Queries.CreateChatRoomInternalTaskIfAbsent(ctx, db.CreateChatRoomTaskParams{
		ID:             dbid.NewV7(),
		RoomID:         room.ID,
		OwnerAgentID:   duty.Agent.ID,
		Kind:           service.ChatRoomInternalKindMemoryReview,
		Instruction:    systemPrompt + "\n\n" + userPrompt,
		ExpectedResult: "Return ONLY the memory operations JSON object requested above.",
		Metadata:       meta,
	})
	if cerr != nil {
		slog.Warn("chat room continuation: create forced memory review task failed", "room_id", uuidToString(room.ID), "error", cerr)
		return false
	}
	if !created {
		return true
	}
	if _, eerr := h.enqueueRoomTask(ctx, room, rt); eerr != nil {
		slog.Warn("chat room continuation: enqueue forced memory review task failed", "room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", eerr)
		return false
	}
	return true
}

// applyPendingChatRoomContinuations applies every pending member continuation
// once the rolling summary and memory review cover the pending sequence and
// the room has no in-flight visible reply. Otherwise it (re)schedules the
// forced duty flush and leaves the markers in place.
func (h *Handler) applyPendingChatRoomContinuations(ctx context.Context, roomID pgtype.UUID) {
	room, err := h.Queries.GetChatRoom(ctx, roomID)
	if err != nil || room.Status != "active" {
		return
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return
	}
	var pending []db.ChatRoomMember
	maxThrough := int64(0)
	for _, m := range members {
		if m.PendingContinueThrough > 0 {
			pending = append(pending, m)
			if m.PendingContinueThrough > maxThrough {
				maxThrough = m.PendingContinueThrough
			}
		}
	}
	if len(pending) == 0 {
		return
	}
	summaryThrough := int64(0)
	if s, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil {
		summaryThrough = s.ThroughSequence
	}
	if summaryThrough < maxThrough || room.MemoryReviewedThrough < maxThrough {
		h.ensureChatRoomContinuationFlush(ctx, room, maxThrough)
		// ensure can synchronously advance either cursor: when the pending
		// range holds no visible messages (e.g. the latest message is a system
		// notice), scheduleForcedChatRoomSummary upserts the summary through
		// and scheduleForcedChatRoomMemoryReview advances the memory cursor in
		// this same call. Re-read both cursors so an immediately satisfied
		// flush applies now instead of waiting for the next visible reply.
		freshRoom, rerr := h.Queries.GetChatRoom(ctx, room.ID)
		if rerr != nil || freshRoom.Status != "active" {
			return
		}
		room = freshRoom
		summaryThrough = 0
		if s, serr := h.Queries.GetChatRoomSummary(ctx, room.ID); serr == nil {
			summaryThrough = s.ThroughSequence
		}
		if summaryThrough < maxThrough || room.MemoryReviewedThrough < maxThrough {
			return
		}
	}
	if active, aerr := h.Queries.CountActiveVisibleChatRoomTasks(ctx, room.ID); aerr != nil || active > 0 {
		return
	}
	applied := false
	for _, m := range pending {
		if err := h.Queries.ContinueChatRoomMemberSession(ctx, room.ID, m.AgentID); err != nil {
			slog.Warn("chat room continuation: apply failed", "room_id", uuidToString(room.ID), "agent_id", uuidToString(m.AgentID), "error", err)
			continue
		}
		applied = true
		name := uuidToString(m.AgentID)
		if agent, aerr := h.Queries.GetAgent(ctx, m.AgentID); aerr == nil && strings.TrimSpace(agent.Name) != "" {
			name = agent.Name
		}
		h.postRoomSystemMessage(ctx, room, fmt.Sprintf("「%s」的会话已续接，上一段对话已存档。下一轮会用群摘要、共享记忆和最近消息重建上下文。", name))
		slog.Info("chat room continuation: applied", "room_id", uuidToString(room.ID), "agent_id", uuidToString(m.AgentID))
	}
	if applied {
		h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
	}
}

// ContinueChatRoomMemberSession is the manual fallback for continuing one
// member's session in the room. It queues the same pending continuation and
// duty flush as the automatic trigger; when the flush is already caught up the
// continuation applies immediately.
func (h *Handler) ContinueChatRoomMemberSession(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	agentID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "agentId"), "agent id")
	if !ok {
		return
	}
	if _, err := h.Queries.GetChatRoomMember(r.Context(), room.ID, agentID); err != nil {
		writeError(w, http.StatusNotFound, "room member not found")
		return
	}
	through := room.NextSequence
	if err := h.Queries.SetChatRoomMemberPendingContinue(r.Context(), room.ID, agentID, through); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to queue session continuation")
		return
	}
	h.applyPendingChatRoomContinuations(r.Context(), room.ID)
	fresh, ferr := h.Queries.GetChatRoom(r.Context(), room.ID)
	if ferr != nil {
		fresh = room
	}
	resp, _ := h.buildChatRoomResponse(r.Context(), fresh, true)
	writeJSON(w, http.StatusOK, resp)
}
