package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const dawe100RoomReplyLaneMetadata = `{"cli_version":"0.16.0-phase1.94","capabilities":["chat-room-v1","chat-room-internal-v1","chat-room-reply-lane-v1","chat-room-route-v1","rpc-v1"]}`

func setTestRuntimeStatus(t *testing.T, runtimeID, status string) {
	t.Helper()
	var previous string
	if err := testPool.QueryRow(context.Background(), `SELECT status FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&previous); err != nil {
		t.Fatalf("read runtime status: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE agent_runtime SET status = $2 WHERE id = $1`, runtimeID, status); err != nil {
		t.Fatalf("update runtime status: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET status = $2 WHERE id = $1`, runtimeID, previous)
	})
}

func setTestRuntimeMaxConcurrentTasks(t *testing.T, runtimeID string, limit int) {
	t.Helper()
	var previous string
	if err := testPool.QueryRow(context.Background(), `SELECT COALESCE(max_concurrent_tasks::text, '') FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&previous); err != nil {
		t.Fatalf("read runtime max concurrency: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE agent_runtime SET max_concurrent_tasks = $2 WHERE id = $1`, runtimeID, limit); err != nil {
		t.Fatalf("update runtime max concurrency: %v", err)
	}
	t.Cleanup(func() {
		if previous == "" {
			_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET max_concurrent_tasks = NULL WHERE id = $1`, runtimeID)
		} else {
			_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET max_concurrent_tasks = $2::int WHERE id = $1`, runtimeID, previous)
		}
	})
}

func claimTaskOnLaneForTest(t *testing.T, runtimeID, lane string) *db.AgentTaskQueue {
	t.Helper()
	task, err := testHandler.TaskService.ClaimTaskForRuntimeOnLane(context.Background(), parseUUID(runtimeID), lane)
	if err != nil {
		t.Fatalf("ClaimTaskForRuntimeOnLane(%s): %v", lane, err)
	}
	return task
}

func claimViaBatchHandlerOnLane(t *testing.T, runtimeID, lane string) (*AgentTaskResponse, bool) {
	t.Helper()
	body := map[string]any{
		"daemon_id":   "dawe100-test-daemon",
		"runtime_ids": []string{runtimeID},
		"max_tasks":   1,
		"lane":        lane,
	}
	req := newRequest(http.MethodPost, "/api/daemon/tasks/claim", body)
	w := httptest.NewRecorder()
	testHandler.ClaimTasksByRuntime(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ClaimTasksByRuntime(lane=%s): expected 200, got %d: %s", lane, w.Code, w.Body.String())
	}
	var out struct {
		Tasks              []AgentTaskResponse `json:"tasks"`
		ReplyLaneSupported bool                `json:"reply_lane_supported"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode batch claim: %v", err)
	}
	if len(out.Tasks) == 0 {
		return nil, out.ReplyLaneSupported
	}
	return &out.Tasks[0], out.ReplyLaneSupported
}

func findRoomTaskResponse(t *testing.T, detail ChatRoomResponse, roomTaskID string) ChatRoomTaskResponse {
	t.Helper()
	for _, item := range detail.Tasks {
		if item.ID == roomTaskID {
			return item
		}
	}
	t.Fatalf("room task %s missing from room detail tasks: %+v", roomTaskID, detail.Tasks)
	return ChatRoomTaskResponse{}
}

func roomTaskQueueLane(t *testing.T, agentTaskID string) string {
	t.Helper()
	var lane string
	if err := testPool.QueryRow(context.Background(),
		`SELECT lane FROM agent_task_queue WHERE id = $1`, agentTaskID).Scan(&lane); err != nil {
		t.Fatalf("read task lane: %v", err)
	}
	return lane
}

// TestChatRoomDB_ReplyLaneIsolationFromSaturatedOrdinaryQueue is the DAWE-100
// core isolation test: an active in_place-style ordinary task AND an active
// hidden maintenance task saturate both the per-agent and the runtime ordinary
// capacity, and an ordinary task is queued behind them. Sending a group message
// must still create a room_reply task that is immediately claimable on the
// reserved lane, while the ordinary claim path stays blocked until the ordinary
// capacity is freed (and the room reply does not consume that ordinary quota).
func TestChatRoomDB_ReplyLaneIsolationFromSaturatedOrdinaryQueue(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, dawe100RoomReplyLaneMetadata)
	setTestRuntimeMaxConcurrentTasks(t, runtimeID, 1)
	fx := newChatRoomTestFixture(t, "", 2)
	memberID := fx.Members[1]

	// Ordinary long task (issue-bound) on the same agent + runtime.
	longIssue := dbfx.Issue(t, uniqueRoomName("InPlaceLongTask"))
	longTaskID := dbfx.Task(t, memberID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   longIssue,
		"status":     "running",
		"priority":   2,
		"started_at": testutil.Raw("now()"),
		"lane":       protocol.TaskLaneDefault,
	})
	// Active hidden maintenance task on the same agent + runtime, ordinary lane.
	maintenanceTaskID := dbfx.Task(t, memberID, testutil.Cols{
		"runtime_id": runtimeID,
		"status":     "running",
		"priority":   0,
		"started_at": testutil.Raw("now()"),
		"context":    testutil.Raw(`'{"internal_kind":"memory_review"}'::jsonb`),
		"lane":       protocol.TaskLaneDefault,
	})
	// Another ordinary task queued behind the saturated ordinary capacity.
	ordinaryIssue := dbfx.Issue(t, uniqueRoomName("OrdinaryQueuedTask"))
	ordinaryQueuedID := dbfx.Task(t, memberID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   ordinaryIssue,
		"status":     "queued",
		"priority":   2,
		"lane":       protocol.TaskLaneDefault,
	})

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 在吗")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("@member room tasks = %+v, want only %s", tasks, memberID)
	}
	roomTask := roomTaskByID(t, tasks[0].ID)
	if !roomTask.AgentTaskID.Valid {
		t.Fatal("room reply task has no backing agent task")
	}
	roomAgentTaskID := uuidToString(roomTask.AgentTaskID)
	if got := roomTaskQueueLane(t, roomAgentTaskID); got != protocol.TaskLaneRoomReply {
		t.Fatalf("room reply agent_task_queue.lane = %q, want %q", got, protocol.TaskLaneRoomReply)
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	if got := findRoomTaskResponse(t, detail, tasks[0].ID).Lane; got != protocol.TaskLaneRoomReply {
		t.Fatalf("room detail task lane = %q, want %q", got, protocol.TaskLaneRoomReply)
	}

	// Ordinary lane claim stays blocked by the saturated per-agent/runtime caps.
	if got := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault); got != nil {
		t.Fatalf("default lane claimed %s while ordinary capacity was saturated, want nil", uuidToString(got.ID))
	}

	// Reserved room_reply lane claims the new member reply immediately.
	claimed := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneRoomReply)
	if claimed == nil || uuidToString(claimed.ID) != roomAgentTaskID {
		t.Fatalf("room_reply claim = %+v, want %s", claimed, roomAgentTaskID)
	}
	if got := roomTaskQueueLane(t, roomAgentTaskID); got != protocol.TaskLaneRoomReply {
		t.Fatalf("claimed room reply lane = %q, want %q", got, protocol.TaskLaneRoomReply)
	}

	// The room reply must not consume ordinary capacity: after the ordinary
	// long/maintenance tasks finish, the queued ordinary task is claimed even
	// while the room reply is still active (dispatched).
	for _, id := range []string{longTaskID, maintenanceTaskID} {
		if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, id); err != nil {
			t.Fatalf("complete saturating ordinary task %s: %v", id, err)
		}
	}
	ordinary := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault)
	if ordinary == nil || uuidToString(ordinary.ID) != ordinaryQueuedID {
		t.Fatalf("default lane claim after ordinary capacity freed = %+v, want %s", ordinary, ordinaryQueuedID)
	}
	// And no second room task is claimable from the ordinary lane.
	if again := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneRoomReply); again != nil {
		t.Fatalf("room_reply lane claimed extra task %s, want nil", uuidToString(again.ID))
	}
}

// TestChatRoomDB_ReplyLaneLegacyRuntimeGate pins the capability gate: a 0.13.0
// runtime without chat-room-reply-lane-v1 stays on the legacy default lane and
// still replies through the existing shared queue.
func TestChatRoomDB_ReplyLaneLegacyRuntimeGate(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":[]}`)
	fx := newChatRoomTestFixture(t, "", 2)
	memberID := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 旧运行时也回复")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("legacy room tasks = %+v, want only %s", tasks, memberID)
	}
	roomTask := roomTaskByID(t, tasks[0].ID)
	agentTaskID := uuidToString(roomTask.AgentTaskID)
	if got := roomTaskQueueLane(t, agentTaskID); got != protocol.TaskLaneDefault {
		t.Fatalf("legacy room task lane = %q, want %q", got, protocol.TaskLaneDefault)
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	if got := findRoomTaskResponse(t, detail, tasks[0].ID).Lane; got != protocol.TaskLaneDefault {
		t.Fatalf("legacy room detail lane = %q, want %q", got, protocol.TaskLaneDefault)
	}
	// The legacy task is claimed by the ordinary default-lane claim path.
	claimed := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault)
	if claimed == nil || uuidToString(claimed.ID) != agentTaskID {
		t.Fatalf("legacy default lane claim = %+v, want %s", claimed, agentTaskID)
	}
	if got := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneRoomReply); got != nil {
		t.Fatalf("room_reply lane claimed legacy task %s, want nil", uuidToString(got.ID))
	}
}

// TestChatRoomDB_ReplyLaneLifecycleStreamsAndPersistsOnce covers the new-lane
// reply end to end: lane-scoped claim via the daemon batch handler, start,
// complete -> exactly one persisted agent room message, continuation target
// updated, and the batch claim response advertises reply_lane_supported.
func TestChatRoomDB_ReplyLaneLifecycleStreamsAndPersistsOnce(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, dawe100RoomReplyLaneMetadata)
	fx := newChatRoomTestFixture(t, "", 2)
	memberID := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 说说方案")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("room tasks = %+v, want only %s", tasks, memberID)
	}
	roomTask := roomTaskByID(t, tasks[0].ID)
	expectedAgentTaskID := uuidToString(roomTask.AgentTaskID)

	// Ordinary lane sees nothing for this room reply.
	if got, supported := claimViaBatchHandlerOnLane(t, runtimeID, protocol.TaskLaneDefault); got != nil || !supported {
		t.Fatalf("default batch claim = %+v supported=%v, want empty + supported", got, supported)
	}
	claim, supported := claimViaBatchHandlerOnLane(t, runtimeID, protocol.TaskLaneRoomReply)
	if !supported {
		t.Fatal("batch claim response did not advertise reply_lane_supported")
	}
	if claim == nil || claim.ID != expectedAgentTaskID {
		t.Fatalf("room_reply batch claim = %+v, want %s", claim, expectedAgentTaskID)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "这是成员乙的正式回复。", "")

	var persisted int
	if err := testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'agent' AND sender_id = $2
		  AND task_id = $3 AND message_kind = 'message'`,
		fx.RoomID, memberID, expectedAgentTaskID).Scan(&persisted); err != nil {
		t.Fatalf("count persisted reply: %v", err)
	}
	if persisted != 1 {
		t.Fatalf("persisted reply messages = %d, want exactly 1", persisted)
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	task := findRoomTaskResponse(t, detail, tasks[0].ID)
	if task.State != "completed" {
		t.Fatalf("room task state = %q, want completed", task.State)
	}
	if task.Lane != protocol.TaskLaneRoomReply {
		t.Fatalf("completed room task lane = %q, want room_reply", task.Lane)
	}
	agentID, source, _ := roomContinuationState(t, fx.RoomID)
	if agentID != memberID || source != roomContinuationSourceMember {
		t.Fatalf("continuation state = agent:%s source:%s, want member %s", agentID, source, memberID)
	}
}

// TestChatRoomDB_ReplyLaneOfflineTargetFailsVisibly verifies that an offline
// new-lane target produces a visible system notice and no stuck queued reply
// task, instead of leaving a perpetual "typing" row.
func TestChatRoomDB_ReplyLaneOfflineTargetFailsVisibly(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, dawe100RoomReplyLaneMetadata)
	fx := newChatRoomTestFixture(t, "", 2)
	memberID := fx.Members[1]
	setTestRuntimeStatus(t, runtimeID, "offline")

	msg, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 你在吗")
	if len(tasks) != 0 {
		t.Fatalf("offline target created room tasks = %+v, want none", tasks)
	}
	rows := roomMessages(t, fx.RoomID)
	var systemNotice string
	for _, m := range rows {
		if m.SenderType == "system" && m.MessageKind == "system" && strings.Contains(m.Content, "没能交给") {
			systemNotice = m.Content
		}
	}
	if systemNotice == "" {
		t.Fatalf("offline target did not post a visible failure notice; messages=%+v", rows)
	}
	if !strings.Contains(systemNotice, fx.Names[memberID]) || !strings.Contains(systemNotice, "离线") {
		t.Fatalf("visible notice %q missing target name/offline reason", systemNotice)
	}
	_ = msg
}

// TestChatRoomDB_ReplyLaneStopCancels covers the retained stop capability on
// the new lane: stopping a running room reply cancels its backing agent task
// and leaves the room task in a terminal cancelled state with a visible notice.
func TestChatRoomDB_ReplyLaneStopCancels(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, dawe100RoomReplyLaneMetadata)
	fx := newChatRoomTestFixture(t, "", 2)
	memberID := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 讲个长方案")
	if len(tasks) != 1 {
		t.Fatalf("room tasks = %+v, want 1", tasks)
	}
	claim, _ := claimViaBatchHandlerOnLane(t, runtimeID, protocol.TaskLaneRoomReply)
	if claim == nil {
		t.Fatal("room_reply task was not claimable")
	}
	startRoomAgentTask(t, claim.ID)
	w := callChatRoomHandler(t, testHandler.StopChatRoomTask, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/tasks/"+tasks[0].ID+"/stop", nil,
		map[string]string{"roomId": fx.RoomID, "taskId": tasks[0].ID})
	if w.Code != http.StatusOK {
		t.Fatalf("StopChatRoomTask: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var agentStatus string
	if err := testPool.QueryRow(context.Background(), `SELECT status FROM agent_task_queue WHERE id = $1`, claim.ID).Scan(&agentStatus); err != nil {
		t.Fatalf("read cancelled agent task: %v", err)
	}
	if agentStatus != "cancelled" {
		t.Fatalf("agent task status after stop = %q, want cancelled", agentStatus)
	}
	if got := roomTaskByID(t, tasks[0].ID).State; got != "cancelled" {
		t.Fatalf("room task state after stop = %q, want cancelled", got)
	}
	var notices int
	if err := testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'system' AND content LIKE '%已停止这条回复%'`, fx.RoomID).Scan(&notices); err != nil {
		t.Fatalf("count stop notice: %v", err)
	}
	if notices == 0 {
		t.Fatal("stop did not post its visible system notice")
	}
}

// TestClaimTasksByRuntime_ReplyLaneValidation pins the claim endpoint's lane
// validation and capability flag for empty responses.
func TestClaimTasksByRuntime_ReplyLaneValidation(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	got, supported := claimViaBatchHandlerOnLane(t, runtimeID, protocol.TaskLaneRoomReply)
	if got != nil {
		t.Fatalf("unexpected task claimed: %+v", got)
	}
	if !supported {
		t.Fatal("empty batch claim response did not advertise reply_lane_supported")
	}
	body := map[string]any{
		"daemon_id":   "dawe100-test-daemon",
		"runtime_ids": []string{runtimeID},
		"max_tasks":   1,
		"lane":        "unknown-lane",
	}
	req := newRequest(http.MethodPost, "/api/daemon/tasks/claim", body)
	w := httptest.NewRecorder()
	testHandler.ClaimTasksByRuntime(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid lane status = %d, want 400: %s", w.Code, w.Body.String())
	}
}
