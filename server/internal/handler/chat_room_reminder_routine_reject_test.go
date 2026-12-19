package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestChatRoomDB_ReminderRoutineCreationGuards(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 1)

	// Human create entry rejects the retired one-shot "提醒：" routine shape.
	_, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name": "提醒：喝水", "instruction": "提醒：喝水", "schedule_type": "cron",
		"cron_expression": "0 9 * * *", "timezone": "Asia/Shanghai", "max_runs": 1,
	})
	if code != http.StatusBadRequest || !strings.Contains(body, "unified chat_wakeup") {
		t.Fatalf("human one-shot reminder routine create = %d %s, want 400 unified chat_wakeup guidance", code, body)
	}
	if n := roomTaskCountByRow(t, `SELECT count(*) FROM chat_room_routine WHERE room_id = $1`, fx.RoomID); n != 0 {
		t.Fatalf("rejected reminder routine left %d row(s)", n)
	}

	// Normal periodic routines remain allowed: max_runs=1 without the legacy
	// name, and a "提醒：" name when it is not one-shot.
	oneShotNonReminderName, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name": "站会提醒", "instruction": "汇报今天的进展", "schedule_type": "cron",
		"cron_expression": "0 9 * * *", "timezone": "Asia/Shanghai", "max_runs": 1,
	})
	if code != http.StatusCreated {
		t.Fatalf("normal max_runs=1 routine create = %d %s", code, body)
	}
	reminderNamePeriodic, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name": "提醒：每天汇报", "instruction": "每天汇报进度", "schedule_type": "interval",
		"interval_seconds": 300, "max_runs": 5,
	})
	if code != http.StatusCreated || reminderNamePeriodic.ID == "" {
		t.Fatalf("periodic reminder-named routine create = %d %s", code, body)
	}

	// Updating a normal routine into the retired shape is also rejected.
	w := callChatRoomHandler(t, testHandler.UpdateChatRoomRoutine, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/routines/"+oneShotNonReminderName.ID,
		map[string]any{"name": "提醒：改名", "max_runs": 1},
		map[string]string{"roomId": fx.RoomID, "routineId": oneShotNonReminderName.ID})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unified chat_wakeup") {
		t.Fatalf("update into legacy reminder routine = %d %s", w.Code, w.Body.String())
	}
	stored, err := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(oneShotNonReminderName.ID))
	if err != nil || stored.Name != "站会提醒" || !stored.MaxRuns.Valid || stored.MaxRuns.Int32 != 1 {
		t.Fatalf("rejected update changed routine: %+v err=%v", stored, err)
	}

	// Agent create entry shares validateChatRoomRoutine and rejects too.
	_, tasks := sendRoomMessage(t, fx.RoomID, "帮我加一个定时任务")
	if len(tasks) == 0 || tasks[0].AgentTaskID == "" {
		t.Fatalf("human message produced no agent task: %+v", tasks)
	}
	agentTaskID := tasks[0].AgentTaskID
	w = callAgentRoomHandler(t, testHandler.AgentRoomRoutineCreate, http.MethodPost, "/api/room/routines",
		map[string]any{
			"name": "提醒：喝水", "instruction": "提醒：喝水", "schedule_type": "cron",
			"cron_expression": "0 9 * * *", "timezone": "Asia/Shanghai", "max_runs": 1,
		}, agentTaskID)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unified chat_wakeup") {
		t.Fatalf("agent one-shot reminder routine create = %d %s", w.Code, w.Body.String())
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomRoutineCreate, http.MethodPost, "/api/room/routines",
		map[string]any{"name": "日报", "instruction": "每天汇报进度", "schedule_type": "interval", "interval_seconds": 300},
		agentTaskID)
	if w.Code != http.StatusCreated {
		t.Fatalf("agent normal periodic routine create = %d %s", w.Code, w.Body.String())
	}

	// Resuming a historical paused old-shape reminder routine is rejected.
	var oldRoutineID string
	nextRun := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	if err := testPool.QueryRow(ctx, `
		INSERT INTO chat_room_routine (
			id, workspace_id, room_id, name, instruction, schedule_type, cron_expression,
			timezone, target_mode, target_agent_ids, status, max_runs, missed_policy,
			next_run_at, created_by_type, created_by_id
		) VALUES (gen_random_uuid(), $1, $2, '提醒：旧暂停', '提醒：旧暂停', 'cron', '0 9 * * *',
			'Asia/Shanghai', 'route', '[]'::jsonb, 'paused', 1, 'catch_up', NULL, 'agent', $3)
		RETURNING id::text`, testWorkspaceID, parseUUID(fx.RoomID), parseUUID(fx.LeadID)).Scan(&oldRoutineID); err != nil {
		t.Fatalf("insert old paused reminder routine: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM chat_room_routine WHERE id = $1`, parseUUID(oldRoutineID))
	})
	w = callChatRoomHandler(t, testHandler.ResumeChatRoomRoutine, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/routines/"+oldRoutineID+"/resume", nil,
		map[string]string{"roomId": fx.RoomID, "routineId": oldRoutineID})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "unified chat_wakeup") {
		t.Fatalf("resume old reminder routine = %d %s, want 409", w.Code, w.Body.String())
	}
	storedOld, err := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(oldRoutineID))
	if err != nil || storedOld.Status != "paused" {
		t.Fatalf("old paused routine changed after rejected resume: %+v err=%v", storedOld, err)
	}

	// A routine already migrated into chat_wakeup keeps showing as paused and
	// cannot be resumed or dispatched through the routine scheduler path.
	var migratedID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO chat_room_routine (
			id, workspace_id, room_id, name, instruction, schedule_type, cron_expression,
			timezone, target_mode, target_agent_ids, status, max_runs, missed_policy,
			next_run_at, created_by_type, created_by_id
		) VALUES (gen_random_uuid(), $1, $2, '提醒：旧等待', '提醒：旧等待', 'cron', '0 9 * * *',
			'Asia/Shanghai', 'route', '[]'::jsonb, 'paused', 1, 'catch_up', NULL, 'agent', $3)
		RETURNING id::text`, testWorkspaceID, parseUUID(fx.RoomID), parseUUID(fx.LeadID)).Scan(&migratedID); err != nil {
		t.Fatalf("insert migrated reminder routine: %v", err)
	}
	var wakeupID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO chat_wakeup (
			id, workspace_id, chat_session_id, chat_room_id, agent_id, requester_id,
			title, instruction, kind, fire_at, next_eval_at, expires_at,
			scope, target_mode, target_agent_ids, legacy_routine_id
		) VALUES (gen_random_uuid(), $1, NULL, $2, $3, $4,
			'旧等待', '旧等待', 'at', $5, $5, $5, 'room', 'route', '[]'::jsonb, $6)
		RETURNING id::text`, testWorkspaceID, parseUUID(fx.RoomID), parseUUID(fx.LeadID),
		parseUUID(testUserID), nextRun, parseUUID(migratedID)).Scan(&wakeupID); err != nil {
		t.Fatalf("insert migrated wakeup: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM chat_wakeup WHERE id = $1`, parseUUID(wakeupID))
		_, _ = testPool.Exec(context.Background(), `DELETE FROM chat_room_routine WHERE id = $1`, parseUUID(migratedID))
	})
	// Migrated old routines remain visible in the routine list as paused rows.
	listW := callChatRoomHandler(t, testHandler.ListChatRoomRoutines, http.MethodGet,
		"/api/chat/rooms/"+fx.RoomID+"/routines", nil, map[string]string{"roomId": fx.RoomID})
	if listW.Code != http.StatusOK || !strings.Contains(listW.Body.String(), migratedID) || !strings.Contains(listW.Body.String(), `"status":"paused"`) {
		t.Fatalf("list with migrated routine = %d %s", listW.Code, listW.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.ResumeChatRoomRoutine, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/routines/"+migratedID+"/resume", nil,
		map[string]string{"roomId": fx.RoomID, "routineId": migratedID})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "migrated") {
		t.Fatalf("resume migrated reminder routine = %d %s, want 409 migrated", w.Code, w.Body.String())
	}
	migratedRoutine, err := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(migratedID))
	if err != nil {
		t.Fatal(err)
	}
	if _, derr := testHandler.DispatchChatRoomRoutineForPlan(ctx, migratedRoutine, nextRun, 1); derr == nil || !strings.Contains(derr.Error(), "migrated") {
		t.Fatalf("dispatch migrated reminder routine err = %v, want migrated error", derr)
	}
	migratedAfter, err := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(migratedID))
	if err != nil || migratedAfter.Status != "paused" {
		t.Fatalf("migrated routine after dispatch guard = %+v err=%v", migratedAfter, err)
	}
}
