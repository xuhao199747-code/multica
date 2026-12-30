package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func seedRoomSystemMessageForTest(t *testing.T, roomID, content string) int64 {
	t.Helper()
	ctx := context.Background()
	roomUUID := parseUUID(roomID)
	seq, err := testHandler.Queries.NextChatRoomSequence(ctx, roomUUID)
	if err != nil {
		t.Fatalf("allocate seq: %v", err)
	}
	if _, err := testHandler.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID: dbid.NewV7(), RoomID: roomUUID, Sequence: seq,
		SenderType: "system", Content: content, MessageKind: "system",
	}); err != nil {
		t.Fatalf("seed system message: %v", err)
	}
	return seq
}

func setRoomMemberSessionForTest(t *testing.T, roomID, agentID, session string, cursor int64) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `
		UPDATE chat_room_member SET session_id = $3, last_read_sequence = $4
		WHERE room_id = $1 AND agent_id = $2`, roomID, agentID, session, cursor); err != nil {
		t.Fatalf("set member session: %v", err)
	}
}

type roomMemberContinueState struct {
	Session     string
	Previous    string
	Cursor      int64
	Pending     int64
	ContinuedAt pgtype.Timestamptz
}

func readRoomMemberContinueState(t *testing.T, roomID, agentID string) roomMemberContinueState {
	t.Helper()
	var state roomMemberContinueState
	var session, previous pgtype.Text
	if err := testPool.QueryRow(context.Background(), `
		SELECT session_id, previous_session_id, last_read_sequence, pending_continue_through, session_continued_at
		FROM chat_room_member WHERE room_id = $1 AND agent_id = $2`, roomID, agentID,
	).Scan(&session, &previous, &state.Cursor, &state.Pending, &state.ContinuedAt); err != nil {
		t.Fatalf("read member continue state: %v", err)
	}
	state.Session = session.String
	state.Previous = previous.String
	return state
}

func countRoomContinuationNotices(t *testing.T, roomID string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'system' AND message_kind = 'system'
		  AND content LIKE '%会话已续接%'`, roomID).Scan(&n); err != nil {
		t.Fatalf("count continuation notices: %v", err)
	}
	return n
}

func roomContinueCursorsForTest(t *testing.T, roomID string) (summaryThrough, memoryThrough int64) {
	t.Helper()
	ctx := context.Background()
	if s, err := testHandler.Queries.GetChatRoomSummary(ctx, parseUUID(roomID)); err == nil {
		summaryThrough = s.ThroughSequence
	}
	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(roomID))
	if err != nil {
		t.Fatalf("get room: %v", err)
	}
	return summaryThrough, room.MemoryReviewedThrough
}

func seedAvailableDutyAgentForTest(t *testing.T) {
	t.Helper()
	dutyAgentID, _ := createDutyAgentTestFixture(t)
	configureDutyAgentForTest(t, dutyAgentID, true)
}

// configureUnavailableDutyAgentForTest points the workspace duty setting at a
// non-existent agent so resolveChatRoomDutyAgent reports agent_unavailable,
// without deleting the shared agent_duty_binding rows other tests rely on.
func configureUnavailableDutyAgentForTest(t *testing.T) {
	t.Helper()
	preserveWorkspaceSettingsForTest(t)
	if _, err := testPool.Exec(context.Background(), `
		UPDATE workspace
		SET settings = jsonb_set(
		        jsonb_set(COALESCE(settings, '{}'::jsonb), '{chat_room_duty_agent_id}', to_jsonb('00000000-0000-0000-0000-000000000001'::text), true),
		        '{chat_room_duty_agent_enabled}', to_jsonb(true), true)
		WHERE id = $1`, testWorkspaceID); err != nil {
		t.Fatalf("configure unavailable duty agent: %v", err)
	}
}

func assertRoomMemberContinuedImmediately(t *testing.T, roomID, agentID, previousSession string) {
	t.Helper()
	state := readRoomMemberContinueState(t, roomID, agentID)
	if state.Session != "" {
		t.Errorf("session_id = %q, want cleared", state.Session)
	}
	if state.Previous != previousSession {
		t.Errorf("previous_session_id = %q, want %q", state.Previous, previousSession)
	}
	if state.Cursor != 0 {
		t.Errorf("last_read_sequence = %d, want 0", state.Cursor)
	}
	if state.Pending != 0 {
		t.Errorf("pending_continue_through = %d, want 0", state.Pending)
	}
	if !state.ContinuedAt.Valid {
		t.Errorf("session_continued_at is NULL, want set")
	}
	if notices := countRoomContinuationNotices(t, roomID); notices == 0 {
		t.Errorf("expected a continuation system notice")
	}
}

// Manual continue-session when the pending through points at a system message
// (no visible messages in the range): the empty-visible flush branch advances
// both cursors synchronously and the continuation must apply in the same call.
func TestContinueChatRoomMemberSessionManualAppliesImmediatelyForSystemMessage(t *testing.T) {
	requireDB(t)
	seedAvailableDutyAgentForTest(t)
	fx := newChatRoomTestFixture(t, "", 1)
	target := fx.Members[1]

	seq := seedRoomSystemMessageForTest(t, fx.RoomID, "大王已拒绝：测试审批")
	setRoomMemberSessionForTest(t, fx.RoomID, target, "sess-manual", seq)

	w := callChatRoomHandler(t, testHandler.ContinueChatRoomMemberSession, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/members/"+target+"/continue-session", nil,
		map[string]string{"roomId": fx.RoomID, "agentId": target})
	if w.Code != http.StatusOK {
		t.Fatalf("ContinueChatRoomMemberSession: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	assertRoomMemberContinuedImmediately(t, fx.RoomID, target, "sess-manual")
	summaryThrough, memoryThrough := roomContinueCursorsForTest(t, fx.RoomID)
	if summaryThrough != seq || memoryThrough != seq {
		t.Errorf("cursors = (summary=%d, memory=%d), want both %d", summaryThrough, memoryThrough, seq)
	}
	if got := len(roomInternalTasks(t, fx.RoomID)); got != 0 {
		t.Errorf("empty-visible flush should not enqueue duty tasks, got %d", got)
	}
}

// Automatic trigger path with the same system-message pending range: after
// maybeContinueChatRoomMemberSession marks pending, apply (called by the
// completion path) must apply immediately via the synchronous cursor advance.
func TestMaybeContinueChatRoomMemberSessionAppliesImmediatelyForSystemMessage(t *testing.T) {
	requireDB(t)
	seedAvailableDutyAgentForTest(t)
	t.Setenv("MULTICA_CHAT_ROOM_CONTEXT_WINDOW", "")
	t.Setenv("MULTICA_CHAT_ROOM_CONTINUE_RATIO", "")
	t.Setenv("MULTICA_CHAT_ROOM_WARN_RATIO", "")

	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()
	target := fx.Members[1]

	seq := seedRoomSystemMessageForTest(t, fx.RoomID, "续接/路由提示系统消息")
	setRoomMemberSessionForTest(t, fx.RoomID, target, "sess-auto", seq)

	taskID := dbfx.Task(t, target, testutil.Cols{"status": "completed", "completed_at": testutil.Raw("now()")})
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, taskID)
	})
	if _, err := testPool.Exec(ctx, `
		INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens, created_at, updated_at)
		VALUES ($1, 'kimi', 'deepseek/deepseek-v4.1-flash', 600000, 0, now(), now())`, taskID); err != nil {
		t.Fatalf("seed task usage: %v", err)
	}

	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	rt := db.ChatRoomTask{
		RoomID:       room.ID,
		OwnerAgentID: parseUUID(target),
		AgentTaskID:  parseUUID(taskID),
	}
	testHandler.maybeContinueChatRoomMemberSession(ctx, room, rt)
	testHandler.applyPendingChatRoomContinuations(ctx, room.ID)

	assertRoomMemberContinuedImmediately(t, fx.RoomID, target, "sess-auto")
	summaryThrough, memoryThrough := roomContinueCursorsForTest(t, fx.RoomID)
	if summaryThrough != seq || memoryThrough != seq {
		t.Errorf("cursors = (summary=%d, memory=%d), want both %d", summaryThrough, memoryThrough, seq)
	}
}

// Regression guard: when the pending range really contains visible messages,
// the forced duty tasks are enqueued and the continuation must wait for them.
func TestContinueChatRoomMemberSessionManualWaitsForAsyncFlushWithVisibleMessages(t *testing.T) {
	requireDB(t)
	seedAvailableDutyAgentForTest(t)
	fx := newChatRoomTestFixture(t, "", 1)
	target := fx.Members[1]

	seedRoomMessage(t, fx.RoomID, "一条可见的群消息")
	setRoomMemberSessionForTest(t, fx.RoomID, target, "sess-async", 1)

	w := callChatRoomHandler(t, testHandler.ContinueChatRoomMemberSession, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/members/"+target+"/continue-session", nil,
		map[string]string{"roomId": fx.RoomID, "agentId": target})
	if w.Code != http.StatusOK {
		t.Fatalf("ContinueChatRoomMemberSession: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	state := readRoomMemberContinueState(t, fx.RoomID, target)
	if state.Session != "sess-async" {
		t.Errorf("session_id = %q, want kept until the async flush completes", state.Session)
	}
	if state.Pending == 0 {
		t.Errorf("pending_continue_through = 0, want pending while flush tasks run")
	}
	if state.ContinuedAt.Valid {
		t.Errorf("session_continued_at set too early before the flush task completed")
	}
	if notices := countRoomContinuationNotices(t, fx.RoomID); notices != 0 {
		t.Errorf("continuation notices = %d, want 0 before the async flush completes", notices)
	}
	if got := len(roomInternalTasks(t, fx.RoomID)); got != 2 {
		t.Errorf("forced duty tasks = %d, want room_summary + memory_review", got)
	}
}

// Regression guard: with the duty agent unavailable, no flush can run and the
// pending marker must stay (no switch).
func TestContinueChatRoomMemberSessionManualStaysPendingWhenDutyUnavailable(t *testing.T) {
	requireDB(t)
	configureUnavailableDutyAgentForTest(t)
	fx := newChatRoomTestFixture(t, "", 1)
	target := fx.Members[1]

	seq := seedRoomSystemMessageForTest(t, fx.RoomID, "系统消息：值班员不可用场景")
	setRoomMemberSessionForTest(t, fx.RoomID, target, "sess-noduty", seq)

	w := callChatRoomHandler(t, testHandler.ContinueChatRoomMemberSession, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/members/"+target+"/continue-session", nil,
		map[string]string{"roomId": fx.RoomID, "agentId": target})
	if w.Code != http.StatusOK {
		t.Fatalf("ContinueChatRoomMemberSession: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	state := readRoomMemberContinueState(t, fx.RoomID, target)
	if state.Session != "sess-noduty" {
		t.Errorf("session_id = %q, want kept when duty is unavailable", state.Session)
	}
	if state.Pending != seq {
		t.Errorf("pending_continue_through = %d, want %d", state.Pending, seq)
	}
	if state.ContinuedAt.Valid {
		t.Errorf("session_continued_at set while duty is unavailable")
	}
	if notices := countRoomContinuationNotices(t, fx.RoomID); notices != 0 {
		t.Errorf("continuation notices = %d, want 0 when duty is unavailable", notices)
	}
	if got := len(roomInternalTasks(t, fx.RoomID)); got != 0 {
		t.Errorf("duty tasks = %d, want 0 when duty is unavailable", got)
	}
}

// Regression guard: an active visible reply in the room blocks applying the
// pending continuation even when summary/memory already cover the range.
func TestApplyPendingChatRoomContinuationsWaitsWhileVisibleReplyActive(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()
	target := fx.Members[1]

	if _, err := testPool.Exec(ctx, `
		UPDATE chat_room SET next_sequence = 5, memory_reviewed_through = 5 WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("set room cursors: %v", err)
	}
	if _, err := testHandler.Queries.UpsertChatRoomSummary(ctx, parseUUID(fx.RoomID), "rolling summary", 5); err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	setRoomMemberSessionForTest(t, fx.RoomID, target, "sess-busy", 3)
	if err := testHandler.Queries.SetChatRoomMemberPendingContinue(ctx, parseUUID(fx.RoomID), parseUUID(target), 5); err != nil {
		t.Fatalf("set pending: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO chat_room_task (room_id, root_task_id, owner_agent_id)
		VALUES ($1, gen_random_uuid(), $2)`, fx.RoomID, target); err != nil {
		t.Fatalf("insert active room task: %v", err)
	}

	testHandler.applyPendingChatRoomContinuations(ctx, parseUUID(fx.RoomID))

	state := readRoomMemberContinueState(t, fx.RoomID, target)
	if state.Session != "sess-busy" {
		t.Errorf("session_id = %q, want kept while a visible reply is active", state.Session)
	}
	if state.Pending != 5 {
		t.Errorf("pending_continue_through = %d, want 5 while a visible reply is active", state.Pending)
	}
	if state.ContinuedAt.Valid {
		t.Errorf("session_continued_at set while a visible reply is active")
	}
	if notices := countRoomContinuationNotices(t, fx.RoomID); notices != 0 {
		t.Errorf("continuation notices = %d, want 0 while a visible reply is active", notices)
	}
}
