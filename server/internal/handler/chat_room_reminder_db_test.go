package handler

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestChatRoomDB_DutyModelReminderCreatesUnifiedRoomWakeup(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, _ := setupDutyRouteRoom(t)
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "1000")
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	fireAt := time.Now().In(loc).Add(10 * time.Minute).Truncate(time.Second)
	payload, _ := json.Marshal(map[string]any{
		"action": "remind",
		"agents": []string{},
		"reminder": map[string]any{
			"text":     "喝水",
			"fire_at":  fireAt.Format(time.RFC3339),
			"timezone": "Asia/Shanghai",
		},
	})
	fake := withRoomRouteOutput(t, string(payload))

	triggerMsg, tasks := sendRoomMessage(t, fx.RoomID, "十分钟后提醒我喝水")
	if len(tasks) != 0 {
		t.Fatalf("reminder message created visible tasks instead of only the wakeup: %+v", tasks)
	}
	if fake.callCount() != 1 {
		t.Fatalf("reminder route RPC calls = %d, want 1", fake.callCount())
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "route"); got != 0 {
		t.Fatalf("reminder route wrote %d hidden route tasks, want 0", got)
	}
	if n := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_routine WHERE room_id = $1`, fx.RoomID); n != 0 {
		t.Fatalf("group reminder created %d legacy routine row(s), want 0", n)
	}
	var id, scope, roomID, agentID, requesterID, title, instruction, kind, status, targetMode, sourceTaskID, sourceMsgID string
	var wakeupFireAt time.Time
	if err := testPool.QueryRow(ctx, `
		SELECT id::text, scope, chat_room_id::text, agent_id::text, requester_id::text,
		       title, instruction, kind, status, target_mode,
		       COALESCE(source_room_task_id::text, ''), source_room_message_id::text, fire_at
		FROM chat_wakeup WHERE chat_room_id = $1 AND scope = 'room'`, fx.RoomID,
	).Scan(&id, &scope, &roomID, &agentID, &requesterID, &title, &instruction, &kind,
		&status, &targetMode, &sourceTaskID, &sourceMsgID, &wakeupFireAt); err != nil {
		t.Fatalf("unified room wakeup missing: %v", err)
	}
	if scope != "room" || roomID != fx.RoomID || agentID != fx.LeadID || requesterID != testUserID ||
		title != "喝水" || instruction != "喝水" || kind != "at" || status != "active" || targetMode != "route" ||
		sourceTaskID != "" || sourceMsgID != triggerMsg.ID {
		t.Fatalf("unexpected unified room wakeup: id=%s scope=%s room=%s agent=%s requester=%s title=%q instruction=%q kind=%s status=%s target=%s source_task=%q msg=%s",
			id, scope, roomID, agentID, requesterID, title, instruction, kind, status, targetMode, sourceTaskID, sourceMsgID)
	}
	if delta := wakeupFireAt.Sub(fireAt.UTC()); delta < -time.Minute || delta > time.Minute {
		t.Fatalf("wakeup fire_at = %s, want near %s", wakeupFireAt, fireAt)
	}

	var cardCount int
	var wakeupIDInCard string
	if err := testPool.QueryRow(ctx, `
		SELECT count(*), COALESCE(max(metadata->>'wakeup_id'), '')
		FROM chat_room_message
		WHERE room_id = $1 AND message_kind = 'routine'
		  AND metadata->>'source' = 'reminder_set'`, fx.RoomID).Scan(&cardCount, &wakeupIDInCard); err != nil {
		t.Fatalf("count reminder confirmation card: %v", err)
	}
	if cardCount != 1 || wakeupIDInCard != id {
		t.Fatalf("reminder confirmation cards = %d wakeup_id=%q, want 1 matching %s", cardCount, wakeupIDInCard, id)
	}

	// Re-running the same route result is idempotent: same wakeup, one card.
	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatal(err)
	}
	storedTrigger, err := testHandler.Queries.GetChatRoomMessage(ctx, parseUUID(triggerMsg.ID))
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, _, err := testHandler.createRoomReminderFromRoute(ctx, room, storedTrigger, parseUUID(testUserID), roomRouteReminder{
		Text: "喝水", FireAt: fireAt.Format(time.RFC3339), Timezone: "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("repeat reminder creation: %v", err)
	}
	if uuidToString(repeated.ID) != id {
		t.Fatalf("repeat created a second wakeup %s, want %s", uuidToString(repeated.ID), id)
	}
	if n := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_message WHERE room_id = $1 AND metadata->>'source' = 'reminder_set'`, fx.RoomID); n != 1 {
		t.Fatalf("repeat reminder cards = %d, want 1", n)
	}
}

func roomTaskCountByRow(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count query failed: %v", err)
	}
	return n
}
