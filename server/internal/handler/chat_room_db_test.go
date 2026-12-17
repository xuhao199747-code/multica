package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/llm"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// ---- Fixtures ----

type chatRoomTestFixture struct {
	RoomID   string
	SquadID  string
	LeadID   string
	LeadName string
	Members  []string
	Names    map[string]string
}

func uniqueRoomName(prefix string) string {
	return fmt.Sprintf("%s-%s", prefix, uuid.NewString()[:8])
}

func cleanupRoomRows(t *testing.T, roomID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		testPool.Exec(ctx, `DELETE FROM agent_task_queue WHERE id IN (
			SELECT agent_task_id FROM chat_room_task WHERE room_id = $1 AND agent_task_id IS NOT NULL
		)`, roomID)
		for _, table := range []string{
			"chat_room_approval", "chat_room_summary", "chat_room_memory",
			"chat_room_message", "chat_room_task", "chat_room_member",
		} {
			testPool.Exec(ctx, `DELETE FROM `+table+` WHERE room_id = $1`, roomID)
		}
		testPool.Exec(ctx, `DELETE FROM chat_room WHERE id = $1`, roomID)
	})
}

func createRoomTestAgent(t *testing.T, name string) string {
	t.Helper()
	return createHandlerTestAgent(t, uniqueRoomName(name), []byte("[]"))
}

func createRoomTestSquad(t *testing.T, leaderID string, memberIDs ...string) string {
	t.Helper()
	name := uniqueRoomName("Squad")
	squadID := dbfx.Insert(t, "squad", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         name,
		"description":  "",
		"leader_id":    leaderID,
		"creator_id":   testUserID,
	})
	for _, memberID := range memberIDs {
		dbfx.InsertNoID(t, "squad_member", testutil.Cols{
			"squad_id":    squadID,
			"member_type": "agent",
			"member_id":   memberID,
			"role":        "",
		}, "squad_id = $1 AND member_type = 'agent' AND member_id = $2", squadID, memberID)
	}
	return squadID
}

func callChatRoomHandler(t *testing.T, fn http.HandlerFunc, method, path string, body any, params map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequest(method, path, body)
	if len(params) > 0 {
		rctx := chi.NewRouteContext()
		for k, v := range params {
			rctx.URLParams.Add(k, v)
		}
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	}
	req = withChatTestWorkspaceCtx(t, req)
	w := httptest.NewRecorder()
	fn(w, req)
	return w
}

func callAgentRoomHandler(t *testing.T, fn http.HandlerFunc, method, path string, body any, taskID string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequest(method, path, body)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Task-ID", taskID)
	req = withChatTestWorkspaceCtx(t, req)
	w := httptest.NewRecorder()
	fn(w, req)
	return w
}

func createRoomViaHandler(t *testing.T, squadID, projectID string) ChatRoomResponse {
	t.Helper()
	body := map[string]any{"squad_id": squadID}
	if projectID != "" {
		body["project_id"] = projectID
	}
	w := callChatRoomHandler(t, testHandler.CreateChatRoom, http.MethodPost, "/api/chat/rooms", body, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateChatRoom: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var room ChatRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &room); err != nil {
		t.Fatalf("decode room: %v", err)
	}
	cleanupRoomRows(t, room.ID)
	return room
}

func newChatRoomTestFixture(t *testing.T, projectID string, extraMembers int) chatRoomTestFixture {
	t.Helper()
	requireDB(t)
	leadID := createRoomTestAgent(t, "RoomLead")
	memberIDs := make([]string, 0, extraMembers)
	for i := 0; i < extraMembers; i++ {
		memberIDs = append(memberIDs, createRoomTestAgent(t, fmt.Sprintf("RoomMember%d", i+1)))
	}
	squadID := createRoomTestSquad(t, leadID, memberIDs...)
	room := createRoomViaHandler(t, squadID, projectID)
	names := map[string]string{}
	all := append([]string{leadID}, memberIDs...)
	for _, id := range all {
		agent, err := testHandler.Queries.GetAgent(context.Background(), parseUUID(id))
		if err != nil {
			t.Fatalf("load agent: %v", err)
		}
		names[id] = agent.Name
	}
	return chatRoomTestFixture{
		RoomID:   room.ID,
		SquadID:  squadID,
		LeadID:   leadID,
		LeadName: names[leadID],
		Members:  append([]string{leadID}, memberIDs...),
		Names:    names,
	}
}

func getChatRoomDetail(t *testing.T, roomID string) ChatRoomResponse {
	t.Helper()
	w := callChatRoomHandler(t, testHandler.GetChatRoom, http.MethodGet, "/api/chat/rooms/"+roomID, nil, map[string]string{"roomId": roomID})
	if w.Code != http.StatusOK {
		t.Fatalf("GetChatRoom: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var room ChatRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &room); err != nil {
		t.Fatalf("decode room: %v", err)
	}
	return room
}

func sendRoomMessage(t *testing.T, roomID, content string) (ChatRoomMessageResponse, []ChatRoomTaskResponse) {
	t.Helper()
	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost, "/api/chat/rooms/"+roomID+"/messages",
		map[string]any{"content": content}, map[string]string{"roomId": roomID})
	if w.Code != http.StatusCreated {
		t.Fatalf("SendChatRoomMessage: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Message ChatRoomMessageResponse `json:"message"`
		Tasks   []ChatRoomTaskResponse  `json:"tasks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode send room message: %v", err)
	}
	return out.Message, out.Tasks
}

func claimNextRoomTask(t *testing.T, runtimeID string) *AgentTaskResponse {
	t.Helper()
	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/claim", nil)
	req = withURLParam(req, "runtimeId", runtimeID)
	w := httptest.NewRecorder()
	testHandler.ClaimTaskByRuntime(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ClaimTaskByRuntime: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Task *AgentTaskResponse `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if out.Task == nil {
		t.Fatalf("no task claimed: %s", w.Body.String())
	}
	return out.Task
}

func startRoomAgentTask(t *testing.T, taskID string) {
	t.Helper()
	req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/start", nil), "taskId", taskID)
	testutil.Call(t, testHandler.StartTask, req).Want(http.StatusOK)
}

func completeRoomAgentTask(t *testing.T, taskID, output, sessionID string) {
	t.Helper()
	req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/complete", map[string]any{
		"output": output, "session_id": sessionID,
	}), "taskId", taskID)
	testutil.Call(t, testHandler.CompleteTask, req).Want(http.StatusOK)
}

func roomMessages(t *testing.T, roomID string) []db.ChatRoomMessage {
	t.Helper()
	w := callChatRoomHandler(t, testHandler.ListChatRoomMessages, http.MethodGet, "/api/chat/rooms/"+roomID+"/messages", nil, map[string]string{"roomId": roomID})
	if w.Code != http.StatusOK {
		t.Fatalf("ListChatRoomMessages: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Messages []ChatRoomMessageResponse `json:"messages"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	rows, err := testHandler.Queries.ListChatRoomMessagesAfter(context.Background(), parseUUID(roomID), 0, 500)
	if err != nil {
		t.Fatalf("load room messages: %v", err)
	}
	_ = out
	return rows
}

func roomTaskByID(t *testing.T, taskID string) db.ChatRoomTask {
	t.Helper()
	task, err := testHandler.Queries.GetChatRoomTask(context.Background(), parseUUID(taskID))
	if err != nil {
		t.Fatalf("load room task %s: %v", taskID, err)
	}
	return task
}

// makeRoomQuiet backdates visible room activity so the debounce window passes
// without sleeping in tests.
func makeRoomQuiet(t *testing.T, roomID string) {
	t.Helper()
	ctx := context.Background()
	past := time.Now().Add(-2 * ChatRoomInternalQuietPeriod)
	for _, q := range []string{
		`UPDATE chat_room SET updated_at = $2 WHERE id = $1`,
		`UPDATE chat_room_message SET created_at = $2 WHERE room_id = $1`,
		`UPDATE chat_room_task SET updated_at = $2 WHERE room_id = $1 AND kind NOT IN ('memory_review', 'room_summary')`,
	} {
		if _, err := testPool.Exec(ctx, q, roomID, past); err != nil {
			t.Fatalf("make room quiet: %v", err)
		}
	}
}

// scheduleRoomInternal runs the real maintenance scheduler for one room after
// its quiet window has elapsed.
func scheduleRoomInternal(t *testing.T, roomID string) bool {
	t.Helper()
	makeRoomQuiet(t, roomID)
	return testHandler.scheduleChatRoomInternalMaintenance(context.Background(), parseUUID(roomID), time.Now(), ChatRoomInternalQuietPeriod)
}

func seedRoomMessage(t *testing.T, roomID, content string) {
	t.Helper()
	ctx := context.Background()
	roomUUID := parseUUID(roomID)
	seq, err := testHandler.Queries.NextChatRoomSequence(ctx, roomUUID)
	if err != nil {
		t.Fatalf("allocate seq: %v", err)
	}
	if _, err := testHandler.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Sequence: seq,
		SenderType: "member", SenderID: parseUUID(testUserID), Content: content, MessageKind: "message",
	}); err != nil {
		t.Fatalf("seed room message: %v", err)
	}
}

// ---- Acceptance 1 & 7: create snapshot, manual sync, member add/remove ----

func TestChatRoomDB_CreateSnapshotAndMemberSync(t *testing.T) {
	requireDB(t)
	leadID := createRoomTestAgent(t, "SnapshotLead")
	a1 := createRoomTestAgent(t, "SnapshotA1")
	a2 := createRoomTestAgent(t, "SnapshotA2")
	squadID := createRoomTestSquad(t, leadID, a1)
	projectID := createChatProjectTestProject(t, testWorkspaceID, "Room Project", "项目群上下文")
	room := createRoomViaHandler(t, squadID, projectID)
	if room.ProjectID == nil || *room.ProjectID != projectID {
		t.Fatalf("room project = %v, want %s", room.ProjectID, projectID)
	}
	if len(room.Members) != 2 {
		t.Fatalf("snapshot members = %d, want leader + 1 agent: %+v", len(room.Members), room.Members)
	}
	roles := map[string]string{}
	for _, m := range room.Members {
		roles[m.AgentID] = m.Role
	}
	if roles[leadID] != "leader" || roles[a1] != "member" {
		t.Fatalf("snapshot roles = %+v", roles)
	}
	if _, ok := roles[a2]; ok {
		t.Fatal("agent added to squad after room creation must not auto-join")
	}

	// Add a2 to the squad after creation: room stays unchanged until manual sync.
	dbfx.InsertNoID(t, "squad_member", testutil.Cols{
		"squad_id": squadID, "member_type": "agent", "member_id": a2, "role": "",
	}, "squad_id = $1 AND member_type = 'agent' AND member_id = $2", squadID, a2)
	room = getChatRoomDetail(t, room.ID)
	if len(room.Members) != 2 {
		t.Fatalf("room auto-synced squad change: %+v", room.Members)
	}
	w := callChatRoomHandler(t, testHandler.SyncChatRoomMembers, http.MethodPost, "/api/chat/rooms/"+room.ID+"/sync-squad", nil, map[string]string{"roomId": room.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("SyncChatRoomMembers: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	room = getChatRoomDetail(t, room.ID)
	if len(room.Members) != 3 {
		t.Fatalf("after sync members = %d, want 3", len(room.Members))
	}
	// Remove a1, re-add via members endpoint, and refuse removing the leader.
	w = callChatRoomHandler(t, testHandler.RemoveChatRoomMember, http.MethodDelete, "/api/chat/rooms/"+room.ID+"/members/"+a1, nil,
		map[string]string{"roomId": room.ID, "agentId": a1})
	if w.Code != http.StatusOK {
		t.Fatalf("RemoveChatRoomMember: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.RemoveChatRoomMember, http.MethodDelete, "/api/chat/rooms/"+room.ID+"/members/"+leadID, nil,
		map[string]string{"roomId": room.ID, "agentId": leadID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("removing leader: expected 400, got %d", w.Code)
	}
	w = callChatRoomHandler(t, testHandler.AddChatRoomMember, http.MethodPost, "/api/chat/rooms/"+room.ID+"/members",
		map[string]any{"agent_id": a1}, map[string]string{"roomId": room.ID})
	if w.Code != http.StatusCreated {
		t.Fatalf("AddChatRoomMember: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	room = getChatRoomDetail(t, room.ID)
	if len(room.Members) != 3 {
		t.Fatalf("after re-add members = %d, want 3", len(room.Members))
	}
}

// ---- Acceptance 2: routing without @ -> lead; @member -> target; @all -> all ----

func TestChatRoomDB_RoutingMentions(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	// Plain message -> leader first.
	_, tasks := sendRoomMessage(t, fx.RoomID, "大家好，帮我看看进度")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("plain message tasks = %+v, want only leader %s", tasks, fx.LeadID)
	}
	if tasks[0].AgentTaskID == "" {
		t.Fatal("root task was not linked to an agent task")
	}

	// @member -> only that member.
	_, tasks = sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 请查一下资料")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("@member tasks = %+v, want only %s", tasks, a1)
	}

	// @all -> every available member.
	_, tasks = sendRoomMessage(t, fx.RoomID, "@all 大家各自说一句")
	if len(tasks) != 3 {
		t.Fatalf("@all created %d tasks, want 3", len(tasks))
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		owners[task.OwnerAgentID] = true
	}
	if !owners[fx.LeadID] || !owners[a1] || !owners[a2] {
		t.Fatalf("@all owners = %+v, want all 3", owners)
	}
	// Messages have monotonically increasing sequences.
	msgs := roomMessages(t, fx.RoomID)
	for i := 1; i < len(msgs); i++ {
		if msgs[i].Sequence <= msgs[i-1].Sequence {
			t.Fatalf("sequences not increasing: %d then %d", msgs[i-1].Sequence, msgs[i].Sequence)
		}
	}
}

// ---- Acceptance 3 & 6: assign -> result -> wake lead -> summary complete ----

func TestChatRoomDB_AssignResultWakeLeaderAndComplete(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	a1 := fx.Members[1]
	runtimeID := handlerTestRuntimeID(t)

	var notesMu sync.Mutex
	var notifications []events.Event
	testHandler.Bus.Subscribe(protocol.EventChatRoomNotification, func(e events.Event) {
		notesMu.Lock()
		notifications = append(notifications, e)
		notesMu.Unlock()
	})

	_, tasks := sendRoomMessage(t, fx.RoomID, "请帮我完成调研")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("root task = %+v", tasks)
	}
	leadTask := claimNextRoomTask(t, runtimeID)
	if leadTask.ChatRoom == nil {
		t.Fatal("claim response missing chat_room context")
	}
	if leadTask.ChatRoom.RoomID != fx.RoomID || !leadTask.ChatRoom.IsLeader || leadTask.ChatRoom.Role != "leader" {
		t.Fatalf("unexpected room context: %+v", leadTask.ChatRoom)
	}
	if leadTask.ChatRoom.Instruction != "请帮我完成调研" || len(leadTask.ChatRoom.Members) != 2 {
		t.Fatalf("assignment/roster missing in claim context: %+v", leadTask.ChatRoom)
	}
	if len(leadTask.ChatRoom.Messages) == 0 || leadTask.ChatRoom.Messages[0].Content != "请帮我完成调研" {
		t.Fatalf("incremental messages missing in claim context: %+v", leadTask.ChatRoom.Messages)
	}
	// Feed the real claim payload into the daemon prompt builder: the room
	// context must render the group prompt and commands end to end.
	claimJSON, _ := json.Marshal(leadTask)
	var daemonTask daemon.Task
	if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
		t.Fatalf("decode claim payload into daemon Task: %v", err)
	}
	if daemonTask.ChatRoom == nil {
		t.Fatal("daemon Task lost chat_room context from claim JSON")
	}
	prompt := daemon.BuildPrompt(daemonTask, "claude")
	for _, want := range []string{
		"group chat room", "请帮我完成调研", "multica room assign", "multica room reply",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("daemon room prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, forbidden := range []string{
		"Current assignment", "Expected result", "Task kind", "multica room result", "room result",
		"汇总任务", "最终结果",
	} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("daemon room prompt leaked %q:\n%s", forbidden, prompt)
		}
	}
	// Room tasks must never carry a 1:1 chat_session_id (no bleed into private chat).
	var roomChatSessionID *string
	if err := testPool.QueryRow(context.Background(), `SELECT chat_session_id::text FROM agent_task_queue WHERE id = $1`, leadTask.ID).Scan(&roomChatSessionID); err != nil {
		t.Fatalf("read room task chat_session_id: %v", err)
	}
	if roomChatSessionID != nil {
		t.Fatalf("room task leaked chat_session_id = %s", *roomChatSessionID)
	}
	startRoomAgentTask(t, leadTask.ID)

	// Leader assigns a sub-task to member a1.
	w := callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign", map[string]any{
		"agent_name": fx.Names[a1], "instruction": "调研竞品并给出三点结论", "expected_result": "三点结论",
	}, leadTask.ID)
	if w.Code != http.StatusCreated {
		t.Fatalf("AgentRoomAssign: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var assignOut struct {
		Task ChatRoomTaskResponse `json:"task"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &assignOut)
	if assignOut.Task.OwnerAgentID != a1 || assignOut.Task.AgentTaskID == "" {
		t.Fatalf("assignment task = %+v", assignOut.Task)
	}
	if msgs := roomMessages(t, fx.RoomID); func() bool {
		for _, m := range msgs {
			if m.MessageKind == "assignment" && strings.Contains(m.Content, "调研竞品") {
				return true
			}
		}
		return false
	}() == false {
		t.Fatalf("assignment is not visible in room messages: %+v", msgs)
	}

	// Leader ends its turn after delegating (it is waiting for the member).
	completeRoomAgentTask(t, leadTask.ID, "已派给成员 A1，等待结果", "sess-lead-root")
	// Lead root completion with an active child must NOT emit a final notification.
	notesMu.Lock()
	if len(notifications) != 0 {
		t.Fatalf("lead completion while child is active emitted notification: %+v", notifications)
	}
	notesMu.Unlock()

	// Member claims, starts and explicitly publishes its result.
	memberTask := claimNextRoomTask(t, runtimeID)
	if memberTask.ChatRoom == nil || memberTask.ChatRoom.TaskKind != "assignment" || memberTask.ChatRoom.Instruction != "调研竞品并给出三点结论" {
		t.Fatalf("member claim context = %+v", memberTask.ChatRoom)
	}
	startRoomAgentTask(t, memberTask.ID)
	w = callAgentRoomHandler(t, testHandler.AgentRoomResult, http.MethodPost, "/api/room/result",
		map[string]any{"content": "A1 调研结论：方案甲可行"}, memberTask.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("AgentRoomResult: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	// Daemon completion after explicit result must not duplicate the message.
	completeRoomAgentTask(t, memberTask.ID, "A1 调研结论：方案甲可行", "sess-member-a1")
	count := 0
	for _, m := range roomMessages(t, fx.RoomID) {
		if strings.Contains(m.Content, "A1 调研结论：方案甲可行") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("result message appears %d times, want 1", count)
	}
	// 成员回复就是普通群消息：不再强制生成队长「汇总」任务或“请给最终汇总”提示词。
	var summaryTasks int
	if err := testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'summary'
	`, fx.RoomID).Scan(&summaryTasks); err != nil {
		t.Fatalf("count summary tasks: %v", err)
	}
	if summaryTasks != 0 {
		t.Fatalf("member completion created %d forced summary tasks, want 0", summaryTasks)
	}
	var activeTasks int
	if err := testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND state IN ('queued', 'running')
	`, fx.RoomID).Scan(&activeTasks); err != nil {
		t.Fatalf("count active tasks: %v", err)
	}
	if activeTasks != 0 {
		t.Fatalf("member completion left %d active tasks, want 0", activeTasks)
	}
	// 最后一条成员回复结束后给大王发一次完成通知。
	notesMu.Lock()
	if len(notifications) != 1 {
		got := len(notifications)
		notesMu.Unlock()
		t.Fatalf("expected exactly 1 completion notification, got %d", got)
	}
	payload, _ := notifications[0].Payload.(map[string]any)
	notesMu.Unlock()
	if payload["kind"] != "final_summary" {
		t.Fatalf("unexpected notification payload: %#v", payload)
	}
	// Member resume pointer is stored per room+agent, independent from 1:1 chat.
	member, err := testHandler.Queries.GetChatRoomMember(context.Background(), parseUUID(fx.RoomID), parseUUID(a1))
	if err != nil {
		t.Fatalf("load room member: %v", err)
	}
	if !member.SessionID.Valid || member.SessionID.String != "sess-member-a1" {
		t.Fatalf("member room session pointer = %+v, want sess-member-a1", member.SessionID)
	}
}

// ---- Acceptance 3 & 6: guardrails -> approval card -> approve/reject ----

func TestChatRoomDB_GuardrailsAndApprovals(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	runtimeID := handlerTestRuntimeID(t)

	_, tasks := sendRoomMessage(t, fx.RoomID, "开始工作")
	leadTask := claimNextRoomTask(t, runtimeID)
	if leadTask.ID == "" || len(tasks) != 1 {
		t.Fatal("setup lead task failed")
	}
	startRoomAgentTask(t, leadTask.ID)

	// 1) concurrent / per-agent guardrail: assign a1 (ok), then a1 again (per-agent max 1).
	w := callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
		map[string]any{"agent_name": fx.Names[a1], "instruction": "子任务一"}, leadTask.ID)
	if w.Code != http.StatusCreated {
		t.Fatalf("first assign: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
		map[string]any{"agent_name": fx.Names[a1], "instruction": "子任务二"}, leadTask.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("per-agent guard: expected 202 approval, got %d: %s", w.Code, w.Body.String())
	}
	var pausedOut struct {
		Status   string                   `json:"status"`
		Approval ChatRoomApprovalResponse `json:"approval"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &pausedOut)
	if pausedOut.Status != "paused" || pausedOut.Approval.Kind != "assign" || pausedOut.Approval.Status != "pending" {
		t.Fatalf("approval response = %+v", pausedOut)
	}
	if !strings.Contains(pausedOut.Approval.Summary, "正在回复中") {
		t.Fatalf("expected per-agent reason, got %q", pausedOut.Approval.Summary)
	}
	// Approval card is visible in the room as message_kind=approval.
	foundCard := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.MessageKind == "approval" && strings.Contains(string(m.Metadata), pausedOut.Approval.ID) {
			foundCard = true
		}
	}
	if !foundCard {
		t.Fatal("approval card message missing in room")
	}
	// Reject -> paused task cancelled, no new agent task enqueued.
	pausedTask := roomTaskByID(t, pausedOut.Approval.TaskID)
	if pausedTask.State != "paused" {
		t.Fatalf("paused task state = %s", pausedTask.State)
	}
	w = callChatRoomHandler(t, testHandler.RejectChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/approvals/"+pausedOut.Approval.ID+"/reject", nil,
		map[string]string{"roomId": fx.RoomID, "approvalId": pausedOut.Approval.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("reject approval: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	pausedTask = roomTaskByID(t, pausedOut.Approval.TaskID)
	if pausedTask.State != "cancelled" {
		t.Fatalf("rejected paused task state = %s, want cancelled", pausedTask.State)
	}
	// Approving a rejected approval returns 404 and creates nothing.
	w = callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/approvals/"+pausedOut.Approval.ID+"/approve", nil,
		map[string]string{"roomId": fx.RoomID, "approvalId": pausedOut.Approval.ID})
	if w.Code != http.StatusNotFound {
		t.Fatalf("approve rejected approval: expected 404, got %d", w.Code)
	}

	// 2) room concurrency limit 2: lead running + a1 queued = 2; assign a2 -> approval, approve -> enqueued.
	w = callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
		map[string]any{"agent_name": fx.Names[a2], "instruction": "子任务二"}, leadTask.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("room concurrency guard: expected 202, got %d: %s", w.Code, w.Body.String())
	}
	var concurrencyOut struct {
		Approval ChatRoomApprovalResponse `json:"approval"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &concurrencyOut)
	if !strings.Contains(concurrencyOut.Approval.Summary, "同时回复的成员已达上限") {
		t.Fatalf("expected room concurrency reason, got %q", concurrencyOut.Approval.Summary)
	}
	w = callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/approvals/"+concurrencyOut.Approval.ID+"/approve", nil,
		map[string]string{"roomId": fx.RoomID, "approvalId": concurrencyOut.Approval.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("approve concurrency: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	approvedTask := roomTaskByID(t, concurrencyOut.Approval.TaskID)
	if approvedTask.State != "queued" || !approvedTask.AgentTaskID.Valid {
		t.Fatalf("approved task = %+v, want queued with agent task", approvedTask)
	}

	// 3) root assignment count limit 8.
	root, err := testHandler.Queries.GetChatRoomTask(context.Background(), parseUUID(tasks[0].RootTaskID))
	if err != nil {
		t.Fatalf("load root task: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE chat_room_task SET assignment_count = 8 WHERE id = $1`, root.ID); err != nil {
		t.Fatalf("set assignment_count: %v", err)
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
		map[string]any{"agent_name": fx.Names[a2], "instruction": "第九次派发"}, leadTask.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("dispatch limit: expected 202, got %d: %s", w.Code, w.Body.String())
	}
	var limitOut struct {
		Approval ChatRoomApprovalResponse `json:"approval"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &limitOut)
	if !strings.Contains(limitOut.Approval.Summary, "上限（8 次）") {
		t.Fatalf("expected assignment limit reason, got %q", limitOut.Approval.Summary)
	}

	// Close this room's active tasks so the shared test runtime only has the
	// next room's tasks to claim (ClaimTaskByRuntime claims across the runtime).
	w = callChatRoomHandler(t, testHandler.StopAllChatRoomTasks, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/stop-all", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("StopAllChatRoomTasks cleanup: %d %s", w.Code, w.Body.String())
	}

	// 4) reply limit 2 per request.
	fx2 := newChatRoomTestFixture(t, "", 2)
	b1, b2 := fx2.Members[1], fx2.Members[2]
	_, _ = sendRoomMessage(t, fx2.RoomID, "开始追问测试")
	leadTask2 := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask2.ID)
	for i := 0; i < 2; i++ {
		w = callAgentRoomHandler(t, testHandler.AgentRoomReply, http.MethodPost, "/api/room/reply",
			map[string]any{"agent_name": fx2.Names[b1], "content": fmt.Sprintf("追问 %d", i+1)}, leadTask2.ID)
		if w.Code != http.StatusCreated {
			t.Fatalf("reply %d: expected 201, got %d: %s", i+1, w.Code, w.Body.String())
		}
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomReply, http.MethodPost, "/api/room/reply",
		map[string]any{"agent_name": fx2.Names[b2], "content": "第三条追问"}, leadTask2.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("reply limit: expected 202, got %d: %s", w.Code, w.Body.String())
	}
	var replyOut struct {
		Approval ChatRoomApprovalResponse `json:"approval"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &replyOut)
	if replyOut.Approval.Kind != "reply" || !strings.Contains(replyOut.Approval.Summary, "追问次数已达上限") {
		t.Fatalf("reply approval = %+v", replyOut.Approval)
	}
	w = callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx2.RoomID+"/approvals/"+replyOut.Approval.ID+"/approve", nil,
		map[string]string{"roomId": fx2.RoomID, "approvalId": replyOut.Approval.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("approve reply: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	approvedReply := roomTaskByID(t, replyOut.Approval.TaskID)
	if approvedReply.State != "queued" || !approvedReply.AgentTaskID.Valid {
		t.Fatalf("approved reply task = %+v", approvedReply)
	}

	// 5) memory limits 32 entries / 500 chars.
	for i := 0; i < chatRoomMaxMemories; i++ {
		if _, err := testHandler.Queries.CreateChatRoomMemory(context.Background(), db.CreateChatRoomMemoryParams{
			ID: parseUUID(uuid.NewString()), RoomID: parseUUID(fx2.RoomID), Text: fmt.Sprintf("事实 %d", i), Origin: "automatic",
		}); err != nil {
			t.Fatalf("seed memory %d: %v", i, err)
		}
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomRemember, http.MethodPost, "/api/room/remember",
		map[string]any{"text": "第 33 条记忆"}, leadTask2.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("memory count limit: expected 202, got %d: %s", w.Code, w.Body.String())
	}
	var memOut struct {
		Approval ChatRoomApprovalResponse `json:"approval"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &memOut)
	if memOut.Approval.Kind != "remember" || !strings.Contains(memOut.Approval.Summary, "群记忆已达上限") {
		t.Fatalf("memory approval = %+v", memOut.Approval)
	}
	w = callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx2.RoomID+"/approvals/"+memOut.Approval.ID+"/approve", nil,
		map[string]string{"roomId": fx2.RoomID, "approvalId": memOut.Approval.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("approve memory count: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	memories, _ := testHandler.Queries.ListChatRoomMemories(context.Background(), parseUUID(fx2.RoomID))
	if len(memories) != chatRoomMaxMemories+1 {
		t.Fatalf("memories after approval = %d, want %d", len(memories), chatRoomMaxMemories+1)
	}
	// Over 500 chars triggers a remember approval too.
	longText := strings.Repeat("长", chatRoomMaxMemoryChars+10)
	w = callAgentRoomHandler(t, testHandler.AgentRoomRemember, http.MethodPost, "/api/room/remember",
		map[string]any{"text": longText}, leadTask2.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("memory length limit: expected 202, got %d: %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &memOut)
	w = callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx2.RoomID+"/approvals/"+memOut.Approval.ID+"/approve", nil,
		map[string]string{"roomId": fx2.RoomID, "approvalId": memOut.Approval.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("approve long memory: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	memories, _ = testHandler.Queries.ListChatRoomMemories(context.Background(), parseUUID(fx2.RoomID))
	truncated := false
	for _, m := range memories {
		if strings.HasPrefix(m.Text, "长长长") {
			if len([]rune(m.Text)) != chatRoomMaxMemoryChars {
				t.Fatalf("approved long memory length = %d, want %d", len([]rune(m.Text)), chatRoomMaxMemoryChars)
			}
			truncated = true
		}
	}
	if !truncated {
		t.Fatal("approved long memory was not stored/truncated to 500 chars")
	}
}

// ---- Acceptance 6: stop / stop-all / reassign + pending approval cleanup ----

func TestChatRoomDB_StopStopAllReassign(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	runtimeID := handlerTestRuntimeID(t)

	// Single stop.
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 任务一")
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tasks))
	}
	_, agentTaskID := taskAgentIDs(t, tasks[0].ID)
	w := callChatRoomHandler(t, testHandler.StopChatRoomTask, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/tasks/"+tasks[0].ID+"/stop",
		nil, map[string]string{"roomId": fx.RoomID, "taskId": tasks[0].ID})
	if w.Code != http.StatusOK {
		t.Fatalf("StopChatRoomTask: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := roomTaskByID(t, tasks[0].ID).State; got != "cancelled" {
		t.Fatalf("stopped room task state = %s", got)
	}
	var agentStatus string
	testPool.QueryRow(context.Background(), `SELECT status FROM agent_task_queue WHERE id = $1`, agentTaskID).Scan(&agentStatus)
	if agentStatus != "cancelled" {
		t.Fatalf("stopped agent task status = %s, want cancelled", agentStatus)
	}

	// Create a paused approval, then stop-all must close both tasks and approval.
	_, _ = sendRoomMessage(t, fx.RoomID, "开始一个请求")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	w = callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
		map[string]any{"agent_name": fx.Names[a1], "instruction": "子任务"}, leadTask.ID)
	if w.Code != http.StatusCreated {
		t.Fatalf("assign: %d %s", w.Code, w.Body.String())
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
		map[string]any{"agent_name": fx.Names[a1], "instruction": "另一个子任务"}, leadTask.ID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("expected paused approval, got %d: %s", w.Code, w.Body.String())
	}
	var paused struct {
		Approval ChatRoomApprovalResponse `json:"approval"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &paused)
	w = callChatRoomHandler(t, testHandler.StopAllChatRoomTasks, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/stop-all", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("StopAllChatRoomTasks: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	approval, err := testHandler.Queries.GetChatRoomApproval(context.Background(), parseUUID(paused.Approval.ID), parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.Status != "rejected" {
		t.Fatalf("stop-all left pending approval status = %s, want rejected", approval.Status)
	}
	if got := roomTaskByID(t, paused.Approval.TaskID).State; got != "cancelled" {
		t.Fatalf("paused task after stop-all = %s, want cancelled", got)
	}
	assertNoPendingRoomApprovals(t, fx.RoomID)
	// Approving after stop-all must be refused (no stale action card).
	w = callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/approvals/"+paused.Approval.ID+"/approve", nil,
		map[string]string{"roomId": fx.RoomID, "approvalId": paused.Approval.ID})
	if w.Code != http.StatusNotFound && w.Code != http.StatusConflict {
		t.Fatalf("approve stopped approval: expected 404/409, got %d", w.Code)
	}

	// Reassign: old task cancelled, new reassign task queued for target agent.
	_, tasks = sendRoomMessage(t, fx.RoomID, "需要重新指派")
	oldTaskID := tasks[0].ID
	w = callChatRoomHandler(t, testHandler.ReassignChatRoomTask, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/tasks/"+oldTaskID+"/reassign", map[string]any{"agent_id": a2},
		map[string]string{"roomId": fx.RoomID, "taskId": oldTaskID})
	if w.Code != http.StatusCreated {
		t.Fatalf("ReassignChatRoomTask: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var reassigned ChatRoomTaskResponse
	_ = json.Unmarshal(w.Body.Bytes(), &reassigned)
	if reassigned.Kind != "reassign" || reassigned.OwnerAgentID != a2 || reassigned.AgentTaskID == "" || reassigned.State != "queued" {
		t.Fatalf("reassigned task = %+v", reassigned)
	}
	if got := roomTaskByID(t, oldTaskID).State; got != "cancelled" {
		t.Fatalf("old task after reassign = %s, want cancelled", got)
	}
}

func assertNoPendingRoomApprovals(t *testing.T, roomID string) {
	t.Helper()
	w := callChatRoomHandler(t, testHandler.ListChatRoomApprovals, http.MethodGet,
		"/api/chat/rooms/"+roomID+"/approvals?pending=true", nil, map[string]string{"roomId": roomID})
	if w.Code != http.StatusOK {
		t.Fatalf("ListChatRoomApprovals pending: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var pending struct {
		Approvals []ChatRoomApprovalResponse `json:"approvals"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pending); err != nil {
		t.Fatalf("decode pending approvals: %v", err)
	}
	if len(pending.Approvals) != 0 {
		t.Fatalf("pending approvals list not empty: %+v", pending.Approvals)
	}
	room := getChatRoomDetail(t, roomID)
	if room.PendingApprovals != 0 {
		t.Fatalf("room detail pending_approvals = %d, want 0", room.PendingApprovals)
	}
	for _, a := range room.Approvals {
		if a.Status == "pending" {
			t.Fatalf("room detail still exposes pending approval: %+v", a)
		}
	}
	var dbPending int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_room_approval WHERE room_id = $1 AND status = 'pending'`, roomID).Scan(&dbPending); err != nil {
		t.Fatalf("count pending approvals: %v", err)
	}
	if dbPending != 0 {
		t.Fatalf("DB still has %d pending approval(s)", dbPending)
	}
}

func TestChatRoomDB_StopReassignClearsPendingApprovals(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	type approvalFixture struct {
		fx            chatRoomTestFixture
		leadRoomTask  string
		leadAgentTask string
		approval      ChatRoomApprovalResponse
		targetAgentID string
	}
	setup := func(t *testing.T) approvalFixture {
		fx := newChatRoomTestFixture(t, "", 2)
		a1, a2 := fx.Members[1], fx.Members[2]
		_, tasks := sendRoomMessage(t, fx.RoomID, "开始一个请求")
		if len(tasks) != 1 {
			t.Fatalf("send tasks = %d", len(tasks))
		}
		leadTask := claimNextRoomTask(t, runtimeID)
		startRoomAgentTask(t, leadTask.ID)
		// First assignment is allowed; second assignment to the same member hits
		// the per-agent limit and becomes a paused task with an approval card.
		w := callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
			map[string]any{"agent_name": fx.Names[a1], "instruction": "子任务"}, leadTask.ID)
		if w.Code != http.StatusCreated {
			t.Fatalf("first assign: %d %s", w.Code, w.Body.String())
		}
		w = callAgentRoomHandler(t, testHandler.AgentRoomAssign, http.MethodPost, "/api/room/assign",
			map[string]any{"agent_name": fx.Names[a1], "instruction": "另一个子任务"}, leadTask.ID)
		if w.Code != http.StatusAccepted {
			t.Fatalf("second assign: expected 202, got %d: %s", w.Code, w.Body.String())
		}
		var paused struct {
			Approval ChatRoomApprovalResponse `json:"approval"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &paused)
		if paused.Approval.Status != "pending" || paused.Approval.TaskID == "" {
			t.Fatalf("expected pending approval, got %+v", paused.Approval)
		}
		return approvalFixture{
			fx: fx, leadRoomTask: tasks[0].ID, leadAgentTask: leadTask.ID,
			approval: paused.Approval, targetAgentID: a2,
		}
	}
	stopTask := func(t *testing.T, roomID, taskID string) {
		t.Helper()
		w := callChatRoomHandler(t, testHandler.StopChatRoomTask, http.MethodPost,
			"/api/chat/rooms/"+roomID+"/tasks/"+taskID+"/stop", nil,
			map[string]string{"roomId": roomID, "taskId": taskID})
		if w.Code != http.StatusOK {
			t.Fatalf("StopChatRoomTask(%s): expected 200, got %d: %s", taskID, w.Code, w.Body.String())
		}
	}

	t.Run("stop actor task clears descendant approval", func(t *testing.T) {
		f := setup(t)
		stopTask(t, f.fx.RoomID, f.leadRoomTask)
		assertNoPendingRoomApprovals(t, f.fx.RoomID)
		approval, err := testHandler.Queries.GetChatRoomApproval(context.Background(), parseUUID(f.approval.ID), parseUUID(f.fx.RoomID))
		if err != nil {
			t.Fatalf("load approval: %v", err)
		}
		if approval.Status != "rejected" {
			t.Fatalf("approval status = %s, want rejected", approval.Status)
		}
		if got := roomTaskByID(t, f.approval.TaskID).State; got != "cancelled" {
			t.Fatalf("paused descendant task state = %s, want cancelled", got)
		}
		w := callChatRoomHandler(t, testHandler.ApproveChatRoomApproval, http.MethodPost,
			"/api/chat/rooms/"+f.fx.RoomID+"/approvals/"+f.approval.ID+"/approve", nil,
			map[string]string{"roomId": f.fx.RoomID, "approvalId": f.approval.ID})
		if w.Code != http.StatusNotFound && w.Code != http.StatusConflict {
			t.Fatalf("approve cleared approval: expected 404/409, got %d", w.Code)
		}
	})

	t.Run("stop paused task clears its approval", func(t *testing.T) {
		f := setup(t)
		stopTask(t, f.fx.RoomID, f.approval.TaskID)
		assertNoPendingRoomApprovals(t, f.fx.RoomID)
		if got := roomTaskByID(t, f.approval.TaskID).State; got != "cancelled" {
			t.Fatalf("paused task state = %s, want cancelled", got)
		}
	})

	t.Run("reassign task clears pending approval and paused children", func(t *testing.T) {
		f := setup(t)
		w := callChatRoomHandler(t, testHandler.ReassignChatRoomTask, http.MethodPost,
			"/api/chat/rooms/"+f.fx.RoomID+"/tasks/"+f.leadRoomTask+"/reassign",
			map[string]any{"agent_id": f.targetAgentID},
			map[string]string{"roomId": f.fx.RoomID, "taskId": f.leadRoomTask})
		if w.Code != http.StatusCreated {
			t.Fatalf("ReassignChatRoomTask: expected 201, got %d: %s", w.Code, w.Body.String())
		}
		assertNoPendingRoomApprovals(t, f.fx.RoomID)
		if got := roomTaskByID(t, f.approval.TaskID).State; got != "cancelled" {
			t.Fatalf("paused descendant after reassign = %s, want cancelled", got)
		}
		if got := roomTaskByID(t, f.leadRoomTask).State; got != "cancelled" {
			t.Fatalf("reassigned task state = %s, want cancelled", got)
		}
	})

	t.Run("stop all clears pending approvals", func(t *testing.T) {
		f := setup(t)
		w := callChatRoomHandler(t, testHandler.StopAllChatRoomTasks, http.MethodPost,
			"/api/chat/rooms/"+f.fx.RoomID+"/stop-all", nil,
			map[string]string{"roomId": f.fx.RoomID})
		if w.Code != http.StatusOK {
			t.Fatalf("StopAllChatRoomTasks: expected 200, got %d: %s", w.Code, w.Body.String())
		}
		assertNoPendingRoomApprovals(t, f.fx.RoomID)
		if got := roomTaskByID(t, f.approval.TaskID).State; got != "cancelled" {
			t.Fatalf("paused task after stop-all = %s, want cancelled", got)
		}
	})
}

func taskAgentIDs(t *testing.T, roomTaskID string) (string, string) {
	t.Helper()
	rt := roomTaskByID(t, roomTaskID)
	if !rt.AgentTaskID.Valid {
		t.Fatalf("room task %s has no agent task", roomTaskID)
	}
	return roomTaskID, uuidToString(rt.AgentTaskID)
}

// ---- Acceptance 5: memory manual protection + real LLM HTTP review/summary ----

func stubRoomLLM(t *testing.T, content string) (*httptest.Server, *int, *string) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	lastPath := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		lastPath = r.Method + " " + r.URL.Path
		mu.Unlock()
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		body := `{"id":"cmpl-room","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":` + jsonString(content) + `},"finish_reason":"stop"}]}`
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, &lastPath
}

func setTestRuntimeMetadata(t *testing.T, runtimeID, metadata string) {
	t.Helper()
	var previous string
	if err := testPool.QueryRow(context.Background(), `SELECT metadata::text FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&previous); err != nil {
		t.Fatalf("read runtime metadata: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE agent_runtime SET metadata = $2::jsonb WHERE id = $1`, runtimeID, metadata); err != nil {
		t.Fatalf("update runtime metadata: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET metadata = $2::jsonb WHERE id = $1`, runtimeID, previous)
	})
}

func TestChatRoomDB_LegacyRuntimeFallbackPromptAndInternalSkip(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 0)

	_, tasks := sendRoomMessage(t, fx.RoomID, "你们好")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ChatRoom != nil {
		t.Fatalf("legacy runtime must not receive structured chat_room context: %+v", claim.ChatRoom)
	}
	if claim.ChatSessionID != fx.RoomID {
		t.Fatalf("legacy fallback chat_session_id = %q, want room id %q", claim.ChatSessionID, fx.RoomID)
	}
	for _, want := range []string{"群聊", "你们好", "自动发送到群里"} {
		if !strings.Contains(claim.ChatMessage, want) {
			t.Fatalf("legacy fallback prompt missing %q:\n%s", want, claim.ChatMessage)
		}
	}
	for _, forbidden := range []string{"multica room assign", "multica room result", "multica room reply"} {
		if strings.Contains(claim.ChatMessage, forbidden) {
			t.Fatalf("legacy fallback prompt leaked unsupported command %q:\n%s", forbidden, claim.ChatMessage)
		}
	}
	// The DB task still must not be turned into a 1:1 chat task.
	var dbChatSessionID *string
	if err := testPool.QueryRow(ctx, `SELECT chat_session_id::text FROM agent_task_queue WHERE id = $1`, claim.ID).Scan(&dbChatSessionID); err != nil {
		t.Fatalf("read task chat_session_id: %v", err)
	}
	if dbChatSessionID != nil {
		t.Fatalf("legacy room task leaked DB chat_session_id = %s", *dbChatSessionID)
	}
	// A legacy daemon (understood here through the chat prompt shape it knows)
	// must still get a usable chat prompt.
	claimJSON, _ := json.Marshal(claim)
	var daemonTask daemon.Task
	if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
		t.Fatalf("decode fallback claim: %v", err)
	}
	prompt := daemon.BuildPrompt(daemonTask, "opencode")
	if !strings.Contains(prompt, "你们好") || !strings.Contains(prompt, "User message") {
		t.Fatalf("legacy daemon prompt unusable:\n%s", prompt)
	}

	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "老运行时也能正常回复", "sess-legacy-room")
	foundReply := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "agent" && strings.Contains(m.Content, "老运行时也能正常回复") {
			foundReply = true
		}
	}
	if !foundReply {
		t.Fatalf("legacy runtime final output not written to room: %+v", roomMessages(t, fx.RoomID))
	}
	// Hidden maintenance tasks must be skipped for runtimes without internal
	// capability, so the leader is not occupied by tasks it cannot render.
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 0 {
		t.Fatalf("legacy runtime received internal maintenance tasks: %+v", internal)
	}
	if scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("legacy runtime scheduler must not enqueue internal maintenance")
	}
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 0 {
		t.Fatalf("legacy runtime scheduler created internal tasks: %+v", internal)
	}
}

func TestChatRoomDB_CompletionPublishesResultMessageImmediately(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)

	_, tasks := sendRoomMessage(t, fx.RoomID, "完成事件测试")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)

	var mu sync.Mutex
	var resultEvents []ChatRoomMessageResponse
	testHandler.Bus.Subscribe(protocol.EventChatRoomMessage, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if payload["room_id"] != fx.RoomID {
			return
		}
		raw, err := json.Marshal(payload["message"])
		if err != nil {
			return
		}
		var msg ChatRoomMessageResponse
		if json.Unmarshal(raw, &msg) == nil && msg.TaskID == claim.ID {
			mu.Lock()
			resultEvents = append(resultEvents, msg)
			mu.Unlock()
		}
	})

	completeRoomAgentTask(t, claim.ID, "最终群回复", "sess-room-completion-event")

	mu.Lock()
	defer mu.Unlock()
	if len(resultEvents) != 1 {
		t.Fatalf("published %d result chat_room:message events, want 1", len(resultEvents))
	}
	if resultEvents[0].Content != "最终群回复" || resultEvents[0].SenderType != "agent" {
		t.Fatalf("result event message = %+v", resultEvents[0])
	}
}

func TestChatRoomDB_StaleRoomTaskAutoFailsWithNotice(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 0)

	_, tasks := sendRoomMessage(t, fx.RoomID, "会卡住的任务")
	if len(tasks) != 1 {
		t.Fatalf("send message tasks = %d", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET updated_at = now() - interval '30 minutes' WHERE id = $1`, tasks[0].ID); err != nil {
		t.Fatalf("make room task stale: %v", err)
	}
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed < 1 {
		t.Fatalf("stale sweep changed = %d, want >= 1", changed)
	}
	roomTask := roomTaskByID(t, tasks[0].ID)
	if roomTask.State != "failed" || !roomTask.CompletedAt.Valid {
		t.Fatalf("stale room task not failed: %+v", roomTask)
	}
	agentTask, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(claim.ID))
	if err != nil {
		t.Fatalf("load agent task: %v", err)
	}
	if agentTask.Status != "cancelled" && agentTask.Status != "failed" {
		t.Fatalf("stale agent task status = %q, want cancelled/failed", agentTask.Status)
	}
	foundNotice := false
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" && strings.Contains(m.Content, "长时间无响应") {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatalf("stale sweep did not post a clear system notice: %+v", roomMessages(t, fx.RoomID))
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	if detail.ActiveTasks != 0 {
		t.Fatalf("room still reports active tasks after sweep: %d", detail.ActiveTasks)
	}
	// A late completion from the old task must not resurrect it.
	completeRoomAgentTask(t, claim.ID, "迟到的回复", "sess-late")
	for _, m := range roomMessages(t, fx.RoomID) {
		if strings.Contains(m.Content, "迟到的回复") {
			t.Fatalf("late completion leaked into room after timeout: %+v", m)
		}
	}
}

func withRoomStubLLM(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prev := testHandler.LLM
	testHandler.LLM = llm.New(llm.Config{APIKey: "test-key", BaseURL: srv.URL})
	t.Cleanup(func() { testHandler.LLM = prev })
}

func TestChatRoomDB_MemoryAutoReviewUsesLeaderRuntimeWithoutLLM(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	roomUUID := parseUUID(fx.RoomID)
	// No server-side MULTICA_LLM_* configuration may be required.
	prevLLM := testHandler.LLM
	testHandler.LLM = nil
	t.Cleanup(func() { testHandler.LLM = prevLLM })

	_, _ = sendRoomMessage(t, fx.RoomID, "项目使用 Go 语言，人工规则：回答要简洁")
	auto1, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "项目使用 Go 语言", Origin: "automatic",
	})
	if err != nil {
		t.Fatalf("seed auto memory: %v", err)
	}
	auto2, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "过期事实", Origin: "automatic",
	})
	if err != nil {
		t.Fatalf("seed auto memory 2: %v", err)
	}
	w := callChatRoomHandler(t, testHandler.CreateChatRoomMemory, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/memories",
		map[string]any{"text": "人工规则：回答要简洁"}, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusCreated {
		t.Fatalf("create manual memory: %d %s", w.Code, w.Body.String())
	}
	var manual ChatRoomMemoryResponse
	_ = json.Unmarshal(w.Body.Bytes(), &manual)
	if !manual.Protected || manual.Origin != "manual" {
		t.Fatalf("manual memory flags = %+v", manual)
	}

	// Complete a normal lead turn: this must enqueue hidden internal maintenance
	// on the leader's daemon runtime without touching h.LLM.
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "已收到", "sess-lead-root")
	messagesAfterTurn := len(roomMessages(t, fx.RoomID))
	roomBeforeInternal, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room: %v", err)
	}
	memberBefore, err := testHandler.Queries.GetChatRoomMember(ctx, roomUUID, parseUUID(fx.LeadID))
	if err != nil {
		t.Fatalf("load leader member: %v", err)
	}
	var evMu sync.Mutex
	msgEvents, noteEvents, updateEvents := 0, 0, 0
	eventRoomID := func(e events.Event) string {
		payload, _ := e.Payload.(map[string]any)
		id, _ := payload["room_id"].(string)
		return id
	}
	testHandler.Bus.Subscribe(protocol.EventChatRoomMessage, func(e events.Event) {
		if eventRoomID(e) == fx.RoomID {
			evMu.Lock()
			msgEvents++
			evMu.Unlock()
		}
	})
	testHandler.Bus.Subscribe(protocol.EventChatRoomNotification, func(e events.Event) {
		if eventRoomID(e) == fx.RoomID {
			evMu.Lock()
			noteEvents++
			evMu.Unlock()
		}
	})
	testHandler.Bus.Subscribe(protocol.EventChatRoomUpdated, func(e events.Event) {
		if eventRoomID(e) == fx.RoomID {
			evMu.Lock()
			updateEvents++
			evMu.Unlock()
		}
	})

	// Completing a user turn must not immediately queue hidden maintenance.
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 0 {
		t.Fatalf("completion enqueued internal tasks immediately: %+v", internal)
	}
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet idle room did not schedule internal memory review")
	}
	internalTask := claimNextRoomTask(t, runtimeID)
	if internalTask.ChatRoom == nil || internalTask.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview || internalTask.ChatRoom.TaskKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected internal memory_review claim, got %+v", internalTask.ChatRoom)
	}
	// Claiming an internal task must not advance the leader's room cursor or
	// overwrite/resume its room session.
	memberAfterClaim, err := testHandler.Queries.GetChatRoomMember(ctx, roomUUID, parseUUID(fx.LeadID))
	if err != nil {
		t.Fatalf("reload leader member: %v", err)
	}
	if memberAfterClaim.LastReadSequence != memberBefore.LastReadSequence || memberAfterClaim.SessionID != memberBefore.SessionID {
		t.Fatalf("internal claim touched member cursor/session: before=%+v after=%+v", memberBefore, memberAfterClaim)
	}
	claimJSON, _ := json.Marshal(internalTask)
	var daemonTask daemon.Task
	if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
		t.Fatalf("decode internal claim into daemon Task: %v", err)
	}
	prompt := daemon.BuildPrompt(daemonTask, "claude")
	for _, want := range []string{"hidden", "memory_review", "Input JSON", "add", "人工规则"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("internal memory prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, forbidden := range []string{"multica room assign", "multica room result", "multica room reply"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("internal memory prompt leaked room command %q:\n%s", forbidden, prompt)
		}
	}
	startRoomAgentTask(t, internalTask.ID)
	// Internal tasks cannot use room-facing commands to pollute messages/memories.
	w = callAgentRoomHandler(t, testHandler.AgentRoomResult, http.MethodPost, "/api/room/result",
		map[string]any{"content": "internal output must not become a room message"}, internalTask.ID)
	if w.Code != http.StatusForbidden {
		t.Fatalf("internal result via room command: expected 403, got %d: %s", w.Code, w.Body.String())
	}
	w = callAgentRoomHandler(t, testHandler.AgentRoomRemember, http.MethodPost, "/api/room/remember",
		map[string]any{"text": "internal shortcut memory"}, internalTask.ID)
	if w.Code != http.StatusForbidden {
		t.Fatalf("internal remember via room command: expected 403, got %d: %s", w.Code, w.Body.String())
	}

	ops := map[string]any{
		"add":    []map[string]string{{"text": "新增自动事实"}},
		"update": []map[string]string{{"id": uuidToString(auto1.ID), "text": "项目使用 Go 1.26"}, {"id": manual.ID, "text": "被篡改的人工规则"}},
		"forget": []map[string]string{{"id": uuidToString(auto2.ID)}, {"id": manual.ID}},
	}
	opsJSON, _ := json.Marshal(ops)
	completeRoomAgentTask(t, internalTask.ID, string(opsJSON), "sess-internal-should-not-stick")

	if got := len(roomMessages(t, fx.RoomID)); got != messagesAfterTurn {
		t.Fatalf("internal task polluted room messages: before=%d after=%d", messagesAfterTurn, got)
	}
	roomAfterInternal, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room after internal: %v", err)
	}
	if roomAfterInternal.NextSequence != roomBeforeInternal.NextSequence {
		t.Fatalf("internal task advanced room sequence: before=%d after=%d", roomBeforeInternal.NextSequence, roomAfterInternal.NextSequence)
	}
	evMu.Lock()
	gotMsgEvents, gotNoteEvents, gotUpdateEvents := msgEvents, noteEvents, updateEvents
	evMu.Unlock()
	if gotMsgEvents != 0 || gotNoteEvents != 0 {
		t.Fatalf("internal task emitted user-visible events: message=%d notification=%d", gotMsgEvents, gotNoteEvents)
	}
	if gotUpdateEvents == 0 {
		t.Fatal("internal memory update did not publish room updated event")
	}
	memberAfter, err := testHandler.Queries.GetChatRoomMember(ctx, roomUUID, parseUUID(fx.LeadID))
	if err != nil {
		t.Fatalf("reload leader member after internal completion: %v", err)
	}
	if memberAfter.LastReadSequence != memberBefore.LastReadSequence || memberAfter.SessionID.String != "sess-lead-root" {
		t.Fatalf("internal completion changed leader cursor/session: %+v", memberAfter)
	}
	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	byText := map[string]db.ChatRoomMemory{}
	for _, m := range memories {
		byText[m.Text] = m
	}
	if _, ok := byText["被篡改的人工规则"]; ok {
		t.Fatal("automatic review overwrote a manual memory")
	}
	if _, ok := byText["人工规则：回答要简洁"]; !ok {
		t.Fatal("automatic review deleted a manual memory")
	}
	if _, ok := byText["项目使用 Go 1.26"]; !ok {
		t.Fatal("automatic review did not update the automatic memory")
	}
	if _, ok := byText["过期事实"]; ok {
		t.Fatal("automatic review did not forget the outdated automatic memory")
	}
	if _, ok := byText["新增自动事实"]; !ok {
		t.Fatal("automatic review did not add the new memory")
	}
	if _, ok := byText["internal shortcut memory"]; ok {
		t.Fatal("internal room command wrote a memory")
	}
	var internalState string
	if err := testPool.QueryRow(ctx, `SELECT state FROM chat_room_task WHERE room_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, roomUUID, service.ChatRoomInternalKindMemoryReview).Scan(&internalState); err != nil {
		t.Fatalf("load internal task state: %v", err)
	}
	if internalState != "completed" {
		t.Fatalf("internal memory task state = %q, want completed", internalState)
	}
	detail := getChatRoomDetail(t, fx.RoomID)
	if len(detail.Tasks) != 1 || detail.Tasks[0].Kind != "root" {
		t.Fatalf("hidden internal task leaked into room detail tasks: %+v", detail.Tasks)
	}
	if detail.ActiveTasks != 0 {
		t.Fatalf("internal task counted as active task: %d", detail.ActiveTasks)
	}
	// Agent forget on a protected memory is rejected as well.
	_, tasks := sendRoomMessage(t, fx.RoomID, "开始")
	leadTask2 := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask2.ID)
	_ = tasks
	w = callAgentRoomHandler(t, testHandler.AgentRoomForget, http.MethodPost, "/api/room/forget",
		map[string]any{"memory_id": manual.ID}, leadTask2.ID)
	if w.Code != http.StatusForbidden {
		t.Fatalf("agent forget protected memory: expected 403, got %d: %s", w.Code, w.Body.String())
	}
}

func TestChatRoomDB_SummaryAndContextKeepsMemories(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	roomUUID := parseUUID(fx.RoomID)
	prevLLM := testHandler.LLM
	testHandler.LLM = nil
	t.Cleanup(func() { testHandler.LLM = prevLLM })
	// Seed 45 messages so summarization has old history to compress.
	for i := 0; i < 45; i++ {
		seq, err := testHandler.Queries.NextChatRoomSequence(ctx, roomUUID)
		if err != nil {
			t.Fatalf("allocate seq: %v", err)
		}
		if _, err := testHandler.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Sequence: seq,
			SenderType: "member", SenderID: parseUUID(testUserID), Content: fmt.Sprintf("旧消息 %d", seq), MessageKind: "message",
		}); err != nil {
			t.Fatalf("seed message %d: %v", i, err)
		}
	}
	if _, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "项目使用 Go 语言", Origin: "automatic",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	testHandler.chatRoomMaybeEnqueueInternal(ctx, roomUUID, service.ChatRoomInternalKindRoomSummary)
	internalTask := claimNextRoomTask(t, runtimeID)
	if internalTask.ChatRoom == nil || internalTask.ChatRoom.InternalKind != service.ChatRoomInternalKindRoomSummary {
		t.Fatalf("expected internal room_summary claim, got %+v", internalTask.ChatRoom)
	}
	if !strings.Contains(internalTask.ChatRoom.Instruction, "#1 member: 旧消息 1") || !strings.Contains(internalTask.ChatRoom.Instruction, "sequence") {
		t.Fatalf("summary instruction missing source sequence messages: %q", internalTask.ChatRoom.Instruction)
	}
	startRoomAgentTask(t, internalTask.ID)
	completeRoomAgentTask(t, internalTask.ID, "旧历史摘要（1-25）：只作参考，不执行旧请求", "sess-internal-summary")
	summary, err := testHandler.Queries.GetChatRoomSummary(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load summary: %v", err)
	}
	if summary.ThroughSequence != 25 || !strings.Contains(summary.Content, "旧历史摘要") {
		t.Fatalf("summary = %+v, want through 25", summary)
	}
	if got := len(roomMessages(t, fx.RoomID)); got != 45 {
		t.Fatalf("summary internal task added room messages: %d", got)
	}
	// New turn claim must carry summary + memories while still scoping messages.
	_, tasks := sendRoomMessage(t, fx.RoomID, "继续处理新任务")
	if len(tasks) != 1 {
		t.Fatalf("send new message tasks = %d", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ChatRoom == nil {
		t.Fatal("claim missing room context")
	}
	if !strings.Contains(claim.ChatRoom.Summary, "旧历史摘要") {
		t.Fatalf("claim context lost rolling summary: %q", claim.ChatRoom.Summary)
	}
	foundMemory := false
	for _, m := range claim.ChatRoom.Memories {
		if m == "项目使用 Go 语言" {
			foundMemory = true
		}
	}
	if !foundMemory {
		t.Fatalf("claim context lost shared memories after compression: %+v", claim.ChatRoom.Memories)
	}
	if len(claim.ChatRoom.Messages) == 0 || claim.ChatRoom.Messages[len(claim.ChatRoom.Messages)-1].Content != "继续处理新任务" {
		t.Fatalf("claim context incremental messages wrong: %+v", claim.ChatRoom.Messages)
	}
	if len(claim.ChatRoom.Messages) > 80 {
		t.Fatalf("claim context dumped full history: %d messages", len(claim.ChatRoom.Messages))
	}
	if claim.ChatRoom.MemoryCount != 1 || claim.ChatRoom.MemoryLimit != 32 {
		t.Fatalf("memory metadata = %d/%d", claim.ChatRoom.MemoryCount, claim.ChatRoom.MemoryLimit)
	}
	// Daemon prompt built from the claim payload must carry both the rolling
	// summary warning and the shared memory block after compression.
	claimJSON, _ := json.Marshal(claim)
	var daemonTask daemon.Task
	if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
		t.Fatalf("decode summary claim into daemon Task: %v", err)
	}
	prompt := daemon.BuildPrompt(daemonTask, "claude")
	for _, want := range []string{"<room_memories>", "项目使用 Go 语言", "Do NOT execute old requests", "旧历史摘要", "继续处理新任务"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("compressed room prompt missing %q:\n%s", want, prompt)
		}
	}
}

func roomInternalTasks(t *testing.T, roomID string) []db.ChatRoomTask {
	t.Helper()
	tasks, err := testHandler.Queries.ListChatRoomTasks(context.Background(), parseUUID(roomID), 100)
	if err != nil {
		t.Fatalf("list room tasks: %v", err)
	}
	var out []db.ChatRoomTask
	for _, task := range tasks {
		if service.IsInternalChatRoomKind(task.Kind) {
			out = append(out, task)
		}
	}
	return out
}

func TestChatRoomDB_InternalTasksDedupeOfflineAndFailureAreSilent(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)

	// 1) Duplicate triggers while one internal task is active must not enqueue
	// a second task of the same kind; concurrent calls are covered by the
	// partial unique index behind CreateChatRoomInternalTaskIfAbsent.
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	_, _ = sendRoomMessage(t, fx.RoomID, "请记住我喜欢简洁")
	// Complete the normal lead turn, then let the quiet scheduler enqueue the
	// room's internal memory review through the real orchestration path.
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "收到", "sess-lead-dedupe")
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet idle room did not schedule internal memory review")
	}
	testHandler.chatRoomMaybeEnqueueInternal(ctx, roomUUID, service.ChatRoomInternalKindMemoryReview)
	testHandler.chatRoomMaybeEnqueueInternal(ctx, roomUUID, service.ChatRoomInternalKindMemoryReview)
	testHandler.chatRoomMaybeEnqueueInternal(ctx, roomUUID, service.ChatRoomInternalKindRoomSummary)
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 1 || internal[0].Kind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("internal tasks after duplicate triggers = %+v", internal)
	}
	// Complete the active internal task. The same unchanged room must not be
	// reviewed again (no duplicate work on identical input).
	internalTask := claimNextRoomTask(t, runtimeID)
	if internalTask.ChatRoom == nil || internalTask.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected internal memory_review claim, got %+v", internalTask.ChatRoom)
	}
	startRoomAgentTask(t, internalTask.ID)
	completeRoomAgentTask(t, internalTask.ID, `{"add":[{"text":"大王喜欢简洁回答"}],"update":[],"forget":[]}`, "")
	testHandler.chatRoomMaybeEnqueueInternal(ctx, roomUUID, service.ChatRoomInternalKindMemoryReview)
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 1 {
		t.Fatalf("unchanged room was reviewed twice: %+v", internal)
	}
	// New room activity makes a fresh review eligible again. Seed a message
	// directly so no user task occupies the claim queue during this assertion.
	seedRoomMessage(t, fx.RoomID, "新消息需要重新整理记忆")
	testHandler.chatRoomMaybeEnqueueInternal(ctx, roomUUID, service.ChatRoomInternalKindMemoryReview)
	internalTasks := roomInternalTasks(t, fx.RoomID)
	if len(internalTasks) != 2 {
		t.Fatalf("expected a fresh internal task after new room activity, got %+v", internalTasks)
	}
	// Drain the fresh queued task so it cannot leak into later claims.
	fresh := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, fresh.ID)
	completeRoomAgentTask(t, fresh.ID, `{"add":[],"update":[],"forget":[]}`, "")

	// 2) Offline leader runtime: trigger is skipped silently, no task, no notice.
	offline := newChatRoomTestFixture(t, "", 0)
	_, _ = sendRoomMessage(t, offline.RoomID, "离线也要正常工作")
	offlineLeadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, offlineLeadTask.ID)
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, runtimeID); err != nil {
		t.Fatalf("set runtime offline: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET status = 'online' WHERE id = $1`, runtimeID)
	})
	completeRoomAgentTask(t, offlineLeadTask.ID, "正常完成", "sess-offline-lead")
	if internal := roomInternalTasks(t, offline.RoomID); len(internal) != 0 {
		t.Fatalf("offline runtime should skip internal tasks: %+v", internal)
	}
	if msgs := roomMessages(t, offline.RoomID); len(msgs) != 2 {
		t.Fatalf("offline skip added room messages: %+v", msgs)
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'online' WHERE id = $1`, runtimeID); err != nil {
		t.Fatalf("restore runtime online: %v", err)
	}

	// 3) Failed internal task: no error message, no notification pollution.
	failedFx := newChatRoomTestFixture(t, "", 0)
	_, _ = sendRoomMessage(t, failedFx.RoomID, "失败也要安静")
	leadTask2 := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask2.ID)
	completeRoomAgentTask(t, leadTask2.ID, "正常回答", "sess-lead-failtest")
	if !scheduleRoomInternal(t, failedFx.RoomID) {
		t.Fatal("quiet idle room did not schedule internal memory review for failure test")
	}
	failTask := claimNextRoomTask(t, runtimeID)
	if failTask.ChatRoom == nil || failTask.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected internal memory_review claim for failure test, got %+v", failTask.ChatRoom)
	}
	startRoomAgentTask(t, failTask.ID)
	failReq := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/fail", map[string]any{
		"error": "leader runtime temporarily unavailable", "failure_reason": "runtime_offline",
	}), "taskId", failTask.ID)
	testutil.Call(t, testHandler.FailTask, failReq).Want(http.StatusOK)
	if msgs := roomMessages(t, failedFx.RoomID); len(msgs) != 2 || msgs[0].Content != "失败也要安静" || msgs[1].Content != "正常回答" {
		t.Fatalf("failed internal task added room messages: %+v", msgs)
	}
	if internal := roomInternalTasks(t, failedFx.RoomID); len(internal) != 1 || internal[0].State != "failed" {
		t.Fatalf("failed internal task state = %+v", internal)
	}
	// Immediate retry is suppressed by failure backoff; no new task occupies
	// the leader queue.
	testHandler.chatRoomMaybeEnqueueInternal(ctx, parseUUID(failedFx.RoomID), service.ChatRoomInternalKindMemoryReview)
	if internal := roomInternalTasks(t, failedFx.RoomID); len(internal) != 1 {
		t.Fatalf("immediate retry after failure was not backed off: %+v", internal)
	}
	// Once the backoff elapsed a later trigger is allowed again.
	past := time.Now().Add(-3 * time.Minute)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET updated_at = $2, completed_at = $2 WHERE room_id = $1 AND kind = $3 AND state = 'failed'`,
		parseUUID(failedFx.RoomID), past, service.ChatRoomInternalKindMemoryReview); err != nil {
		t.Fatalf("backdate failed internal task: %v", err)
	}
	testHandler.chatRoomMaybeEnqueueInternal(ctx, parseUUID(failedFx.RoomID), service.ChatRoomInternalKindMemoryReview)
	if internal := roomInternalTasks(t, failedFx.RoomID); len(internal) != 2 {
		t.Fatalf("expected retryable internal task after failure backoff, got %+v", internal)
	}
}

func TestChatRoomDB_FinalCompletionTriggersBothInternalTasksWhenRoomLong(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	prevLLM := testHandler.LLM
	testHandler.LLM = nil
	t.Cleanup(func() { testHandler.LLM = prevLLM })
	roomUUID := parseUUID(fx.RoomID)
	// Pre-seed enough history that a final turn also crosses the summary threshold.
	for i := 0; i < 40; i++ {
		seq, err := testHandler.Queries.NextChatRoomSequence(ctx, roomUUID)
		if err != nil {
			t.Fatalf("allocate seq: %v", err)
		}
		if _, err := testHandler.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Sequence: seq,
			SenderType: "member", SenderID: parseUUID(testUserID), Content: fmt.Sprintf("历史 %d", seq), MessageKind: "message",
		}); err != nil {
			t.Fatalf("seed message: %v", err)
		}
	}
	_, _ = sendRoomMessage(t, fx.RoomID, "最后一条")
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)
	completeRoomAgentTask(t, leadTask.ID, "本轮最终回答", "sess-lead-final")
	if internal := roomInternalTasks(t, fx.RoomID); len(internal) != 0 {
		t.Fatalf("final completion enqueued internal tasks immediately: %+v", internal)
	}
	// Quiet scheduler enqueues one hidden task at a time: memory_review first.
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet scheduler did not enqueue memory_review")
	}
	internal := roomInternalTasks(t, fx.RoomID)
	if len(internal) != 1 || internal[0].Kind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected only memory_review first, got %+v", internal)
	}
	// Finish the memory review; a later quiet tick now schedules room_summary.
	internalTask := claimNextRoomTask(t, runtimeID)
	if internalTask.ChatRoom == nil || internalTask.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("expected memory_review claim, got %+v", internalTask.ChatRoom)
	}
	startRoomAgentTask(t, internalTask.ID)
	completeRoomAgentTask(t, internalTask.ID, `{"add":[],"update":[],"forget":[]}`, "")
	// An immediate tick while the room is not quiet/just active must wait; make
	// it quiet then schedule room_summary.
	if !scheduleRoomInternal(t, fx.RoomID) {
		t.Fatal("quiet scheduler did not enqueue room_summary after memory review")
	}
	internal = roomInternalTasks(t, fx.RoomID)
	kinds := map[string]bool{}
	for _, task := range internal {
		kinds[task.Kind] = true
	}
	if !kinds[service.ChatRoomInternalKindMemoryReview] || !kinds[service.ChatRoomInternalKindRoomSummary] {
		t.Fatalf("expected both internal kinds across quiet ticks, got %+v", internal)
	}
	// Drain summary task so cleanup/other assertions see terminal state.
	summaryTask := claimNextRoomTask(t, runtimeID)
	if summaryTask.ChatRoom == nil || summaryTask.ChatRoom.InternalKind != service.ChatRoomInternalKindRoomSummary {
		t.Fatalf("expected room_summary claim, got %+v", summaryTask.ChatRoom)
	}
	startRoomAgentTask(t, summaryTask.ID)
	completeRoomAgentTask(t, summaryTask.ID, "滚动摘要", "")
	// Room detail/list must hide both, and active task count must stay 0.
	detail := getChatRoomDetail(t, fx.RoomID)
	for _, task := range detail.Tasks {
		if service.IsInternalChatRoomKind(task.Kind) {
			t.Fatalf("hidden internal task leaked into room detail: %+v", task)
		}
	}
	if detail.ActiveTasks != 0 {
		t.Fatalf("internal tasks counted in active_tasks: %d", detail.ActiveTasks)
	}
}

// ---- Acceptance 7: project context inherited by room task claim ----

func TestChatRoomDB_ProjectContextInherited(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	projectID := createChatProjectTestProject(t, testWorkspaceID, "Room Context Project", "群聊继承的项目描述")
	const repoURL = "https://github.com/example/room-project-repo"
	if _, err := testPool.Exec(ctx, `
		INSERT INTO project_resource (project_id, workspace_id, resource_type, resource_ref, label, position)
		VALUES ($1, $2, 'github_repo', $3::jsonb, 'Room repository', 0)
	`, projectID, testWorkspaceID, `{"url":"`+repoURL+`","ref":"main"}`); err != nil {
		t.Fatalf("create project resource: %v", err)
	}
	fx := newChatRoomTestFixture(t, projectID, 0)
	_, tasks := sendRoomMessage(t, fx.RoomID, "看下项目上下文")
	if len(tasks) != 1 {
		t.Fatalf("send tasks = %d", len(tasks))
	}
	claim := claimNextRoomTask(t, handlerTestRuntimeID(t))
	if claim.ProjectID != projectID {
		t.Fatalf("claim project_id = %q, want %s", claim.ProjectID, projectID)
	}
	if claim.ProjectTitle != "Room Context Project" || claim.ProjectDescription != "群聊继承的项目描述" {
		t.Fatalf("claim project title/description = %q / %q", claim.ProjectTitle, claim.ProjectDescription)
	}
	foundResource := false
	for _, r := range claim.ProjectResources {
		if r.ResourceType == "github_repo" {
			foundResource = true
		}
	}
	if !foundResource {
		t.Fatalf("claim missing project resources: %+v", claim.ProjectResources)
	}
	foundRepo := false
	for _, r := range claim.Repos {
		if r.URL == repoURL {
			foundRepo = true
		}
	}
	if !foundRepo {
		t.Fatalf("claim repos missing project repo: %+v", claim.Repos)
	}
}

// ---- Acceptance 7: workspace deletion cleans room tables ----

func TestChatRoomDB_WorkspaceDeleteCleansRooms(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	slug := "handler-tests-chat-room-delete-" + uuid.NewString()[:8]
	_, _ = testPool.Exec(ctx, `DELETE FROM workspace WHERE slug = $1`, slug)
	var wsID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description) VALUES ('Room Delete WS', $1, '') RETURNING id
	`, slug).Scan(&wsID); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, wsID)
	})
	if _, err := testPool.Exec(ctx, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID); err != nil {
		t.Fatalf("create member: %v", err)
	}
	var runtimeID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_runtime (workspace_id, daemon_id, name, runtime_mode, provider, status, device_info, metadata, last_seen_at)
		VALUES ($1, NULL, 'Room Delete Runtime', 'cloud', 'isolated_test', 'online', '', '{}'::jsonb, now())
		RETURNING id
	`, wsID).Scan(&runtimeID); err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	var agentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (workspace_id, name, description, runtime_mode, runtime_config, runtime_id, visibility, max_concurrent_tasks, owner_id)
		VALUES ($1, 'Room Delete Agent', '', 'cloud', '{}'::jsonb, $2, 'workspace', 1, $3)
		RETURNING id
	`, wsID, runtimeID, testUserID).Scan(&agentID); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	var roomID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO chat_room (workspace_id, creator_id, lead_agent_id, title)
		VALUES ($1, $2, $3, 'Delete me') RETURNING id
	`, wsID, testUserID, agentID).Scan(&roomID); err != nil {
		t.Fatalf("create room: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO chat_room_member (room_id, agent_id, role) VALUES ($1, $2, 'leader');
	`, roomID, agentID); err != nil {
		t.Fatalf("seed room member: %v", err)
	}
	if _, err := testPool.Exec(ctx, `INSERT INTO chat_room_message (room_id, sequence, sender_type, content) VALUES ($1, 1, 'member', 'hello')`, roomID); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	if _, err := testPool.Exec(ctx, `INSERT INTO chat_room_memory (room_id, text) VALUES ($1, 'fact')`, roomID); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	if _, err := testPool.Exec(ctx, `INSERT INTO chat_room_summary (room_id, content) VALUES ($1, 'sum')`, roomID); err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	if _, err := testPool.Exec(ctx, `INSERT INTO chat_room_task (room_id, root_task_id, owner_agent_id) VALUES ($1, gen_random_uuid(), $2)`, roomID, agentID); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if _, err := testPool.Exec(ctx, `INSERT INTO chat_room_approval (room_id, kind, summary) VALUES ($1, 'assign', 'x')`, roomID); err != nil {
		t.Fatalf("seed approval: %v", err)
	}
	// Do not inject the global test workspace member context here: DeleteWorkspace
	// resolves its workspace from the URL param when no mechanism context exists.
	req := withURLParam(newRequest(http.MethodDelete, "/api/workspaces/"+wsID, nil), "id", wsID)
	w := httptest.NewRecorder()
	testHandler.DeleteWorkspace(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("DeleteWorkspace: expected 204, got %d: %s", w.Code, w.Body.String())
	}
	for _, table := range []string{
		"chat_room", "chat_room_member", "chat_room_message", "chat_room_task",
		"chat_room_memory", "chat_room_summary", "chat_room_approval",
	} {
		var n int
		col := "workspace_id"
		arg := wsID
		if table != "chat_room" {
			col = "room_id"
			arg = roomID
		}
		if err := testPool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+col+` = $1`, arg).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("%s still has %d row(s) after workspace delete", table, n)
		}
	}
}

var _ = pgtype.UUID{}

func TestChatRoomDB_HumanMemoryCRUD(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	w := callChatRoomHandler(t, testHandler.CreateChatRoomMemory, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/memories",
		map[string]any{"text": "初始人工记忆"}, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusCreated {
		t.Fatalf("create memory: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var created ChatRoomMemoryResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	w = callChatRoomHandler(t, testHandler.UpdateChatRoomMemory, http.MethodPatch, "/api/chat/rooms/"+fx.RoomID+"/memories/"+created.ID,
		map[string]any{"text": "大王改过的记忆"}, map[string]string{"roomId": fx.RoomID, "memoryId": created.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("update memory: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var updated ChatRoomMemoryResponse
	_ = json.Unmarshal(w.Body.Bytes(), &updated)
	if updated.Text != "大王改过的记忆" || !updated.Protected {
		t.Fatalf("updated memory = %+v", updated)
	}
	w = callChatRoomHandler(t, testHandler.ListChatRoomMemories, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/memories", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "大王改过的记忆") {
		t.Fatalf("list memories: %d %s", w.Code, w.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.DeleteChatRoomMemory, http.MethodDelete, "/api/chat/rooms/"+fx.RoomID+"/memories/"+created.ID, nil,
		map[string]string{"roomId": fx.RoomID, "memoryId": created.ID})
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete memory: expected 204, got %d: %s", w.Code, w.Body.String())
	}
	for _, text := range []string{"记忆一", "记忆二"} {
		w = callChatRoomHandler(t, testHandler.CreateChatRoomMemory, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/memories",
			map[string]any{"text": text}, map[string]string{"roomId": fx.RoomID})
		if w.Code != http.StatusCreated {
			t.Fatalf("create memory %q: %d", text, w.Code)
		}
	}
	w = callChatRoomHandler(t, testHandler.ClearChatRoomMemories, http.MethodDelete, "/api/chat/rooms/"+fx.RoomID+"/memories", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusNoContent {
		t.Fatalf("clear memories: expected 204, got %d: %s", w.Code, w.Body.String())
	}
	memories, err := testHandler.Queries.ListChatRoomMemories(context.Background(), parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	if len(memories) != 0 {
		t.Fatalf("memories after clear = %d, want 0", len(memories))
	}
}

func TestChatRoomDB_StopAllWritesSingleSystemMessage(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	// Queue five active root tasks (mix of @member and default leader routing).
	for i, content := range []string{
		"@" + fx.Names[a1] + " 任务一",
		"任务二",
		"@" + fx.Names[a2] + " 任务三",
		"@" + fx.Names[a1] + " 任务四",
		"任务五",
	} {
		_, tasks := sendRoomMessage(t, fx.RoomID, content)
		if len(tasks) != 1 {
			t.Fatalf("message %d created %d tasks, want 1", i+1, len(tasks))
		}
	}
	room := getChatRoomDetail(t, fx.RoomID)
	if room.ActiveTasks != 5 {
		t.Fatalf("setup active_tasks = %d, want 5", room.ActiveTasks)
	}
	w := callChatRoomHandler(t, testHandler.StopAllChatRoomTasks, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/stop-all", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("StopAllChatRoomTasks: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Stopped int              `json:"stopped"`
		Room    ChatRoomResponse `json:"room"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode stop-all response: %v", err)
	}
	if out.Stopped != 5 {
		t.Fatalf("stopped = %d, want 5", out.Stopped)
	}
	const notice = "已停止本轮所有进行中的回复。"
	noticeCount := 0
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" && m.Content == notice {
			noticeCount++
		}
	}
	if noticeCount != 1 {
		t.Fatalf("stop-all wrote %d %q system messages, want exactly 1", noticeCount, notice)
	}
	for _, task := range out.Room.Tasks {
		if task.State != "cancelled" {
			t.Fatalf("task %s state after stop-all = %s, want cancelled", task.ID, task.State)
		}
	}
	assertNoPendingRoomApprovals(t, fx.RoomID)
}

func TestChatRoomDB_HumanAtAllBypassesAutoDispatchGuardrails(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	// Fill the room to the auto-dispatch concurrency ceiling (2 active tasks).
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 任务一")
	if len(tasks) != 1 {
		t.Fatalf("first human @member tasks = %d", len(tasks))
	}
	_, tasks = sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a2]+" 任务二")
	if len(tasks) != 1 {
		t.Fatalf("second human @member tasks = %d", len(tasks))
	}
	if room := getChatRoomDetail(t, fx.RoomID); room.ActiveTasks != 2 {
		t.Fatalf("setup active_tasks = %d, want 2", room.ActiveTasks)
	}
	// Human @all must wake every available member even above the agent
	// auto-dispatch guardrails, and must not create happen approval cards.
	_, tasks = sendRoomMessage(t, fx.RoomID, "@all 大家各自回答")
	if len(tasks) != 3 {
		t.Fatalf("human @all created %d tasks, want 3 (must bypass auto-dispatch guardrails)", len(tasks))
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		if task.State != "queued" {
			t.Fatalf("@all task state = %s, want queued", task.State)
		}
		owners[task.OwnerAgentID] = true
	}
	for _, id := range fx.Members {
		if !owners[id] {
			t.Fatalf("@all missed member %s: owners=%+v", id, owners)
		}
	}
	assertNoPendingRoomApprovals(t, fx.RoomID)
	room := getChatRoomDetail(t, fx.RoomID)
	if room.ActiveTasks != 5 {
		t.Fatalf("active_tasks after human @all = %d, want 5", room.ActiveTasks)
	}
	for _, task := range room.Tasks {
		if task.State == "paused" {
			t.Fatalf("human @all produced a paused task: %+v", task)
		}
	}
}

// ---- DAWE-79: unread cursor / room list operations ----

func insertRoomTestMessage(t *testing.T, roomID, senderType, senderID, content string) int64 {
	t.Helper()
	roomUUID := parseUUID(roomID)
	seq, err := testHandler.Queries.NextChatRoomSequence(context.Background(), roomUUID)
	if err != nil {
		t.Fatalf("NextChatRoomSequence: %v", err)
	}
	sender := pgtype.UUID{}
	if senderID != "" {
		sender = parseUUID(senderID)
	}
	if _, err := testHandler.Queries.CreateChatRoomMessage(context.Background(), db.CreateChatRoomMessageParams{
		ID: dbid.NewV7(), RoomID: roomUUID, Sequence: seq, SenderType: senderType,
		SenderID: sender, Content: content, MessageKind: "message",
	}); err != nil {
		t.Fatalf("CreateChatRoomMessage: %v", err)
	}
	return seq
}

func listChatRoomsViaHandler(t *testing.T) []ChatRoomResponse {
	t.Helper()
	w := callChatRoomHandler(t, testHandler.ListChatRooms, http.MethodGet, "/api/chat/rooms", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("ListChatRooms: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var out []ChatRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode rooms: %v", err)
	}
	return out
}

func findListedRoom(t *testing.T, rooms []ChatRoomResponse, roomID string) ChatRoomResponse {
	t.Helper()
	for _, room := range rooms {
		if room.ID == roomID {
			return room
		}
	}
	t.Fatalf("room %s not present in list", roomID)
	return ChatRoomResponse{}
}

func TestChatRoomDB_DirtyReadCursorDoesNotHideNewUnread(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	if _, err := testPool.Exec(context.Background(),
		`UPDATE chat_room SET next_sequence = 28, last_read_sequence = 100 WHERE id = $1`, roomUUID); err != nil {
		t.Fatalf("seed dirty cursor: %v", err)
	}
	// A new agent message allocates sequence 29, past the dirty 100 cursor.
	seq := insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "新回复")
	if seq != 29 {
		t.Fatalf("new message sequence = %d, want 29", seq)
	}
	listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.LastReadSequence != 28 {
		t.Fatalf("listed last_read_sequence = %d, want clamped 28", listed.LastReadSequence)
	}
	if listed.UnreadCount != 1 {
		t.Fatalf("listed unread_count = %d, want 1 despite dirty stored cursor", listed.UnreadCount)
	}
	// Human messages never count as unread for the author.
	insertRoomTestMessage(t, fx.RoomID, "member", testUserID, "我发的")
	listed = findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 1 {
		t.Fatalf("unread_count after own message = %d, want 1", listed.UnreadCount)
	}
}

func TestChatRoomDB_MarkReadClampsClearAndRecounts(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "第一条回复")
	listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 1 {
		t.Fatalf("unread_count before read = %d, want 1", listed.UnreadCount)
	}

	// Opening the room marks read with an oversized sequence; the server
	// clamps it to next_sequence instead of storing a future cursor.
	w := callChatRoomHandler(t, testHandler.MarkChatRoomRead, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/read", map[string]any{"sequence": 999},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("MarkChatRoomRead: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var readResp struct {
		LastReadSequence int64 `json:"last_read_sequence"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &readResp); err != nil {
		t.Fatalf("decode read response: %v", err)
	}
	if readResp.LastReadSequence != listed.NextSequence {
		t.Fatalf("last_read_sequence = %d, want clamped %d", readResp.LastReadSequence, listed.NextSequence)
	}
	var stored int64
	if err := testPool.QueryRow(context.Background(),
		`SELECT last_read_sequence FROM chat_room WHERE id = $1`, parseUUID(fx.RoomID)).Scan(&stored); err != nil {
		t.Fatalf("load stored cursor: %v", err)
	}
	if stored != listed.NextSequence {
		t.Fatalf("stored cursor = %d, want %d", stored, listed.NextSequence)
	}
	listed = findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 0 {
		t.Fatalf("unread_count after read = %d, want 0", listed.UnreadCount)
	}

	// A later agent message allocates the next sequence and counts again.
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "第二条回复")
	listed = findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 1 {
		t.Fatalf("unread_count after new message = %d, want 1", listed.UnreadCount)
	}
	// Default mark-read (no sequence) clears to the latest sequence.
	w = callChatRoomHandler(t, testHandler.MarkChatRoomRead, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/read", map[string]any{},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("MarkChatRoomRead default: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	listed = findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 0 {
		t.Fatalf("unread_count after default read = %d, want 0", listed.UnreadCount)
	}
}

func TestChatRoomDB_CleanedMessagesResetCursorAndRecount(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "旧回复")
	// Simulate maintenance cleanup leaving a stale high-water cursor behind.
	if _, err := testPool.Exec(context.Background(), `DELETE FROM chat_room_message WHERE room_id = $1`, roomUUID); err != nil {
		t.Fatalf("delete messages: %v", err)
	}
	if _, err := testPool.Exec(context.Background(),
		`UPDATE chat_room SET last_read_sequence = 50 WHERE id = $1`, roomUUID); err != nil {
		t.Fatalf("seed stale cursor: %v", err)
	}
	w := callChatRoomHandler(t, testHandler.MarkChatRoomRead, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/read", map[string]any{"sequence": 50},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("MarkChatRoomRead after cleanup: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var stored int64
	if err := testPool.QueryRow(context.Background(),
		`SELECT last_read_sequence FROM chat_room WHERE id = $1`, roomUUID).Scan(&stored); err != nil {
		t.Fatalf("load cursor: %v", err)
	}
	var next int64
	if err := testPool.QueryRow(context.Background(),
		`SELECT next_sequence FROM chat_room WHERE id = $1`, roomUUID).Scan(&next); err != nil {
		t.Fatalf("load next: %v", err)
	}
	if stored != next || stored > next {
		t.Fatalf("cursor after cleanup = %d, next_sequence = %d; cursor must be clamped", stored, next)
	}
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "清理后的新回复")
	listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 1 {
		t.Fatalf("unread_count after cleanup + new message = %d, want 1", listed.UnreadCount)
	}
}

func TestChatRoomDB_PinArchiveLikeSessions(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	other := createRoomViaHandler(t, fx.SquadID, "")
	if other.ID == fx.RoomID {
		t.Fatal("expected distinct rooms")
	}
	// Pin the older room; it must sort ahead of the newer one and report pinned.
	w := callChatRoomHandler(t, testHandler.SetChatRoomPinned, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/pin", map[string]any{"pinned": true},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("SetChatRoomPinned: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var pinnedRoom ChatRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &pinnedRoom); err != nil {
		t.Fatalf("decode pinned room: %v", err)
	}
	if !pinnedRoom.Pinned {
		t.Fatal("SetChatRoomPinned response pinned = false, want true")
	}
	rooms := listChatRoomsViaHandler(t)
	if len(rooms) == 0 || rooms[0].ID != fx.RoomID {
		t.Fatalf("pinned room not first in list: first=%v", rooms[0].ID)
	}

	// An active room with unread counts; archiving hides it from unread but
	// keeps it listed with status=archived and read-only.
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "未读回复")
	if got := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID); got.UnreadCount != 1 {
		t.Fatalf("unread before archive = %d, want 1", got.UnreadCount)
	}
	w = callChatRoomHandler(t, testHandler.SetChatRoomArchived, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/archive", map[string]any{"archived": true},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("SetChatRoomArchived: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var archived ChatRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &archived); err != nil {
		t.Fatalf("decode archived room: %v", err)
	}
	if archived.Status != "archived" || archived.UnreadCount != 0 {
		t.Fatalf("archived room status=%q unread=%d, want archived/0", archived.Status, archived.UnreadCount)
	}
	listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.Status != "archived" || listed.UnreadCount != 0 {
		t.Fatalf("listed archived room status=%q unread=%d, want archived/0", listed.Status, listed.UnreadCount)
	}
	// Pin is a write operation too: archived rooms reject it until unarchived.
	w = callChatRoomHandler(t, testHandler.SetChatRoomPinned, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/pin", map[string]any{"pinned": true},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("pin archived room: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages", map[string]any{"content": "hello"},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("send to archived room: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	// Unarchive returns it to active; unpin clears the pinned flag.
	w = callChatRoomHandler(t, testHandler.SetChatRoomArchived, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/archive", map[string]any{"archived": false},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("unarchive: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	w = callChatRoomHandler(t, testHandler.SetChatRoomPinned, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/pin", map[string]any{"pinned": false},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("unpin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var unpinned ChatRoomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &unpinned); err != nil {
		t.Fatalf("decode unpinned room: %v", err)
	}
	if unpinned.Pinned || unpinned.Status != "active" {
		t.Fatalf("after unarchive/unpin pinned=%v status=%q, want false/active", unpinned.Pinned, unpinned.Status)
	}
}

func TestChatRoomDB_Migration844RepairsExistingDirtyCursors(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	if _, err := testPool.Exec(context.Background(),
		`UPDATE chat_room SET next_sequence = 28, last_read_sequence = 100 WHERE id = $1`, roomUUID); err != nil {
		t.Fatalf("seed dirty cursor: %v", err)
	}
	raw, err := os.ReadFile("../../migrations/844_chat_room_read_cursor_clamp.up.sql")
	if err != nil {
		t.Fatalf("read migration 844: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), string(raw)); err != nil {
		t.Fatalf("run migration 844: %v", err)
	}
	var next, lastRead int64
	if err := testPool.QueryRow(context.Background(),
		`SELECT next_sequence, last_read_sequence FROM chat_room WHERE id = $1`, roomUUID,
	).Scan(&next, &lastRead); err != nil {
		t.Fatalf("load repaired cursor: %v", err)
	}
	if next != 28 || lastRead != 28 {
		t.Fatalf("after migration 844 next=%d last_read=%d, want 28/28", next, lastRead)
	}
	// The next agent reply allocates sequence 29 and is unread again.
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "修复后的新回复")
	listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 1 || listed.LastReadSequence != 28 {
		t.Fatalf("after repair + new message unread=%d last_read=%d, want 1/28", listed.UnreadCount, listed.LastReadSequence)
	}
}

func insertRoomTestAttachment(t *testing.T, uploaderID, filename string) string {
	t.Helper()
	id := uuid.NewString()
	att, err := testHandler.Queries.CreateAttachment(context.Background(), db.CreateAttachmentParams{
		ID:           parseUUID(id),
		WorkspaceID:  parseUUID(testWorkspaceID),
		UploaderType: "member",
		UploaderID:   parseUUID(uploaderID),
		Filename:     filename,
		Url:          "https://cdn.example.com/" + filename,
		ContentType:  "image/png",
		SizeBytes:    1024,
	})
	if err != nil {
		t.Fatalf("create attachment: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		testPool.Exec(ctx, `DELETE FROM chat_room_message_attachment WHERE attachment_id = $1`, att.ID)
		testPool.Exec(ctx, `DELETE FROM attachment WHERE id = $1`, att.ID)
	})
	return id
}

func decodeRoomMessageList(t *testing.T, w *httptest.ResponseRecorder) ([]ChatRoomMessageResponse, bool) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("ListChatRoomMessages: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Messages []ChatRoomMessageResponse `json:"messages"`
		HasMore  bool                      `json:"has_more"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	return out.Messages, out.HasMore
}

func TestChatRoomDB_MessageAttachmentsAndClaim(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	runtimeID := handlerTestRuntimeID(t)
	attID := insertRoomTestAttachment(t, testUserID, "screenshot.png")

	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "看这张截图", "attachment_ids": []string{attID}},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusCreated {
		t.Fatalf("send with attachment: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var sent struct {
		Message ChatRoomMessageResponse `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil {
		t.Fatalf("decode send: %v", err)
	}
	if len(sent.Message.Attachments) != 1 || sent.Message.Attachments[0].ID != attID {
		t.Fatalf("send response attachments = %+v, want %s", sent.Message.Attachments, attID)
	}
	var joinCount int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_room_message_attachment WHERE message_id = $1 AND attachment_id = $2`,
		sent.Message.ID, attID).Scan(&joinCount); err != nil || joinCount != 1 {
		t.Fatalf("join rows = %d (err %v), want 1", joinCount, err)
	}

	// Listing returns attachments bound to each message.
	listed, hasMore := decodeRoomMessageList(t, callChatRoomHandler(t, testHandler.ListChatRoomMessages,
		http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages",
		nil, map[string]string{"roomId": fx.RoomID}))
	if hasMore || len(listed) != 1 || len(listed[0].Attachments) != 1 || listed[0].Attachments[0].ID != attID {
		t.Fatalf("listed messages = %+v has_more=%v", listed, hasMore)
	}

	// The next agent task claim carries the attachment id/filename, and the
	// daemon prompt renders the download handle.
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.TriggerMessage == nil {
		t.Fatalf("claim missing trigger message: %+v", claim.ChatRoom)
	}
	if len(claim.ChatRoom.TriggerMessage.Attachments) != 1 ||
		claim.ChatRoom.TriggerMessage.Attachments[0].ID != attID ||
		claim.ChatRoom.TriggerMessage.Attachments[0].Filename != "screenshot.png" {
		t.Fatalf("claim trigger attachments = %+v", claim.ChatRoom.TriggerMessage.Attachments)
	}
	claimJSON, _ := json.Marshal(claim)
	var daemonTask daemon.Task
	if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
		t.Fatalf("decode claim into daemon task: %v", err)
	}
	prompt := daemon.BuildPrompt(daemonTask, "claude")
	for _, want := range []string{attID, "screenshot.png", "multica attachment download"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("daemon prompt missing %q:\n%s", want, prompt)
		}
	}

	// A bound attachment cannot be attached a second time.
	w = callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "再次发送", "attachment_ids": []string{attID}},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("reuse bound attachment: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	// Someone else's upload is rejected even when unbound.
	foreignID := insertRoomTestAttachment(t, uuid.NewString(), "foreign.png")
	w = callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "借用附件", "attachment_ids": []string{foreignID}},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("foreign attachment: expected 400, got %d: %s", w.Code, w.Body.String())
	}

	// Attachment-only messages are accepted.
	onlyAttID := insertRoomTestAttachment(t, testUserID, "only.png")
	w = callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "", "attachment_ids": []string{onlyAttID}},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusCreated {
		t.Fatalf("attachment-only send: expected 201, got %d: %s", w.Code, w.Body.String())
	}

	// Deleting the room removes its attachments and join rows (no orphans).
	w = callChatRoomHandler(t, testHandler.DeleteChatRoom, http.MethodDelete,
		"/api/chat/rooms/"+fx.RoomID, nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusNoContent {
		t.Fatalf("DeleteChatRoom: expected 204, got %d: %s", w.Code, w.Body.String())
	}
	var remainingAtt, remainingJoin int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM attachment WHERE id = ANY($1::uuid[])`,
		[]string{attID, onlyAttID}).Scan(&remainingAtt); err != nil || remainingAtt != 0 {
		t.Fatalf("remaining room attachments = %d (err %v), want 0", remainingAtt, err)
	}
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_room_message_attachment WHERE room_id = $1`,
		fx.RoomID).Scan(&remainingJoin); err != nil || remainingJoin != 0 {
		t.Fatalf("remaining room attachment links = %d (err %v), want 0", remainingJoin, err)
	}
}

func TestChatRoomDB_MessagePaginationHasMore(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	for i := 1; i <= 7; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("消息 %d", i))
	}
	path := "/api/chat/rooms/" + fx.RoomID + "/messages?limit=3"
	page, hasMore := decodeRoomMessageList(t, callChatRoomHandler(t, testHandler.ListChatRoomMessages,
		http.MethodGet, path, nil, map[string]string{"roomId": fx.RoomID}))
	if !hasMore || len(page) != 3 {
		t.Fatalf("latest page len=%d has_more=%v, want 3/true", len(page), hasMore)
	}
	if page[0].Sequence != 5 || page[2].Sequence != 7 {
		t.Fatalf("latest page sequences = %d..%d, want 5..7", page[0].Sequence, page[2].Sequence)
	}
	// Before the oldest visible sequence returns the previous page and still
	// reports older rows.
	path = fmt.Sprintf("/api/chat/rooms/%s/messages?limit=3&before_sequence=%d", fx.RoomID, page[0].Sequence)
	page, hasMore = decodeRoomMessageList(t, callChatRoomHandler(t, testHandler.ListChatRoomMessages,
		http.MethodGet, path, nil, map[string]string{"roomId": fx.RoomID}))
	if !hasMore || len(page) != 3 || page[0].Sequence != 2 || page[2].Sequence != 4 {
		t.Fatalf("second page = %+v has_more=%v, want seq 2..4 true", page, hasMore)
	}
	path = fmt.Sprintf("/api/chat/rooms/%s/messages?limit=3&before_sequence=%d", fx.RoomID, page[0].Sequence)
	page, hasMore = decodeRoomMessageList(t, callChatRoomHandler(t, testHandler.ListChatRoomMessages,
		http.MethodGet, path, nil, map[string]string{"roomId": fx.RoomID}))
	if hasMore || len(page) != 1 || page[0].Sequence != 1 {
		t.Fatalf("oldest page = %+v has_more=%v, want seq 1 false", page, hasMore)
	}
}

func TestChatRoomDB_MessageAttachmentLinkFailureRollsBack(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 0)
	attA := insertRoomTestAttachment(t, testUserID, "first.png")
	attB := insertRoomTestAttachment(t, testUserID, "second.png")
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	fn := "fx_room_link_conflict_" + suffix
	trigger := "trg_room_link_conflict_" + suffix

	// Simulate a concurrent sender claiming attB just after the handler's
	// eligibility check: the AFTER INSERT trigger on our room's new message
	// inserts a join row for attB, so the subsequent link statement can bind
	// only attA and reports a partial count. The handler must roll back the
	// whole transaction, leaving neither the message nor any join rows.
	if err := testutil.ExecDDL(context.Background(), testPool, fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.room_id = '%s'::uuid AND NEW.sender_type = 'member' THEN
				INSERT INTO chat_room_message_attachment (message_id, attachment_id, room_id)
				VALUES (NEW.id, '%s'::uuid, NEW.room_id)
				ON CONFLICT DO NOTHING;
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER %s AFTER INSERT ON chat_room_message
		FOR EACH ROW EXECUTE FUNCTION %s();
	`, fn, fx.RoomID, attB, trigger, fn)); err != nil {
		t.Fatalf("install link-conflict trigger: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if err := testutil.ExecDDL(ctx, testPool, fmt.Sprintf(`
			DROP TRIGGER IF EXISTS %s ON chat_room_message;
			DROP FUNCTION IF EXISTS %s();
		`, trigger, fn)); err != nil {
			t.Logf("cleanup link-conflict trigger: %v", err)
		}
		// Remove the fixture message if the handler unexpectedly left it.
		testPool.Exec(ctx, `DELETE FROM chat_room_message_attachment WHERE room_id = $1`, fx.RoomID)
		testPool.Exec(ctx, `DELETE FROM chat_room_message WHERE room_id = $1 AND content = '并发绑定失败测试'`, fx.RoomID)
	})

	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "并发绑定失败测试", "attachment_ids": []string{attA, attB}},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("send with link conflict: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var msgCount, linkCount int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_room_message WHERE room_id = $1 AND content = '并发绑定失败测试'`,
		fx.RoomID).Scan(&msgCount); err != nil || msgCount != 0 {
		t.Fatalf("rolled-back message rows = %d (err %v), want 0", msgCount, err)
	}
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_room_message_attachment WHERE room_id = $1`,
		fx.RoomID).Scan(&linkCount); err != nil || linkCount != 0 {
		t.Fatalf("rolled-back attachment links = %d (err %v), want 0", linkCount, err)
	}
	// Both uploads are still unbound and eligible for a later send.
	eligible, err := testHandler.Queries.ListEligibleChatRoomAttachments(
		context.Background(), parseUUID(testWorkspaceID), "member", parseUUID(testUserID),
		[]pgtype.UUID{parseUUID(attA), parseUUID(attB)},
	)
	if err != nil || len(eligible) != 2 {
		t.Fatalf("eligible attachments after rollback = %d (err %v), want 2", len(eligible), err)
	}
}

func TestChatRoomDB_MessageCopyReplyQuoteFields(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	// Seed a leader reply and quote it from a later human message.
	insertRoomTestMessage(t, fx.RoomID, "agent", fx.LeadID, "这是原消息")
	msgs, _ := decodeRoomMessageList(t, callChatRoomHandler(t, testHandler.ListChatRoomMessages,
		http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/messages",
		nil, map[string]string{"roomId": fx.RoomID}))
	quoted := msgs[len(msgs)-1]
	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost,
		"/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "收到，回复你", "reply_to_message_id": quoted.ID},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusCreated {
		t.Fatalf("reply send: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var sent struct {
		Message ChatRoomMessageResponse `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if sent.Message.ReplyToMessageID != quoted.ID {
		t.Fatalf("reply_to_message_id = %q, want %q", sent.Message.ReplyToMessageID, quoted.ID)
	}
}

func TestChatRoomDB_ArchiveCancelsActiveTasksAndRejectsAgentWrites(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 1)
	runtimeID := handlerTestRuntimeID(t)
	a1 := fx.Members[1]
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 查一下资料")
	if len(tasks) != 1 || tasks[0].AgentTaskID == "" {
		t.Fatalf("send room message tasks = %+v, want one agent-backed task", tasks)
	}
	leadTask := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadTask.ID)

	w := callChatRoomHandler(t, testHandler.SetChatRoomArchived, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/archive", map[string]any{"archived": true},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("SetChatRoomArchived: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var agentTaskStatus string
	if err := testPool.QueryRow(context.Background(),
		`SELECT status FROM agent_task_queue WHERE id = $1`, parseUUID(leadTask.ID)).Scan(&agentTaskStatus); err != nil {
		t.Fatalf("load agent task status: %v", err)
	}
	if agentTaskStatus != "cancelled" {
		t.Fatalf("agent task status after archiving room = %q, want cancelled", agentTaskStatus)
	}
	var roomTaskState string
	if err := testPool.QueryRow(context.Background(),
		`SELECT state FROM chat_room_task WHERE agent_task_id = $1`, parseUUID(leadTask.ID)).Scan(&roomTaskState); err != nil {
		t.Fatalf("load room task state: %v", err)
	}
	if roomTaskState != "cancelled" {
		t.Fatalf("room task state after archiving room = %q, want cancelled", roomTaskState)
	}

	w = callChatRoomHandler(t, testHandler.SetChatRoomPinned, http.MethodPatch,
		"/api/chat/rooms/"+fx.RoomID+"/pin", map[string]any{"pinned": true},
		map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("pin archived room: expected 400, got %d: %s", w.Code, w.Body.String())
	}

	writes := []struct {
		name string
		fn   http.HandlerFunc
		path string
		body any
	}{
		{"assign", testHandler.AgentRoomAssign, "/api/room/assign", map[string]any{"agent_name": fx.Names[fx.LeadID], "instruction": "继续"}},
		{"reply", testHandler.AgentRoomReply, "/api/room/reply", map[string]any{"agent_name": fx.Names[a1], "content": "继续"}},
		{"result", testHandler.AgentRoomResult, "/api/room/result", map[string]any{"content": "归档后写入"}},
		{"remember", testHandler.AgentRoomRemember, "/api/room/remember", map[string]any{"text": "归档后记忆"}},
		{"forget", testHandler.AgentRoomForget, "/api/room/forget", map[string]any{"query": "资料"}},
		{"cancel", testHandler.AgentRoomCancel, "/api/room/cancel", map[string]any{"task_id": tasks[0].ID}},
	}
	for _, tc := range writes {
		w = callAgentRoomHandler(t, tc.fn, http.MethodPost, tc.path, tc.body, leadTask.ID)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s on archived room: expected 400, got %d: %s", tc.name, w.Code, w.Body.String())
		}
	}
	for _, m := range roomMessages(t, fx.RoomID) {
		if strings.Contains(m.Content, "归档后写入") || strings.Contains(m.Content, "归档后记忆") {
			t.Fatalf("archived room accepted agent write: %+v", m)
		}
	}
}
