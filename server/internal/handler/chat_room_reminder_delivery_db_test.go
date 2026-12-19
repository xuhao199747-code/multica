package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/pkg/db/generated"
)

func createTestRoomWakeup(t *testing.T, roomID, title string, targetMode string, targetIDs []string) db.ChatWakeup {
	t.Helper()
	svc := testHandler.chatWakeups()
	w, err := svc.CreateRoom(context.Background(), parseUUID(roomID), service.RoomWakeupCreate{
		ChatWakeupInput: service.ChatWakeupInput{Title: title, Instruction: title, AfterSeconds: 600},
		RequesterID:     parseUUID(testUserID),
		TargetMode:      targetMode,
		TargetAgentIDs:  targetIDs,
		Timezone:        "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	return w
}

func dueRoomWakeupNow(t *testing.T, id string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE chat_wakeup SET next_eval_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatalf("make wakeup due: %v", err)
	}
}

func roomReminderFireCardCount(t *testing.T, roomID, wakeupID string) int {
	t.Helper()
	return roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND metadata->>'source' = 'reminder_fire'
		  AND metadata->>'wakeup_id' = $2`, roomID, wakeupID)
}

func roomReminderFireCardID(t *testing.T, roomID, wakeupID string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(), `
		SELECT id::text FROM chat_room_message
		WHERE room_id = $1 AND metadata->>'source' = 'reminder_fire'
		  AND metadata->>'wakeup_id' = $2
		ORDER BY sequence ASC LIMIT 1`, roomID, wakeupID).Scan(&id); err != nil {
		t.Fatalf("load reminder fire card: %v", err)
	}
	return id
}

func TestChatRoomDB_UnifiedRoomWakeupFiresOnceAndDispatches(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 1)
	memberID := fx.Members[1]
	w := createTestRoomWakeup(t, fx.RoomID, "喝水", "members", []string{memberID})

	// The unified create path already posted the confirmation card and room
	// list endpoint exposes the room-scoped row.
	if n := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_message WHERE room_id = $1 AND metadata->>'source' = 'reminder_set' AND metadata->>'wakeup_id' = $2`, fx.RoomID, uuidToString(w.ID)); n != 1 {
		t.Fatalf("confirmation cards = %d, want 1", n)
	}
	listResp := callChatRoomHandler(t, testHandler.ListChatRoomWakeups, http.MethodGet,
		"/api/chat/rooms/"+fx.RoomID+"/wakeups", nil, map[string]string{"roomId": fx.RoomID})
	if listResp.Code != http.StatusOK || !strings.Contains(listResp.Body.String(), uuidToString(w.ID)) {
		t.Fatalf("ListChatRoomWakeups = %d %s", listResp.Code, listResp.Body.String())
	}

	dueRoomWakeupNow(t, uuidToString(w.ID))
	if err := testHandler.chatWakeups().Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	stored, err := testHandler.Queries.GetChatWakeup(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "fired" || stored.EndReason.String != service.ChatWakeupReasonTime || stored.DeliveryAttempts != 0 || !stored.LastFiredAt.Valid {
		t.Fatalf("fired room wakeup = %+v", stored)
	}
	if n := roomReminderFireCardCount(t, fx.RoomID, uuidToString(w.ID)); n != 1 {
		t.Fatalf("reminder fire cards = %d, want 1", n)
	}
	cardID := roomReminderFireCardID(t, fx.RoomID, uuidToString(w.ID))
	tasks, err := testHandler.Queries.ListChatRoomTasks(ctx, parseUUID(fx.RoomID), 200)
	if err != nil {
		t.Fatal(err)
	}
	var dispatched []db.ChatRoomTask
	for _, rt := range tasks {
		if rt.Kind == "root" && rt.TriggerMessageID.Valid && uuidToString(rt.TriggerMessageID) == cardID {
			dispatched = append(dispatched, rt)
		}
	}
	if len(dispatched) != 1 || uuidToString(dispatched[0].OwnerAgentID) != memberID {
		t.Fatalf("reminder dispatched tasks = %+v, want one for member %s", dispatched, memberID)
	}
	var meta map[string]any
	if err := json.Unmarshal(dispatched[0].Metadata, &meta); err != nil || meta["wakeup_id"] != uuidToString(w.ID) {
		t.Fatalf("reminder task metadata = %s, want wakeup_id %s", dispatched[0].Metadata, uuidToString(w.ID))
	}

	// A second tick is a no-op: one fire card, one task.
	if err := testHandler.chatWakeups().Tick(ctx); err != nil {
		t.Fatalf("second Tick: %v", err)
	}
	if n := roomReminderFireCardCount(t, fx.RoomID, uuidToString(w.ID)); n != 1 {
		t.Fatalf("after second tick fire cards = %d, want 1", n)
	}
	if n := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'root' AND trigger_message_id = $2`, fx.RoomID, cardID); n != 1 {
		t.Fatalf("after second tick dispatched tasks = %d, want 1", n)
	}
}

func TestChatRoomDB_RoomWakeupCancelRescheduleAndIdempotency(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)

	createResp := callChatRoomHandler(t, testHandler.CreateChatRoomWakeup, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/wakeups", map[string]any{
			"title": "开会", "instruction": "叫大家开会", "after_seconds": 600,
		}, map[string]string{"roomId": fx.RoomID})
	if createResp.Code != http.StatusCreated {
		t.Fatalf("CreateChatRoomWakeup = %d %s", createResp.Code, createResp.Body.String())
	}
	var created ChatWakeupResponse
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Scope != "room" || created.RoomID != fx.RoomID || created.Status != "active" {
		t.Fatalf("created room wakeup = %+v", created)
	}
	nextAt := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	resp := callChatRoomHandler(t, testHandler.RescheduleChatRoomWakeup, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/wakeups/"+created.ID,
		map[string]any{"at": nextAt.Format(time.RFC3339)},
		map[string]string{"roomId": fx.RoomID, "wakeupId": created.ID})
	if resp.Code != http.StatusOK {
		t.Fatalf("RescheduleChatRoomWakeup = %d %s", resp.Code, resp.Body.String())
	}
	var rescheduled ChatWakeupResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &rescheduled); err != nil {
		t.Fatal(err)
	}
	if rescheduled.FireAt == nil {
		t.Fatalf("rescheduled wakeup missing fire_at: %+v", rescheduled)
	}
	gotFire, _ := time.Parse(time.RFC3339, *rescheduled.FireAt)
	if gotFire.Sub(nextAt) > 2*time.Second || nextAt.Sub(gotFire) > 2*time.Second {
		t.Fatalf("rescheduled fire_at = %s, want %s", *rescheduled.FireAt, nextAt.Format(time.RFC3339))
	}

	for i := 0; i < 2; i++ {
		cancelResp := callChatRoomHandler(t, testHandler.CancelChatRoomWakeup, http.MethodPost,
			"/api/chat/rooms/"+fx.RoomID+"/wakeups/"+created.ID+"/cancel", nil,
			map[string]string{"roomId": fx.RoomID, "wakeupId": created.ID})
		if cancelResp.Code != http.StatusOK {
			t.Fatalf("CancelChatRoomWakeup #%d = %d %s", i+1, cancelResp.Code, cancelResp.Body.String())
		}
	}
	dueRoomWakeupNow(t, created.ID)
	if err := testHandler.chatWakeups().Tick(ctx); err != nil {
		t.Fatalf("Tick after cancel: %v", err)
	}
	if n := roomReminderFireCardCount(t, fx.RoomID, created.ID); n != 0 {
		t.Fatalf("cancelled reminder posted %d fire card(s), want 0", n)
	}
	stored, err := testHandler.Queries.GetChatWakeup(ctx, parseUUID(created.ID))
	if err != nil || stored.Status != "cancelled" {
		t.Fatalf("cancelled wakeup = %+v, err=%v", stored, err)
	}
}

func TestChatRoomDB_RoomWakeupOfflineMemberFallsBackToLeader(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 1)
	memberID := fx.Members[1]
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now() WHERE id = $1`, parseUUID(memberID)); err != nil {
		t.Fatalf("archive member agent: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent SET archived_at = NULL WHERE id = $1`, parseUUID(memberID))
	})

	w := createTestRoomWakeup(t, fx.RoomID, "喝水", "members", []string{memberID})
	dueRoomWakeupNow(t, uuidToString(w.ID))
	if err := testHandler.chatWakeups().Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	stored, err := testHandler.Queries.GetChatWakeup(ctx, w.ID)
	if err != nil || stored.Status != "fired" {
		t.Fatalf("wakeup after offline member = %+v, err=%v", stored, err)
	}
	cardID := roomReminderFireCardID(t, fx.RoomID, uuidToString(w.ID))
	tasks, err := testHandler.Queries.ListChatRoomTasks(ctx, parseUUID(fx.RoomID), 200)
	if err != nil {
		t.Fatal(err)
	}
	foundLeader := false
	for _, rt := range tasks {
		if rt.Kind == "root" && rt.TriggerMessageID.Valid && uuidToString(rt.TriggerMessageID) == cardID {
			if uuidToString(rt.OwnerAgentID) != fx.LeadID {
				t.Fatalf("offline member still received task: %+v", rt)
			}
			foundLeader = true
		}
	}
	if !foundLeader {
		t.Fatalf("no leader fallback task created for card %s", cardID)
	}
}

func TestChatRoomDB_RoomWakeupLeaderUnavailablePostsVisibleFallback(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 1)
	memberID := fx.Members[1]
	for _, id := range []string{fx.LeadID, memberID} {
		if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now() WHERE id = $1`, parseUUID(id)); err != nil {
			t.Fatalf("archive agent %s: %v", id, err)
		}
	}
	t.Cleanup(func() {
		for _, id := range []string{fx.LeadID, memberID} {
			_, _ = testPool.Exec(context.Background(), `UPDATE agent SET archived_at = NULL WHERE id = $1`, parseUUID(id))
		}
	})
	w := createTestRoomWakeup(t, fx.RoomID, "喝水", "members", []string{memberID})
	dueRoomWakeupNow(t, uuidToString(w.ID))
	if err := testHandler.chatWakeups().Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	stored, err := testHandler.Queries.GetChatWakeup(ctx, w.ID)
	if err != nil || stored.Status != "fired" {
		t.Fatalf("wakeup with no available member = %+v, err=%v", stored, err)
	}
	if n := roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'system'
		  AND content LIKE '%当前没有可用成员接话%'`, fx.RoomID); n != 1 {
		t.Fatalf("visible fallback notices = %d, want 1", n)
	}
	if n := roomReminderFireCardCount(t, fx.RoomID, uuidToString(w.ID)); n != 1 {
		t.Fatalf("fire cards = %d, want 1", n)
	}
}

func TestChatRoomDB_RoomWakeupFailedTaskFallsBackToLeader(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 1)
	memberID := fx.Members[1]
	w := createTestRoomWakeup(t, fx.RoomID, "喝水", "members", []string{memberID})
	dueRoomWakeupNow(t, uuidToString(w.ID))
	if err := testHandler.chatWakeups().Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	cardID := roomReminderFireCardID(t, fx.RoomID, uuidToString(w.ID))
	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := testHandler.Queries.ListChatRoomTasks(ctx, room.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	var failedTask db.ChatRoomTask
	for _, rt := range tasks {
		if rt.Kind == "root" && rt.TriggerMessageID.Valid && uuidToString(rt.TriggerMessageID) == cardID {
			failedTask = rt
		}
	}
	if !failedTask.ID.Valid {
		t.Fatal("no reminder task to fail")
	}
	if !testHandler.fallbackReminderTask(ctx, room, failedTask) {
		t.Fatal("fallbackReminderTask returned false")
	}
	foundFallback := false
	updatedTasks, err := testHandler.Queries.ListChatRoomTasks(ctx, room.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range updatedTasks {
		if rt.ID == failedTask.ID || !rt.TriggerMessageID.Valid || uuidToString(rt.TriggerMessageID) != cardID {
			continue
		}
		var meta map[string]any
		_ = json.Unmarshal(rt.Metadata, &meta)
		if uuidToString(rt.OwnerAgentID) == fx.LeadID && meta["reminder_fallback"] == true {
			foundFallback = true
		}
	}
	if !foundFallback {
		t.Fatalf("failed reminder task did not create a leader fallback task; lead=%s card=%s", fx.LeadID, cardID)
	}
	// Calling fallback again is idempotent.
	reloaded, err := testHandler.Queries.GetChatRoomTask(ctx, failedTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !testHandler.fallbackReminderTask(ctx, room, reloaded) {
		t.Fatal("second fallbackReminderTask returned false")
	}
	if n := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'root' AND trigger_message_id = $2`, fx.RoomID, cardID); n != 2 {
		t.Fatalf("tasks for reminder card = %d, want 2 (original + one leader fallback)", n)
	}
}
