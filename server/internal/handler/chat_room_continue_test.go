package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestChatRoomModelContextWindow(t *testing.T) {
	t.Setenv("MULTICA_CHAT_ROOM_CONTEXT_WINDOW", "")
	cases := []struct {
		model string
		want  int
	}{
		{"commandcode/deepseek/deepseek-v4.1-flash", chatRoomDeepseekContextWindowTokens},
		{"deepseek-v4-pro", chatRoomDeepseekContextWindowTokens},
		{"claude-sonnet-5", chatRoomClaudeContextWindowTokens},
		{"some/unknown-model", chatRoomContinueDefaultWindowTokens},
		{"some/model[1m]", 1_000_000},
		{"some/model[128k]", 128_000},
	}
	for _, tc := range cases {
		if got := chatRoomModelContextWindow(tc.model); got != tc.want {
			t.Errorf("chatRoomModelContextWindow(%q) = %d, want %d", tc.model, got, tc.want)
		}
	}

	t.Setenv("MULTICA_CHAT_ROOM_CONTEXT_WINDOW", "64000")
	if got := chatRoomModelContextWindow("deepseek-v4.1-flash"); got != 64000 {
		t.Errorf("env override: got %d, want 64000", got)
	}
}

func TestChatRoomContextDecision(t *testing.T) {
	t.Setenv("MULTICA_CHAT_ROOM_CONTEXT_WINDOW", "")
	t.Setenv("MULTICA_CHAT_ROOM_CONTINUE_RATIO", "")
	t.Setenv("MULTICA_CHAT_ROOM_WARN_RATIO", "")

	const deepseek = "commandcode/deepseek/deepseek-v4.1-flash" // 1M window
	cases := []struct {
		name   string
		model  string
		tokens int64
		want   chatRoomContextHealth
	}{
		{"below warn", deepseek, 400_000, chatRoomContextHealthy},
		{"warn threshold", deepseek, 500_000, chatRoomContextWarn},
		{"below continue", deepseek, 599_000, chatRoomContextWarn},
		{"continue threshold", deepseek, 600_000, chatRoomContextContinue},
		{"zero tokens", deepseek, 0, chatRoomContextHealthy},
		{"default window warn", "some/unknown", 100_000, chatRoomContextWarn},
		{"default window continue", "some/unknown", 120_000, chatRoomContextContinue},
	}
	for _, tc := range cases {
		if got := chatRoomContextDecision(tc.tokens, tc.model); got != tc.want {
			t.Errorf("%s: decision(%d, %q) = %d, want %d", tc.name, tc.tokens, tc.model, got, tc.want)
		}
	}
}

func TestChatRoomContextDecisionEnvOverrides(t *testing.T) {
	t.Setenv("MULTICA_CHAT_ROOM_CONTEXT_WINDOW", "100000")
	t.Setenv("MULTICA_CHAT_ROOM_CONTINUE_RATIO", "0.8")
	t.Setenv("MULTICA_CHAT_ROOM_WARN_RATIO", "0.3")

	if got := chatRoomContextDecision(29_999, "any"); got != chatRoomContextHealthy {
		t.Errorf("29999 tokens = %d, want healthy", got)
	}
	if got := chatRoomContextDecision(30_000, "any"); got != chatRoomContextWarn {
		t.Errorf("30000 tokens = %d, want warn", got)
	}
	if got := chatRoomContextDecision(80_000, "any"); got != chatRoomContextContinue {
		t.Errorf("80000 tokens = %d, want continue", got)
	}
}

func TestMaxTaskUsageInputTokens(t *testing.T) {
	usage := []db.TaskUsage{
		{InputTokens: 120, Model: "m-a"},
		{InputTokens: 640, Model: " commandcode/deepseek/deepseek-v4.1-flash "},
		{InputTokens: 310, Model: "m-b"},
	}
	if got := maxTaskUsageInputTokens(usage); got != 640 {
		t.Errorf("maxTaskUsageInputTokens = %d, want 640", got)
	}
	if got := maxTaskUsageInputTokens(nil); got != 0 {
		t.Errorf("maxTaskUsageInputTokens(nil) = %d, want 0", got)
	}
	tokens, model := maxTaskUsageInputTokensAndModel(usage)
	if tokens != 640 || model != "commandcode/deepseek/deepseek-v4.1-flash" {
		t.Errorf("maxTaskUsageInputTokensAndModel = (%d, %q), want (640, deepseek model)", tokens, model)
	}
}

// TestContinueChatRoomMemberSessionManual exercises the manual fallback
// endpoint: when the summary/memory cursors already cover the room sequence it
// clears the member's session, saves previous_session_id, resets its read
// cursor and posts the system notice.
func TestContinueChatRoomMemberSessionManual(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()

	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET next_sequence = 5, memory_reviewed_through = 1000 WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("set room cursors: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_member SET session_id = 'sess-old', last_read_sequence = 3 WHERE room_id = $1 AND agent_id = $2`, fx.RoomID, fx.LeadID); err != nil {
		t.Fatalf("set member session: %v", err)
	}
	if _, err := testHandler.Queries.UpsertChatRoomSummary(ctx, parseUUID(fx.RoomID), "existing rolling summary", 1000); err != nil {
		t.Fatalf("seed summary: %v", err)
	}

	w := callChatRoomHandler(t, testHandler.ContinueChatRoomMemberSession, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/members/"+fx.LeadID+"/continue-session", nil,
		map[string]string{"roomId": fx.RoomID, "agentId": fx.LeadID})
	if w.Code != http.StatusOK {
		t.Fatalf("ContinueChatRoomMemberSession: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var session, previous pgtype.Text
	var cursor, pending int64
	if err := testPool.QueryRow(ctx, `
		SELECT session_id, previous_session_id, last_read_sequence, pending_continue_through
		FROM chat_room_member WHERE room_id = $1 AND agent_id = $2`, fx.RoomID, fx.LeadID,
	).Scan(&session, &previous, &cursor, &pending); err != nil {
		t.Fatalf("read member: %v", err)
	}
	if session.Valid && session.String != "" {
		t.Errorf("session_id = %q, want cleared", session.String)
	}
	if !previous.Valid || previous.String != "sess-old" {
		t.Errorf("previous_session_id = %v, want sess-old", previous)
	}
	if cursor != 0 {
		t.Errorf("last_read_sequence = %d, want 0", cursor)
	}
	if pending != 0 {
		t.Errorf("pending_continue_through = %d, want 0", pending)
	}
	var notices int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'system' AND message_kind = 'system'
		  AND content LIKE '%会话已续接%'`, fx.RoomID).Scan(&notices); err != nil {
		t.Fatalf("count notices: %v", err)
	}
	if notices == 0 {
		t.Errorf("expected a system notice after continuation")
	}
}
