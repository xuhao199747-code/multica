package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func insertRoomMessageForTest(t *testing.T, roomID, senderType, senderID, content, kind string, taskID string, meta []byte) db.ChatRoomMessage {
	t.Helper()
	ctx := context.Background()
	roomUUID := parseUUID(roomID)
	seq, err := testHandler.Queries.NextChatRoomSequence(ctx, roomUUID)
	if err != nil {
		t.Fatalf("NextChatRoomSequence: %v", err)
	}
	params := db.CreateChatRoomMessageParams{
		ID:          dbid.NewV7(),
		RoomID:      roomUUID,
		Sequence:    seq,
		SenderType:  senderType,
		Content:     content,
		MessageKind: kind,
		Metadata:    meta,
	}
	if senderID != "" {
		params.SenderID = parseUUID(senderID)
	}
	if taskID != "" {
		params.TaskID = parseUUID(taskID)
	}
	msg, err := testHandler.Queries.CreateChatRoomMessage(ctx, params)
	if err != nil {
		t.Fatalf("CreateChatRoomMessage: %v", err)
	}
	return msg
}

func decodeSearchResults(t *testing.T, w *httptest.ResponseRecorder) ([]ChatRoomMessageSearchResult, map[string]any) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("search expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode search response: %v", err)
	}
	var results []ChatRoomMessageSearchResult
	if err := json.Unmarshal(raw["results"], &results); err != nil {
		t.Fatalf("decode search results: %v", err)
	}
	var meta map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &meta)
	return results, meta
}

func TestChatRoomSearch_FiltersPaginationAndIsolation(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	fx2 := newChatRoomTestFixture(t, "", 0)

	old := insertRoomMessageForTest(t, fx.RoomID, "member", testUserID, "我们决定下周一发布版本", "message", "", nil)
	time.Sleep(5 * time.Millisecond)
	agentMsg := insertRoomMessageForTest(t, fx.RoomID, "agent", fx.LeadID, "发布版本前先跑回归，记住这个决定", "message", "", nil)
	time.Sleep(5 * time.Millisecond)
	sysMsg := insertRoomMessageForTest(t, fx.RoomID, "system", "", "任务已停止", "system", "", nil)
	taskID := uuidToString(agentMsg.ID)
	insertRoomMessageForTest(t, fx.RoomID, "agent", fx.Members[1], "这是任务结果", "message", taskID, nil)
	insertRoomMessageForTest(t, fx2.RoomID, "member", testUserID, "另一个群也说了发布版本", "message", "", nil)

	// Keyword search only returns this room's matches, with snippet.
	w := callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?q="+url.QueryEscape("发布版本"), nil, map[string]string{"roomId": fx.RoomID})
	results, meta := decodeSearchResults(t, w)
	if len(results) != 2 {
		t.Fatalf("keyword hits = %d, want 2: %s", len(results), w.Body.String())
	}
	for _, r := range results {
		if r.RoomID != fx.RoomID {
			t.Fatalf("search leaked other room message: %+v", r)
		}
		if !strings.Contains(r.Snippet, "发布版本") {
			t.Fatalf("snippet missing keyword: %q", r.Snippet)
		}
	}
	if meta["has_more"] != false {
		t.Fatalf("has_more = %v, want false", meta["has_more"])
	}

	// Sender filter: specific agent.
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?sender="+url.QueryEscape(fx.LeadName), nil, map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].SenderID != fx.LeadID {
		t.Fatalf("sender filter results = %+v", results)
	}

	// Sender filter: 大王 / system.
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?sender="+url.QueryEscape("大王"), nil, map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].ID != uuidToString(old.ID) {
		t.Fatalf("member sender filter results = %+v", results)
	}
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?sender=system", nil, map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].ID != uuidToString(sysMsg.ID) {
		t.Fatalf("system sender filter results = %+v", results)
	}

	// Kind filter + task filter.
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?kind=system", nil, map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].MessageKind != "system" {
		t.Fatalf("kind filter results = %+v", results)
	}
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?task_id="+taskID, nil, map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].TaskID != taskID {
		t.Fatalf("task filter results = %+v", results)
	}

	// Time range: only the first message.
	from := old.CreatedAt.Time.Add(-time.Millisecond).UTC().Format(time.RFC3339Nano)
	to := old.CreatedAt.Time.Add(time.Millisecond).UTC().Format(time.RFC3339Nano)
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?from="+url.QueryEscape(from)+"&to="+url.QueryEscape(to), nil, map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].ID != uuidToString(old.ID) {
		t.Fatalf("time filter results = %+v", results)
	}

	// Pagination: newest first, limit 2, then before_sequence cursor.
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?q="+url.QueryEscape("发布版本")+"&limit=1", nil, map[string]string{"roomId": fx.RoomID})
	page1, meta1 := decodeSearchResults(t, w)
	if len(page1) != 1 || meta1["has_more"] != true {
		t.Fatalf("page1 = %+v meta=%v", page1, meta1)
	}
	if page1[0].ID != uuidToString(agentMsg.ID) {
		t.Fatalf("page1 should be newest match, got %+v", page1[0])
	}
	nextBefore := int64(meta1["next_before_sequence"].(float64))
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages/search?q="+url.QueryEscape("发布版本")+"&limit=1&before_sequence="+url.QueryEscape(strings.TrimSpace(jsonInt(nextBefore))), nil, map[string]string{"roomId": fx.RoomID})
	page2, meta2 := decodeSearchResults(t, w)
	if len(page2) != 1 || page2[0].ID != uuidToString(old.ID) || meta2["has_more"] != false {
		t.Fatalf("page2 = %+v meta=%v", page2, meta2)
	}

	// Agent room history shares the same filters and room scope.
	_, humanTasks := sendRoomMessage(t, fx.RoomID, "帮我查一下群历史")
	if len(humanTasks) == 0 || humanTasks[0].AgentTaskID == "" {
		t.Fatalf("human message produced no task for agent history")
	}
	agentTaskID := humanTasks[0].AgentTaskID
	agentW := callAgentRoomHandler(t, testHandler.AgentRoomHistory, http.MethodGet,
		"/api/room/history?q="+url.QueryEscape("发布版本"), nil, agentTaskID)
	agentResults, _ := decodeSearchResults(t, agentW)
	if len(agentResults) != 2 || agentResults[0].RoomID != fx.RoomID {
		t.Fatalf("agent history search = %+v", agentResults)
	}

	// Access isolation: a different signed-in user cannot search this room.
	req := newRequest("GET", "/api/chat/rooms/"+fx.RoomID+"/messages/search?q=x", nil)
	req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000099")
	req = withChatTestWorkspaceCtx(t, req)
	w = httptest.NewRecorder()
	testHandler.SearchChatRoomMessages(w, withURLParam(req, "roomId", fx.RoomID))
	if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
		t.Fatalf("cross-user search expected 403/404, got %d: %s", w.Code, w.Body.String())
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func createRoutineViaHandler(t *testing.T, roomID string, body map[string]any) (ChatRoomRoutineResponse, int, string) {
	t.Helper()
	w := callChatRoomHandler(t, testHandler.CreateChatRoomRoutine, http.MethodPost, "/api/chat/rooms/"+roomID+"/routines", body, map[string]string{"roomId": roomID})
	if w.Code != http.StatusCreated {
		return ChatRoomRoutineResponse{}, w.Code, w.Body.String()
	}
	var routine ChatRoomRoutineResponse
	if err := json.Unmarshal(w.Body.Bytes(), &routine); err != nil {
		t.Fatalf("decode routine: %v", err)
	}
	return routine, w.Code, ""
}

func TestChatRoomRoutine_CRUDValidationAndManagement(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)

	if _, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "每三分钟提醒一次", "schedule_type": "interval", "interval_seconds": 120,
	}); code != http.StatusBadRequest {
		t.Fatalf("interval < 180 expected 400, got %d: %s", code, body)
	}
	if _, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "每分钟一次", "schedule_type": "cron", "cron_expression": "* * * * *", "timezone": "Asia/Shanghai",
	}); code != http.StatusBadRequest {
		t.Fatalf("cron every minute expected 400, got %d: %s", code, body)
	}
	if _, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "bad timezone", "schedule_type": "interval", "interval_seconds": 300, "timezone": "Mars/Olympus",
	}); code != http.StatusBadRequest {
		t.Fatalf("bad timezone expected 400, got %d: %s", code, body)
	}

	routine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name":             "站会提醒",
		"instruction":      "请汇报今天的进展",
		"schedule_type":    "cron",
		"cron_expression":  "0 9 * * *",
		"timezone":         "Asia/Shanghai",
		"target_mode":      "members",
		"target_agent_ids": []string{fx.Members[1]},
		"max_runs":         5,
		"max_runs_per_day": 2,
		"missed_policy":    "skip",
	})
	if code != http.StatusCreated {
		t.Fatalf("create routine expected 201, got %d: %s", code, body)
	}
	if routine.Timezone != "Asia/Shanghai" || routine.TargetMode != "members" || len(routine.TargetAgentIDs) != 1 {
		t.Fatalf("unexpected routine response: %+v", routine)
	}
	if routine.NextRunAt == "" || routine.Status != "active" {
		t.Fatalf("routine missing next_run_at/status: %+v", routine)
	}
	nextAt, err := time.Parse(time.RFC3339, routine.NextRunAt)
	if err != nil {
		t.Fatalf("parse next_run_at: %v", err)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	local := nextAt.In(loc)
	if local.Hour() != 9 || local.Minute() != 0 {
		t.Fatalf("next run not at 09:00 Asia/Shanghai: %v", local)
	}

	// List.
	w := callChatRoomHandler(t, testHandler.ListChatRoomRoutines, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/routines", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), routine.ID) {
		t.Fatalf("list routines: %d %s", w.Code, w.Body.String())
	}
	// Update.
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomRoutine, http.MethodPatch, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID,
		map[string]any{"instruction": "请汇报进展和阻塞", "missed_policy": "catch_up"}, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "请汇报进展和阻塞") || !strings.Contains(w.Body.String(), "catch_up") {
		t.Fatalf("update routine: %d %s", w.Code, w.Body.String())
	}
	// Clearing max_runs/max_runs_per_day with explicit null works, while an
	// omitted field preserves the existing value.
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomRoutine, http.MethodPatch, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID,
		map[string]any{"name": "改名保留上限"}, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"max_runs":5`) {
		t.Fatalf("omitted limits should be preserved: %d %s", w.Code, w.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomRoutine, http.MethodPatch, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID,
		map[string]any{"max_runs": nil, "max_runs_per_day": nil}, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"max_runs"`) || strings.Contains(w.Body.String(), `"max_runs_per_day"`) {
		t.Fatalf("explicit null should clear limits: %d %s", w.Code, w.Body.String())
	}
	// Pause / resume.
	w = callChatRoomHandler(t, testHandler.PauseChatRoomRoutine, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID+"/pause", nil, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"paused"`) {
		t.Fatalf("pause routine: %d %s", w.Code, w.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.ResumeChatRoomRoutine, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID+"/resume", nil, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"active"`) {
		t.Fatalf("resume routine: %d %s", w.Code, w.Body.String())
	}
	// Runs list.
	w = callChatRoomHandler(t, testHandler.ListChatRoomRoutineRuns, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID+"/runs", nil, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("list runs: %d %s", w.Code, w.Body.String())
	}
	// Delete.
	w = callChatRoomHandler(t, testHandler.DeleteChatRoomRoutine, http.MethodDelete, "/api/chat/rooms/"+fx.RoomID+"/routines/"+routine.ID, nil, map[string]string{"roomId": fx.RoomID, "routineId": routine.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("delete routine: %d %s", w.Code, w.Body.String())
	}
}

func TestChatRoomRoutine_DispatchDeliveryLimitsAndNestingGuard(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	prevNow := chatRoomRoutineNow
	chatRoomRoutineNow = func() time.Time { return now }
	t.Cleanup(func() { chatRoomRoutineNow = prevNow })

	routine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name": "研发提醒", "instruction": "请研发同学检查 CI 状态",
		"schedule_type": "interval", "interval_seconds": 180,
		"timezone": "UTC", "target_mode": "route", "missed_policy": "skip",
	})
	if code != http.StatusCreated {
		t.Fatalf("create routine: %d %s", code, body)
	}
	stored, err := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	if err != nil {
		t.Fatalf("load routine: %v", err)
	}
	plannedAt := stored.NextRunAt.Time
	now = plannedAt

	run, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, plannedAt, 1)
	if err != nil {
		t.Fatalf("dispatch routine: %v", err)
	}
	if run.Status != "succeeded" || !run.TriggerMessageID.Valid {
		t.Fatalf("run = %+v", run)
	}
	msg, err := testHandler.Queries.GetChatRoomMessage(ctx, run.TriggerMessageID)
	if err != nil {
		t.Fatalf("load routine message: %v", err)
	}
	if msg.SenderType != "system" || msg.MessageKind != "routine" || msg.Content != "请研发同学检查 CI 状态" {
		t.Fatalf("routine message = %+v", msg)
	}
	if !strings.Contains(string(msg.Metadata), `"routine"`) || !strings.Contains(string(msg.Metadata), routine.ID) {
		t.Fatalf("routine message metadata = %s", msg.Metadata)
	}
	var taskCount int
	if err := testPool.QueryRow(ctx, `SELECT count(*)::int FROM chat_room_task WHERE room_id = $1 AND trigger_message_id = $2`, fx.RoomID, msg.ID).Scan(&taskCount); err != nil {
		t.Fatalf("count routine tasks: %v", err)
	}
	if taskCount == 0 {
		t.Fatalf("routine dispatch created no task")
	}
	// Routine message must not @all even with multiple members.
	if taskCount > len(fx.Members) {
		t.Fatalf("routine created too many tasks: %d", taskCount)
	}
	after, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	if after.RunCount != 1 || !after.NextRunAt.Valid || !after.NextRunAt.Time.After(plannedAt) {
		t.Fatalf("routine not advanced: %+v", after)
	}

	// A routine-triggered run (task created by the routine message) cannot
	// create or modify routines.
	var routineAgentTaskID string
	if err := testPool.QueryRow(ctx, `
		SELECT t.id FROM chat_room_task rt JOIN agent_task_queue t ON t.id = rt.agent_task_id
		WHERE rt.room_id = $1 AND rt.trigger_message_id = $2 LIMIT 1`, fx.RoomID, msg.ID).Scan(&routineAgentTaskID); err != nil {
		t.Fatalf("load routine agent task: %v", err)
	}
	// Ensure the task id passed to agentRoomScope is the agent_task_queue id.
	w := callAgentRoomHandler(t, testHandler.AgentRoomRoutineCreate, http.MethodPost, "/api/room/routines",
		map[string]any{"instruction": "套娃任务", "schedule_type": "interval", "interval_seconds": 300}, routineAgentTaskID)
	if w.Code != http.StatusForbidden {
		t.Fatalf("routine-triggered run create routine expected 403, got %d: %s", w.Code, w.Body.String())
	}

	// A task triggered by a real human member message may manage routines.
	_, tasks := sendRoomMessage(t, fx.RoomID, "帮我在群里加一个每三分钟提醒的定时任务")
	if len(tasks) == 0 || tasks[0].AgentTaskID == "" {
		t.Fatalf("human message produced no agent task: %+v", tasks)
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomRoutineCreate, http.MethodPost, "/api/room/routines",
		map[string]any{"instruction": "人类要求的定时提醒", "schedule_type": "interval", "interval_seconds": 300}, tasks[0].AgentTaskID)
	if w.Code != http.StatusCreated {
		t.Fatalf("human-requested agent routine create expected 201, got %d: %s", w.Code, w.Body.String())
	}

	// Missed policy skip: late occurrence creates no message and records skipped.
	skipRoutine := after
	now = skipRoutine.NextRunAt.Time.Add(10 * time.Minute)
	msgsBefore, _ := testHandler.Queries.ListChatRoomMessagesRecent(ctx, parseUUID(fx.RoomID), 200)
	skipRun, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, skipRoutine, skipRoutine.NextRunAt.Time, 1)
	if err != nil {
		t.Fatalf("dispatch missed skip: %v", err)
	}
	if skipRun.Status != "skipped" || !strings.Contains(skipRun.Error, "missed") {
		t.Fatalf("skip run = %+v", skipRun)
	}
	msgsAfter, _ := testHandler.Queries.ListChatRoomMessagesRecent(ctx, parseUUID(fx.RoomID), 200)
	if len(msgsAfter) != len(msgsBefore) {
		t.Fatalf("missed skip delivered a message: before=%d after=%d", len(msgsBefore), len(msgsAfter))
	}

	// Missed policy catch_up: late occurrence still delivers once.
	catchup, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "补跑一次", "schedule_type": "interval", "interval_seconds": 180, "missed_policy": "catch_up",
	})
	if code != http.StatusCreated {
		t.Fatalf("create catch_up routine: %d %s", code, body)
	}
	storedCatchup, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(catchup.ID))
	now = storedCatchup.NextRunAt.Time.Add(30 * time.Minute)
	catchRun, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, storedCatchup, storedCatchup.NextRunAt.Time, 1)
	if err != nil || catchRun.Status != "succeeded" {
		t.Fatalf("catch_up run = %+v err=%v", catchRun, err)
	}

	// max_runs auto-pauses immediately after the final successful run, without
	// waiting for (or producing) an extra skipped occurrence.
	limited, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "只跑一次", "schedule_type": "interval", "interval_seconds": 180, "max_runs": 1,
	})
	if code != http.StatusCreated {
		t.Fatalf("create limited routine: %d %s", code, body)
	}
	storedLimited, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(limited.ID))
	now = storedLimited.NextRunAt.Time
	if _, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, storedLimited, storedLimited.NextRunAt.Time, 1); err != nil {
		t.Fatalf("first limited run: %v", err)
	}
	paused, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(limited.ID))
	if paused.Status != "paused" || paused.NextRunAt.Valid {
		t.Fatalf("limited routine should pause immediately with no next_run_at: %+v", paused)
	}
	if paused.RunCount != 1 {
		t.Fatalf("limited routine run_count = %d, want 1", paused.RunCount)
	}
}

func TestChatRoomRoutine_TargetMembersOnly(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	prevNow := chatRoomRoutineNow
	chatRoomRoutineNow = func() time.Time { return now }
	t.Cleanup(func() { chatRoomRoutineNow = prevNow })

	routine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name": "指定成员", "instruction": "只让成员乙回复",
		"schedule_type": "interval", "interval_seconds": 180,
		"target_mode": "members", "target_agent_ids": []string{fx.Members[1]},
	})
	if code != http.StatusCreated {
		t.Fatalf("create routine: %d %s", code, body)
	}
	stored, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	now = stored.NextRunAt.Time
	run, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, stored.NextRunAt.Time, 1)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	var owners []pgtype.UUID
	rows, err := testPool.Query(ctx, `SELECT owner_agent_id FROM chat_room_task WHERE room_id = $1 AND trigger_message_id = $2`, fx.RoomID, run.TriggerMessageID)
	if err != nil {
		t.Fatalf("query tasks: %v", err)
	}
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan owner: %v", err)
		}
		owners = append(owners, id)
	}
	rows.Close()
	if len(owners) != 1 || uuidToString(owners[0]) != fx.Members[1] {
		t.Fatalf("targeted routine owners = %v, want only %s", owners, fx.Members[1])
	}
}

func TestChatRoomRoutine_Legacy013RoomWorks(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 0)
	now := time.Now().UTC().Truncate(time.Second)
	prevNow := chatRoomRoutineNow
	chatRoomRoutineNow = func() time.Time { return now }
	t.Cleanup(func() { chatRoomRoutineNow = prevNow })

	routine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction":   "老运行时群也执行定时指令",
		"schedule_type": "interval", "interval_seconds": 180,
		"target_mode": "members", "target_agent_ids": []string{fx.LeadID},
	})
	if code != http.StatusCreated {
		t.Fatalf("create routine: %d %s", code, body)
	}
	stored, err := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	if err != nil {
		t.Fatalf("load routine: %v", err)
	}
	now = stored.NextRunAt.Time
	run, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, stored.NextRunAt.Time, 1)
	if err != nil || run.Status != "succeeded" {
		t.Fatalf("dispatch for legacy room: run=%+v err=%v", run, err)
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ChatRoom != nil {
		t.Fatalf("legacy runtime must not receive structured chat_room context: %+v", claim.ChatRoom)
	}
	if claim.ChatSessionID != fx.RoomID {
		t.Fatalf("legacy fallback chat_session_id = %q, want %q", claim.ChatSessionID, fx.RoomID)
	}
	if !strings.Contains(claim.ChatMessage, "老运行时群也执行定时指令") {
		t.Fatalf("legacy routine prompt missing instruction:\n%s", claim.ChatMessage)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "老运行时已回复定时任务", "sess-legacy-routine")
	found := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "agent" && strings.Contains(m.Content, "老运行时已回复定时任务") {
			found = true
		}
	}
	if !found {
		t.Fatalf("legacy room did not publish routine reply: %+v", roomMessages(t, fx.RoomID))
	}
}

func TestChatRoomRoutine_RetryReusesMessageAndNoFallbackInMembersMode(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	prevNow := chatRoomRoutineNow
	chatRoomRoutineNow = func() time.Time { return now }
	t.Cleanup(func() { chatRoomRoutineNow = prevNow })

	routine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"name": "重试测试", "instruction": "只发给指定成员",
		"schedule_type": "interval", "interval_seconds": 180,
		"target_mode": "members", "target_agent_ids": []string{fx.Members[1]},
	})
	if code != http.StatusCreated {
		t.Fatalf("create routine: %d %s", code, body)
	}
	stored, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	plannedAt := stored.NextRunAt.Time
	now = plannedAt

	// Make the selected member unavailable: members mode must fail rather than
	// fall back to route/leader or another member.
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now() WHERE id = $1`, parseUUID(fx.Members[1])); err != nil {
		t.Fatalf("archive target agent: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(ctx, `UPDATE agent SET archived_at = NULL WHERE id = $1`, parseUUID(fx.Members[1]))
	})
	run1, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, plannedAt, 1)
	if err == nil {
		t.Fatalf("expected first attempt to fail when selected member unavailable, got run %+v", run1)
	}
	if run1.Status != "failed" || !run1.TriggerMessageID.Valid {
		t.Fatalf("failed attempt should persist trigger_message_id: %+v", run1)
	}
	countRoutineMessages := func() int {
		var n int
		if err := testPool.QueryRow(ctx, `SELECT count(*)::int FROM chat_room_message WHERE room_id = $1 AND message_kind = 'routine'`, fx.RoomID).Scan(&n); err != nil {
			t.Fatalf("count routine messages: %v", err)
		}
		return n
	}
	countTasksForTrigger := func() int {
		var n int
		if err := testPool.QueryRow(ctx, `SELECT count(*)::int FROM chat_room_task WHERE room_id = $1 AND trigger_message_id = $2`, fx.RoomID, run1.TriggerMessageID).Scan(&n); err != nil {
			t.Fatalf("count tasks: %v", err)
		}
		return n
	}
	if got := countRoutineMessages(); got != 1 {
		t.Fatalf("after failed attempt routine messages = %d, want 1", got)
	}
	if got := countTasksForTrigger(); got != 0 {
		t.Fatalf("members-mode failure fell back to other targets: tasks=%d", got)
	}

	// Retry of the same plan reuses the persisted trigger message.
	runRetry, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, plannedAt, 2)
	if err == nil {
		t.Fatalf("expected retry to still fail while member unavailable, got %+v", runRetry)
	}
	if got := countRoutineMessages(); got != 1 {
		t.Fatalf("failed retry duplicated routine message: count=%d", got)
	}

	// Member becomes available: next retry succeeds and does not duplicate
	// message or task.
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = NULL WHERE id = $1`, parseUUID(fx.Members[1])); err != nil {
		t.Fatalf("restore target agent: %v", err)
	}
	runOK, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, plannedAt, 3)
	if err != nil {
		t.Fatalf("retry after restore: %v", err)
	}
	if runOK.Status != "succeeded" || runOK.TriggerMessageID != run1.TriggerMessageID {
		t.Fatalf("retry success should reuse trigger message: %+v", runOK)
	}
	if got := countRoutineMessages(); got != 1 {
		t.Fatalf("successful retry duplicated routine message: count=%d", got)
	}
	if got := countTasksForTrigger(); got != 1 {
		t.Fatalf("successful retry tasks = %d, want 1", got)
	}
}

func TestChatRoomRoutine_FinalFailureAdvancesAndArchivedRoomResumes(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	prevNow := chatRoomRoutineNow
	chatRoomRoutineNow = func() time.Time { return now }
	t.Cleanup(func() { chatRoomRoutineNow = prevNow })

	// Final attempt failure advances next_run_at so the scheduler is not wedged.
	routine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "最终失败推进计划", "schedule_type": "interval", "interval_seconds": 180,
		"target_mode": "members", "target_agent_ids": []string{fx.Members[1]},
	})
	if code != http.StatusCreated {
		t.Fatalf("create routine: %d %s", code, body)
	}
	stored, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	plannedAt := stored.NextRunAt.Time
	now = plannedAt
	if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now() WHERE id = $1`, parseUUID(fx.Members[1])); err != nil {
		t.Fatalf("archive target agent: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(ctx, `UPDATE agent SET archived_at = NULL WHERE id = $1`, parseUUID(fx.Members[1]))
	})
	finalRun, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, stored, plannedAt, chatRoomRoutineMaxAttempts)
	if err != nil {
		t.Fatalf("final attempt should return nil error after recording failure: %v", err)
	}
	if finalRun.Status != "failed" {
		t.Fatalf("final run status = %q, want failed", finalRun.Status)
	}
	afterFail, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(routine.ID))
	if !afterFail.NextRunAt.Valid || !afterFail.NextRunAt.Time.After(plannedAt) {
		t.Fatalf("final failure did not advance next_run_at: %+v", afterFail)
	}
	if afterFail.Status != "active" {
		t.Fatalf("routine status after final failure = %q, want active", afterFail.Status)
	}

	// Archiving a room skips and advances the plan; unarchiving lets the next
	// occurrence fire instead of staying stuck on the consumed plan time.
	archiveRoutine, code, body := createRoutineViaHandler(t, fx.RoomID, map[string]any{
		"instruction": "归档群恢复", "schedule_type": "interval", "interval_seconds": 180,
		"target_mode": "members", "target_agent_ids": []string{fx.LeadID},
	})
	if code != http.StatusCreated {
		t.Fatalf("create archive routine: %d %s", code, body)
	}
	storedArchive, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(archiveRoutine.ID))
	archivePlan := storedArchive.NextRunAt.Time
	now = archivePlan
	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET status = 'archived' WHERE id = $1`, parseUUID(fx.RoomID)); err != nil {
		t.Fatalf("archive room: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(ctx, `UPDATE chat_room SET status = 'active' WHERE id = $1`, parseUUID(fx.RoomID))
	})
	skipped, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, storedArchive, archivePlan, 1)
	if err != nil || skipped.Status != "skipped" || skipped.Error != "room_inactive" {
		t.Fatalf("archived room dispatch = %+v err=%v", skipped, err)
	}
	afterArchive, _ := testHandler.Queries.GetChatRoomRoutine(ctx, parseUUID(archiveRoutine.ID))
	if !afterArchive.NextRunAt.Valid || !afterArchive.NextRunAt.Time.After(archivePlan) || afterArchive.Status != "active" {
		t.Fatalf("archived skip did not advance routine: %+v", afterArchive)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET status = 'active' WHERE id = $1`, parseUUID(fx.RoomID)); err != nil {
		t.Fatalf("unarchive room: %v", err)
	}
	now = afterArchive.NextRunAt.Time
	resumed, err := testHandler.DispatchChatRoomRoutineForPlan(ctx, afterArchive, afterArchive.NextRunAt.Time, 1)
	if err != nil || resumed.Status != "succeeded" {
		t.Fatalf("resumed dispatch after unarchive = %+v err=%v", resumed, err)
	}
}
