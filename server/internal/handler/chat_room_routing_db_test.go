package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func setRoomAgentProfile(t *testing.T, agentID, description, instructions string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent SET description = $2, instructions = $3 WHERE id = $1`, agentID, description, instructions); err != nil {
		t.Fatalf("set agent profile: %v", err)
	}
}

func sendRoomMessageWithReply(t *testing.T, roomID, content, replyTo string) (ChatRoomMessageResponse, []ChatRoomTaskResponse) {
	t.Helper()
	body := map[string]any{"content": content}
	if replyTo != "" {
		body["reply_to_message_id"] = replyTo
	}
	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost, "/api/chat/rooms/"+roomID+"/messages",
		body, map[string]string{"roomId": roomID})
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

func roomTaskCountByKind(t *testing.T, roomID, kind string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = $2`, roomID, kind).Scan(&n); err != nil {
		t.Fatalf("count room tasks by kind: %v", err)
	}
	return n
}

func roomTaskByKind(t *testing.T, roomID, kind string) db.ChatRoomTask {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(),
		`SELECT id::text FROM chat_room_task WHERE room_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, roomID, kind).Scan(&id); err != nil {
		t.Fatalf("load room task by kind %s: %v", kind, err)
	}
	return roomTaskByID(t, id)
}

func TestChatRoomDB_GreetingWithoutDutyFallsBackToLeader(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)

	// Greetings are no longer a hard broadcast rule. Without an available duty
	// agent the message falls back to the leader so nobody is left waiting.
	_, tasks := sendRoomMessage(t, fx.RoomID, "大家好")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("greeting fallback tasks = %+v, want only leader %s", tasks, fx.LeadID)
	}
	var meta struct {
		RouteMode string `json:"route_mode"`
	}
	if err := json.Unmarshal([]byte(taskMetadataJSON(t, tasks[0].ID)), &meta); err != nil || meta.RouteMode != "leader_fallback" {
		t.Fatalf("greeting fallback metadata = %s (err=%v), want leader_fallback", taskMetadataJSON(t, tasks[0].ID), err)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("no-duty greeting created %d hidden route tasks, want 0", got)
	}
}

// TestChatRoomDB_CasualGreetingsAndEmojiUseDutyModelNotSilentDrop replaces the
// DAWE-87 incident: casual pings and pure emoji must never be silently dropped.
// They now go through the hidden duty routing turn; the model may answer as
// leader (or pick a member), and there is still no server-side LLM call.
func TestChatRoomDB_CasualGreetingsAndEmojiUseDutyModelNotSilentDrop(t *testing.T) {
	requireDB(t)
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	runtimeID := handlerTestRuntimeID(t)

	calls := withRoomLLMCalls(t, func(_ int, _, _ string) (int, string) {
		t.Error("unexpected server-side LLM call for group chat routing")
		return http.StatusOK, `{"action":"idle"}`
	})
	for _, content := range []string{"雷猴", "在吗", "有人吗", "👋"} {
		msg, tasks := sendRoomMessage(t, fx.RoomID, content)
		if len(tasks) != 0 {
			t.Fatalf("%q returned visible tasks before duty decision: %+v", content, tasks)
		}
		if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got == 0 {
			t.Fatalf("%q did not create a hidden route task", content)
		}
		claim := claimNextRoomTask(t, dutyRuntimeID)
		if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindRoute {
			t.Fatalf("%q duty claim = %+v, want route", content, claim)
		}
		startRoomAgentTask(t, claim.ID)
		completeRoomAgentTask(t, claim.ID, `{"action":"leader"}`, "")
		var owner string
		var metadata string
		if err := testPool.QueryRow(context.Background(), `
			SELECT owner_agent_id::text, metadata::text FROM chat_room_task
			WHERE room_id = $1 AND kind = 'root' AND trigger_message_id = $2
			ORDER BY created_at DESC LIMIT 1`, fx.RoomID, msg.ID).Scan(&owner, &metadata); err != nil {
			t.Fatalf("%q leader fallback task missing: %v", content, err)
		}
		if owner != fx.LeadID {
			t.Fatalf("%q routed owner = %s, want leader %s", content, owner, fx.LeadID)
		}
		var taskMeta map[string]any
		if err := json.Unmarshal([]byte(metadata), &taskMeta); err != nil || taskMeta["route_mode"] != "route_leader" {
			t.Fatalf("%q task metadata = %s, want route_leader", content, metadata)
		}
		// Consume the visible leader reply so the room stays clean for the next case.
		leadClaim := claimNextRoomTask(t, runtimeID)
		startRoomAgentTask(t, leadClaim.ID)
		completeRoomAgentTask(t, leadClaim.ID, "在的，你说。", "")
	}
	if got := len(*calls); got != 0 {
		t.Fatalf("duty routing made %d server LLM calls, want 0", got)
	}
}

func roomRootTasksByTrigger(t *testing.T, roomID, triggerMessageID string) []db.ChatRoomTask {
	t.Helper()
	rows, err := testPool.Query(context.Background(), `
		SELECT id::text FROM chat_room_task
		WHERE room_id = $1 AND kind = 'root' AND trigger_message_id = $2
		ORDER BY created_at ASC`, roomID, triggerMessageID)
	if err != nil {
		t.Fatalf("query root tasks: %v", err)
	}
	defer rows.Close()
	var out []db.ChatRoomTask
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan root task: %v", err)
		}
		out = append(out, roomTaskByID(t, id))
	}
	return out
}

func assertNoRouteHintMessages(t *testing.T, roomID string) {
	t.Helper()
	msgs := roomMessages(t, roomID)
	for _, m := range msgs {
		if m.SenderType == "system" && strings.Contains(m.Content, "这题交给") {
			t.Fatalf("visible route hint leaked into room messages: %+v", m)
		}
	}
}

func taskMetadataJSON(t *testing.T, roomTaskID string) string {
	t.Helper()
	var meta string
	if err := testPool.QueryRow(context.Background(), `SELECT metadata::text FROM chat_room_task WHERE id = $1`, roomTaskID).Scan(&meta); err != nil {
		t.Fatalf("load task metadata: %v", err)
	}
	return meta
}

func TestChatRoomDB_DutyModelRoutesKeywordMessagesAndMultiSelects(t *testing.T) {
	requireDB(t)
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	a1, a2 := fx.Members[1], fx.Members[2]
	setRoomAgentProfile(t, a1, "负责代码研发和报错排查，直接动手改代码", "")
	setRoomAgentProfile(t, a2, "负责视觉设计、海报和界面配色", "")

	// 1) Keyword-looking message does NOT route deterministically; it creates a
	// hidden duty route task and the model picks the hands-on dev member.
	msg, tasks := sendRoomMessage(t, fx.RoomID, "改一下代码吧")
	if len(tasks) != 0 {
		t.Fatalf("keyword message must wait for duty model, got visible tasks %+v", tasks)
	}
	route := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute)
	for _, want := range []string{
		"按职责匹配而不是按字面关键词",
		"验收/审核角色不能抢",
		"不要输出 all、idle",
		"1–4 个相关成员",
	} {
		if !strings.Contains(route.Instruction, want) {
			t.Fatalf("route prompt missing %q:\n%s", want, route.Instruction)
		}
	}
	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindRoute {
		t.Fatalf("duty claim = %+v, want route", claim)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[a1]), "")

	rootTasks := roomRootTasksByTrigger(t, fx.RoomID, msg.ID)
	if len(rootTasks) != 1 || uuidToString(rootTasks[0].OwnerAgentID) != a1 {
		t.Fatalf("single selection root tasks = %+v, want only dev %s", rootTasks, a1)
	}
	var rootMeta map[string]any
	if err := json.Unmarshal(rootTasks[0].Metadata, &rootMeta); err != nil ||
		rootMeta["route_mode"] != "route_auto" || rootMeta["route_source"] != "duty_route" {
		t.Fatalf("routed task metadata = %s, want route_auto/duty_route", rootTasks[0].Metadata)
	}
	var routeMeta struct {
		RouteSource   string   `json:"route_source"`
		RouteFallback string   `json:"route_fallback_reason"`
		RouteTargets  []string `json:"route_target_ids"`
	}
	completedRoute := roomTaskByID(t, uuidToString(route.ID))
	if err := json.Unmarshal(completedRoute.Metadata, &routeMeta); err != nil || routeMeta.RouteSource != "duty_route" ||
		routeMeta.RouteFallback != "" || len(routeMeta.RouteTargets) != 1 || routeMeta.RouteTargets[0] != a1 {
		t.Fatalf("route task metadata = %s (err=%v)", completedRoute.Metadata, err)
	}
	assertNoRouteHintMessages(t, fx.RoomID)

	// 2) Multi-select 2 members dispatches both as visible tasks.
	msg2, tasks := sendRoomMessage(t, fx.RoomID, "帮我改代码，再做一张海报")
	if len(tasks) != 0 {
		t.Fatalf("multi-select message must wait for duty model, got visible tasks %+v", tasks)
	}
	claim = claimNextRoomTask(t, dutyRuntimeID)
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, fmt.Sprintf(`{"action":"reply","agents":[%q,%q]}`, fx.Names[a1], fx.Names[a2]), "")
	rootTasks = roomRootTasksByTrigger(t, fx.RoomID, msg2.ID)
	owners := map[string]bool{}
	for _, task := range rootTasks {
		owners[uuidToString(task.OwnerAgentID)] = true
	}
	if len(rootTasks) != 2 || !owners[a1] || !owners[a2] || owners[fx.LeadID] {
		t.Fatalf("multi-select root tasks = %+v, want dev+design without leader", rootTasks)
	}
	assertNoRouteHintMessages(t, fx.RoomID)

	// 3) With no duty agent the same keyword message goes to the leader, never
	// to a keyword-matched member.
	if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(context.Background(), parseUUID(testWorkspaceID), "", false); err != nil {
		t.Fatalf("clear duty agent: %v", err)
	}
	fx3 := newChatRoomTestFixture(t, "", 2)
	setRoomAgentProfile(t, fx3.Members[1], "负责代码研发和报错排查", "")
	setRoomAgentProfile(t, fx3.Members[2], "负责视觉设计、海报和界面配色", "")
	_, fallbackTasks := sendRoomMessage(t, fx3.RoomID, "帮我看看这段代码的报错")
	if len(fallbackTasks) != 1 || fallbackTasks[0].OwnerAgentID != fx3.LeadID {
		t.Fatalf("no-duty keyword fallback tasks = %+v, want only leader %s", fallbackTasks, fx3.LeadID)
	}
	if got := roomTaskCountByKind(t, fx3.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("no-duty keyword fallback created %d hidden route tasks, want 0", got)
	}
}

func TestChatRoomDB_NoDutyAgentAmbiguousFallsBackToLeaderWithoutServerLLM(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	preserveWorkspaceSettingsForTest(t)
	calls := withRoomLLMCalls(t, func(_ int, _, _ string) (int, string) {
		t.Error("unexpected server-side LLM call for group chat routing")
		return http.StatusOK, `{"action":"reply","agents":[]}`
	})

	// Unconfigured workspace: ambiguous message goes straight to the leader.
	if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(ctx, parseUUID(testWorkspaceID), "", false); err != nil {
		t.Fatalf("clear duty agent: %v", err)
	}
	fx := newChatRoomTestFixture(t, "", 2)
	setRoomAgentProfile(t, fx.Members[1], "负责海外沟通协调", "")
	setRoomAgentProfile(t, fx.Members[2], "负责用户访谈整理", "")
	_, tasks := sendRoomMessage(t, fx.RoomID, "你怎么看这件事")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("unconfigured duty tasks = %+v, want immediate leader fallback", tasks)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("unconfigured duty created %d hidden route tasks, want 0", got)
	}

	// Configured duty agent but switch disabled: same leader fallback, no LLM.
	dutyAgentID, _ := createDutyAgentTestFixture(t)
	if err := testHandler.Queries.SetWorkspaceChatRoomDutyAgent(ctx, parseUUID(testWorkspaceID), dutyAgentID, false); err != nil {
		t.Fatalf("disable duty agent: %v", err)
	}
	fx2 := newChatRoomTestFixture(t, "", 2)
	setRoomAgentProfile(t, fx2.Members[1], "负责海外沟通协调", "")
	setRoomAgentProfile(t, fx2.Members[2], "负责用户访谈整理", "")
	_, tasks = sendRoomMessage(t, fx2.RoomID, "你怎么看这件事")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx2.LeadID {
		t.Fatalf("disabled duty tasks = %+v, want immediate leader fallback", tasks)
	}
	if got := roomTaskCountByKind(t, fx2.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("disabled duty created %d hidden route tasks, want 0", got)
	}
	if got := len(*calls); got != 0 {
		t.Fatalf("no-duty routing made %d server LLM calls, want 0", got)
	}
}

func TestChatRoomDB_ReplyToAndContinueRouteToRightMember(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1 := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 帮我写一段介绍")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("setup @member tasks = %+v", tasks)
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "这是我们团队的介绍。", "")
	msgs := roomMessages(t, fx.RoomID)
	var a1MsgID string
	for _, m := range msgs {
		if m.SenderType == "agent" && strings.Contains(m.Content, "这是我们团队的介绍") {
			a1MsgID = uuidToString(m.ID)
		}
	}
	if a1MsgID == "" {
		t.Fatal("a1 reply message not found")
	}

	// Reply to the member's message -> that member is routed.
	replyMsg, tasks := sendRoomMessageWithReply(t, fx.RoomID, "再口语一点", a1MsgID)
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("reply-to routing tasks = %+v, want only %s", tasks, a1)
	}
	if replyMsg.ReplyToMessageID != a1MsgID {
		t.Fatalf("stored reply_to_message_id = %q, want %q", replyMsg.ReplyToMessageID, a1MsgID)
	}
	// Continue intent goes back to the latest owner.
	_, tasks = sendRoomMessage(t, fx.RoomID, "继续")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("continue routing tasks = %+v, want only %s", tasks, a1)
	}
	var meta struct {
		RouteMode string `json:"route_mode"`
	}
	if err := json.Unmarshal([]byte(taskMetadataJSON(t, tasks[0].ID)), &meta); err != nil || meta.RouteMode != "continue" {
		t.Fatalf("continue task metadata = %s (err=%v)", taskMetadataJSON(t, tasks[0].ID), err)
	}
}

func TestChatRoomDB_LegacyRuntimeLeaderMentionDispatchesMember(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	setRoomAgentProfile(t, a1, "负责海外沟通协调", "")
	setRoomAgentProfile(t, a2, "负责用户访谈整理", "")

	// Ambiguous message on legacy runtime falls back to a visible leader reply
	// immediately (no hidden route turn that 0.13.0 cannot render).
	_, tasks := sendRoomMessage(t, fx.RoomID, "帮我处理一个事情")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("legacy ambiguous message tasks = %+v, want leader fallback", tasks)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "route"); got != 0 {
		t.Fatalf("legacy runtime received %d hidden route tasks, want 0", got)
	}
	leadClaim := claimNextRoomTask(t, runtimeID)
	if leadClaim.ChatRoom != nil {
		t.Fatalf("legacy runtime received structured room context: %+v", leadClaim.ChatRoom)
	}
	if !strings.Contains(leadClaim.ChatMessage, "@") || !strings.Contains(leadClaim.ChatMessage, "自动") {
		t.Fatalf("legacy prompt missing leader @ delegation guidance:\n%s", leadClaim.ChatMessage)
	}
	startRoomAgentTask(t, leadClaim.ID)
	completeRoomAgentTask(t, leadClaim.ID, "好的，@"+fx.Names[a1]+" 你来看下这个问题。", "")

	// Server parses the leader's @mention and pulls the member in naturally.
	var assignID, assignOwner string
	if err := testPool.QueryRow(ctx, `
		SELECT id::text, owner_agent_id::text FROM chat_room_task
		WHERE room_id = $1 AND kind = 'assignment' ORDER BY created_at DESC LIMIT 1`, fx.RoomID).Scan(&assignID, &assignOwner); err != nil {
		t.Fatalf("leader @mention did not create assignment task: %v", err)
	}
	if assignOwner != a1 {
		t.Fatalf("leader @mention assignment owner = %s, want %s", assignOwner, a1)
	}
	assign := roomTaskByID(t, assignID)
	if !chatRoomTaskIsAutoRouted(assign) {
		t.Fatalf("leader mention task missing auto_routed metadata: %s", assign.Metadata)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "summary"); got != 0 {
		t.Fatalf("leader mention created %d summary tasks, want 0", got)
	}
	memberClaim := claimNextRoomTask(t, runtimeID)
	if memberClaim.ChatRoom != nil {
		t.Fatalf("legacy member received structured room context: %+v", memberClaim.ChatRoom)
	}
	if !strings.Contains(memberClaim.ChatMessage, "队长") || !strings.Contains(memberClaim.ChatMessage, "点名") {
		t.Fatalf("legacy member prompt missing mention context:\n%s", memberClaim.ChatMessage)
	}
	startRoomAgentTask(t, memberClaim.ID)
	completeRoomAgentTask(t, memberClaim.ID, "这个问题我来处理，稍后给结论。", "")
	if got := roomTaskCountByKind(t, fx.RoomID, "summary"); got != 0 {
		t.Fatalf("auto-routed legacy member reply woke leader summary: %d", got)
	}
	// Explicit @all and @member remain direct on legacy.
	_, tasks = sendRoomMessage(t, fx.RoomID, "@everyone 各自说一句")
	if len(tasks) != 3 {
		t.Fatalf("@everyone on legacy created %d tasks, want 3", len(tasks))
	}
}

func TestChatRoomDB_LeaderMentionDispatchesAllMentionedMembers(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 4)

	// A user message falls back to the leader on a legacy runtime.
	_, tasks := sendRoomMessage(t, fx.RoomID, "报个数")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("leader fallback tasks = %+v, want leader", tasks)
	}
	leadClaim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadClaim.ID)
	mentions := make([]string, 0, 4)
	for _, id := range fx.Members[1:] {
		mentions = append(mentions, "@"+fx.Names[id])
	}
	completeRoomAgentTask(t, leadClaim.ID, "1，"+fx.LeadName+"在。 "+strings.Join(mentions, " ")+" 都来报个数。", "")

	rows, err := testPool.Query(ctx, `
		SELECT owner_agent_id::text FROM chat_room_task
		WHERE room_id = $1 AND kind = 'assignment' AND state IN ('queued','running')`, fx.RoomID)
	if err != nil {
		t.Fatalf("query assignments: %v", err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			t.Fatalf("scan assignment owner: %v", err)
		}
		got[owner] = true
	}
	for _, id := range fx.Members[1:] {
		if !got[id] {
			t.Fatalf("leader mention missing assignment for member %s (got %v)", fx.Names[id], got)
		}
	}
}

func TestChatRoomDB_LeaderMentionGuardrailBlocksAndNoApproval(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 1)
	a1 := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "处理一下")
	if len(tasks) != 1 {
		t.Fatalf("setup tasks = %d", len(tasks))
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET assignment_count = 8 WHERE id = $1`, tasks[0].ID); err != nil {
		t.Fatalf("set assignment_count: %v", err)
	}
	leadClaim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadClaim.ID)
	completeRoomAgentTask(t, leadClaim.ID, "@"+fx.Names[a1]+" 你来做这个", "")
	if got := roomTaskCountByKind(t, fx.RoomID, "assignment"); got != 0 {
		t.Fatalf("guardrail allowed %d assignments at cap 8", got)
	}
	assertNoPendingRoomApprovals(t, fx.RoomID)
}

func TestChatRoomDB_ExplicitMultipleMentionsRouteToEach(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" @"+fx.Names[a2]+" 你们分别看一下")
	if len(tasks) != 2 {
		t.Fatalf("multi-mention tasks = %d, want 2", len(tasks))
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		owners[task.OwnerAgentID] = true
	}
	if !owners[a1] || !owners[a2] || owners[fx.LeadID] {
		t.Fatalf("multi-mention owners = %+v", owners)
	}
}

func TestChatRoomDB_LeaderMentionEnqueueFailureRollsBackAssignmentCount(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 1)
	a1 := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "处理一下")
	if len(tasks) != 1 {
		t.Fatalf("setup tasks = %d", len(tasks))
	}
	// Remove the member's runtime so enqueueing its assignment fails after the
	// assignment counter has been incremented.
	if _, err := testPool.Exec(ctx, `UPDATE agent SET runtime_id = NULL WHERE id = $1`, a1); err != nil {
		t.Fatalf("clear member runtime: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent SET runtime_id = $2 WHERE id = $1`, a1, runtimeID)
	})

	leadClaim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, leadClaim.ID)
	completeRoomAgentTask(t, leadClaim.ID, "@"+fx.Names[a1]+" 你来做这个", "")
	root := roomTaskByID(t, leadClaim.ChatRoom.RoomTaskID)
	if root.AssignmentCount != 0 {
		t.Fatalf("assignment_count after failed enqueue = %d, want rolled back to 0", root.AssignmentCount)
	}
	assertNoPendingRoomApprovals(t, fx.RoomID)
}

func TestChatRoomDB_ExplicitAllNotifyOnlyAfterLastVisibleReply(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)

	for _, tc := range []struct {
		name    string
		message string
	}{
		{"human_at_all", "@all 大家各自说一句"},
		{"natural_all_call", "都出来嗨"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newChatRoomTestFixture(t, "", 2)
			var mu sync.Mutex
			var notifications []events.Event
			testHandler.Bus.Subscribe(protocol.EventChatRoomNotification, func(e events.Event) {
				payload, _ := e.Payload.(map[string]any)
				if payload["room_id"] != fx.RoomID {
					return
				}
				mu.Lock()
				notifications = append(notifications, e)
				mu.Unlock()
			})
			_, tasks := sendRoomMessage(t, fx.RoomID, tc.message)
			if len(tasks) != 3 {
				t.Fatalf("%s created %d tasks, want 3", tc.message, len(tasks))
			}
			// Complete the leader's reply first while the members are still queued:
			// it must not emit final_summary yet.
			leadClaim := claimNextRoomTask(t, runtimeID)
			if leadClaim.ChatRoom == nil || !leadClaim.ChatRoom.IsLeader {
				t.Fatalf("expected leader first, got %+v", leadClaim.ChatRoom)
			}
			startRoomAgentTask(t, leadClaim.ID)
			completeRoomAgentTask(t, leadClaim.ID, "大家好，我是队长", "")
			mu.Lock()
			if len(notifications) != 0 {
				got := len(notifications)
				mu.Unlock()
				t.Fatalf("leader completion emitted final notification while member replies are still active: %d", got)
			}
			mu.Unlock()
			// Complete the two member replies; only the last one notifies once.
			for i := 0; i < 2; i++ {
				claim := claimNextRoomTask(t, runtimeID)
				startRoomAgentTask(t, claim.ID)
				completeRoomAgentTask(t, claim.ID, "我是成员，大家好", "")
				mu.Lock()
				got := len(notifications)
				mu.Unlock()
				if i == 0 && got != 0 {
					t.Fatalf("first member completion notified early: %d", got)
				}
				if i == 1 && got != 1 {
					t.Fatalf("last visible completion notifications = %d, want 1", got)
				}
			}
		})
	}
}

func TestChatRoomDB_NaturalAllCallWithoutAtAllWakesEveryoneAndEachReplies(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)

	cases := []struct {
		name     string
		message  string
		metadata string
		legacy   bool
	}{
		{
			name:     "legacy_013_natural_all",
			message:  "都出来嗨",
			metadata: `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`,
			legacy:   true,
		},
		{
			name:     "new_runtime_dajia_doushuoshuo",
			message:  "大家都说说",
			metadata: `{"capabilities":["chat-room-v1","chat-room-internal-v1"]}`,
		},
		{
			name:     "new_runtime_baogeshu",
			message:  "都来报个数",
			metadata: `{"capabilities":["chat-room-v1","chat-room-internal-v1"]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestRuntimeMetadata(t, runtimeID, tc.metadata)
			fx := newChatRoomTestFixture(t, "", 2)
			_, tasks := sendRoomMessage(t, fx.RoomID, tc.message)
			if len(tasks) != 3 {
				t.Fatalf("%q created %d tasks, want all 3 members", tc.message, len(tasks))
			}
			owners := map[string]bool{}
			for _, task := range tasks {
				owners[task.OwnerAgentID] = true
				if !strings.Contains(task.ExpectedResult, "1–2 句") || !strings.Contains(task.ExpectedResult, "简短") {
					t.Fatalf("natural all-call task expected_result = %q, want brief natural reply guidance", task.ExpectedResult)
				}
				var meta struct {
					RouteMode string `json:"route_mode"`
				}
				if err := json.Unmarshal([]byte(taskMetadataJSON(t, task.ID)), &meta); err != nil || meta.RouteMode != "natural_all" {
					t.Fatalf("natural all-call task metadata = %s (err=%v), want natural_all", taskMetadataJSON(t, task.ID), err)
				}
			}
			for _, id := range fx.Members {
				if !owners[id] {
					t.Fatalf("natural all-call missed member %s: owners=%+v", id, owners)
				}
			}
			if got := roomTaskCountByKind(t, fx.RoomID, "route"); got != 0 {
				t.Fatalf("natural all-call created %d hidden route tasks, want 0", got)
			}
			// Every member must actually claim and reply with a normal short
			// message, not just have the leader talk about calling them.
			for i := 0; i < 3; i++ {
				claim := claimNextRoomTask(t, runtimeID)
				if tc.legacy {
					if claim.ChatRoom != nil {
						t.Fatalf("legacy runtime received structured room context: %+v", claim.ChatRoom)
					}
				} else if claim.ChatRoom == nil {
					t.Fatal("new runtime claim missing chat_room context")
				}
				startRoomAgentTask(t, claim.ID)
				completeRoomAgentTask(t, claim.ID, fmt.Sprintf("来啦，第%d个报到", i+1), "")
			}
			replies := map[string]int{}
			for _, m := range roomMessages(t, fx.RoomID) {
				if m.SenderType == "agent" && m.SenderID.Valid {
					replies[uuidToString(m.SenderID)]++
				}
			}
			for _, id := range fx.Members {
				if replies[id] == 0 {
					t.Fatalf("member %s did not post a natural reply for %q; replies=%+v", id, tc.message, replies)
				}
			}
			_ = ctx
		})
	}
}

func TestChatRoomDB_LegacyLeaderPlainNameCalloutDispatchesMembers(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	_, tasks := sendRoomMessage(t, fx.RoomID, "帮我处理一个事情")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("legacy setup tasks = %+v, want leader fallback", tasks)
	}
	leadClaim := claimNextRoomTask(t, runtimeID)
	if leadClaim.ChatRoom != nil {
		t.Fatalf("legacy runtime received structured room context: %+v", leadClaim.ChatRoom)
	}
	for _, want := range []string{"点名时必须带 @", "@成员名"} {
		if !strings.Contains(leadClaim.ChatMessage, want) {
			t.Fatalf("legacy leader prompt missing %q:\n%s", want, leadClaim.ChatMessage)
		}
	}
	startRoomAgentTask(t, leadClaim.ID)
	// Leader writes roster names WITHOUT @ in the screenshot style.
	completeRoomAgentTask(t, leadClaim.ID, fx.Names[a1]+"、"+fx.Names[a2]+" 你们出来报到，看看这个问题", "")

	var assignments int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'assignment'`, fx.RoomID).Scan(&assignments); err != nil {
		t.Fatalf("count assignments: %v", err)
	}
	if assignments != 2 {
		t.Fatalf("plain-name leader callout created %d assignments, want 2", assignments)
	}
	// Each called member is actually woken and posts a normal short reply.
	for i := 0; i < 2; i++ {
		claim := claimNextRoomTask(t, runtimeID)
		if claim.ChatRoom != nil {
			t.Fatalf("legacy member received structured room context: %+v", claim.ChatRoom)
		}
		startRoomAgentTask(t, claim.ID)
		completeRoomAgentTask(t, claim.ID, fmt.Sprintf("收到，我来看看（%d）", i+1), "")
	}
	replies := map[string]int{}
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "agent" && m.SenderID.Valid && strings.Contains(m.Content, "我来看看") {
			replies[uuidToString(m.SenderID)]++
		}
	}
	if replies[a1] == 0 || replies[a2] == 0 {
		t.Fatalf("called members did not both reply naturally: %+v", replies)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "summary"); got != 0 {
		t.Fatalf("plain-name leader callout created %d summary tasks, want 0", got)
	}
}

func TestChatRoomDB_RoomClaimPromptBindsEachMembersOwnIdentity(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)

	cases := []struct {
		name     string
		metadata string
		legacy   bool
	}{
		{"new_runtime", `{"capabilities":["chat-room-v1","chat-room-internal-v1"]}`, false},
		{"legacy_013", `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestRuntimeMetadata(t, runtimeID, tc.metadata)
			fx := newChatRoomTestFixture(t, "", 2)
			descriptions := map[string]string{
				fx.LeadID:     "负责统筹协调",
				fx.Members[1]: "负责代码研发和报错排查",
				fx.Members[2]: "负责视觉设计和海报",
			}
			for id, desc := range descriptions {
				setRoomAgentProfile(t, id, desc, "")
			}
			_, tasks := sendRoomMessage(t, fx.RoomID, "@all 请大家报一下名字和职责")
			if len(tasks) != 3 {
				t.Fatalf("@all tasks = %d, want 3", len(tasks))
			}
			for i := 0; i < 3; i++ {
				claim := claimNextRoomTask(t, runtimeID)
				selfID := claim.AgentID
				selfName := fx.Names[selfID]
				selfRole := "成员"
				if selfID == fx.LeadID {
					selfRole = "队长"
				}
				if selfName == "" || descriptions[selfID] == "" {
					t.Fatalf("claim agent %q missing fixture name/description", selfID)
				}
				var prompt string
				if tc.legacy {
					if claim.ChatRoom != nil {
						t.Fatalf("legacy runtime received structured room context: %+v", claim.ChatRoom)
					}
					prompt = claim.ChatMessage
				} else {
					if claim.ChatRoom == nil {
						t.Fatal("new runtime claim missing chat_room context")
					}
					if claim.ChatRoom.AgentID != selfID || claim.ChatRoom.AgentName != selfName ||
						claim.ChatRoom.AgentDescription != descriptions[selfID] {
						t.Fatalf("claim identity context = agent_id %q name %q desc %q, want %q/%q/%q",
							claim.ChatRoom.AgentID, claim.ChatRoom.AgentName, claim.ChatRoom.AgentDescription,
							selfID, selfName, descriptions[selfID])
					}
					claimJSON, _ := json.Marshal(claim)
					var daemonTask daemon.Task
					if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
						t.Fatalf("decode claim payload into daemon task: %v", err)
					}
					prompt = daemon.BuildPrompt(daemonTask, "claude")
				}
				for _, want := range []string{
					"你是群里的「" + selfName + "」",
					"Agent ID: " + selfID,
					"本群身份：" + selfRole,
					"职责：" + descriptions[selfID],
					"成员名单（roster）里只有你自己是你「" + selfName + "」",
					"禁止自称、扮演或冒充其他成员",
					"回复落款/自我介绍必须用你自己的名字与角色",
					"回应群内点名时只用自己的身份",
				} {
					if !strings.Contains(prompt, want) {
						t.Fatalf("%s prompt missing identity %q\n--- prompt ---\n%s", selfName, want, prompt)
					}
				}
				for otherID, otherName := range fx.Names {
					if otherID == selfID {
						continue
					}
					if strings.Contains(prompt, "你是群里的「"+otherName+"」") {
						t.Fatalf("%s prompt labelled self as other member %s", selfName, otherName)
					}
				}
				startRoomAgentTask(t, claim.ID)
				completeRoomAgentTask(t, claim.ID, selfName+"："+selfRole+"报到", "")
			}
		})
	}
}

func TestChatRoomDB_DutyModelInvalidOutputsFallBackToLeader(t *testing.T) {
	requireDB(t)
	cases := []struct {
		name   string
		output string
		reason string
	}{
		{"invalid_json", "not json", "invalid_output"},
		{"idle", `{"action":"idle"}`, "invalid_output"},
		{"all", `{"action":"all","agents":[]}`, "invalid_output"},
		{"unknown_action", `{"action":"broadcast","agents":[]}`, "invalid_output"},
		{"unknown_member", `{"action":"reply","agents":["不存在的成员"]}`, "unknown_agent"},
		{"too_many_members", `{"action":"reply","agents":["一","二","三","四","五"]}`, "invalid_output"},
		{"leader_with_agents", `{"action":"leader","agents":["RoomMember1"]}`, "invalid_output"},
		{"extra_field", `{"action":"leader","extra":true}`, "invalid_output"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
			msg, tasks := sendRoomMessage(t, fx.RoomID, "这个方案你怎么看")
			if len(tasks) != 0 {
				t.Fatalf("send returned visible tasks early: %+v", tasks)
			}
			route := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute)
			claim := claimNextRoomTask(t, dutyRuntimeID)
			if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindRoute {
				t.Fatalf("duty claim = %+v, want route", claim)
			}
			startRoomAgentTask(t, claim.ID)
			completeRoomAgentTask(t, claim.ID, tc.output, "")
			rootTasks := roomRootTasksByTrigger(t, fx.RoomID, msg.ID)
			if len(rootTasks) != 1 || uuidToString(rootTasks[0].OwnerAgentID) != fx.LeadID {
				t.Fatalf("fallback root tasks = %+v, want only leader %s", rootTasks, fx.LeadID)
			}
			var rootMeta map[string]any
			if err := json.Unmarshal(rootTasks[0].Metadata, &rootMeta); err != nil || rootMeta["route_mode"] != "leader_fallback" {
				t.Fatalf("fallback task metadata = %s, want leader_fallback", rootTasks[0].Metadata)
			}
			completed := roomTaskByID(t, uuidToString(route.ID))
			var meta map[string]any
			if err := json.Unmarshal(completed.Metadata, &meta); err != nil {
				t.Fatalf("decode route metadata: %v", err)
			}
			if meta["route_fallback_reason"] != tc.reason {
				t.Fatalf("route fallback reason = %v, want %s (metadata=%s)", meta["route_fallback_reason"], tc.reason, completed.Metadata)
			}
			assertNoRouteHintMessages(t, fx.RoomID)
		})
	}
}

func TestChatRoomDB_DirectPlainNameCalloutAndNaturalAll(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	_, tasks := sendRoomMessage(t, fx.RoomID, fx.Names[a1]+"、"+fx.Names[a2]+" 你们来看一下")
	if len(tasks) != 2 {
		t.Fatalf("plain name callout tasks = %d, want 2", len(tasks))
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		owners[task.OwnerAgentID] = true
	}
	if !owners[a1] || !owners[a2] || owners[fx.LeadID] {
		t.Fatalf("plain name callout owners = %+v, want a1+a2 only", owners)
	}

	_, tasks = sendRoomMessage(t, fx.RoomID, "都来报个数")
	if len(tasks) != 3 {
		t.Fatalf("natural all call tasks = %d, want all 3 members", len(tasks))
	}
}

func TestChatRoomDB_LegacyRouteHintsHiddenFromMessagesSearchAndHistory(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1 := fx.Members[1]
	hint := insertRoomMessageForTest(t, fx.RoomID, "system", "",
		"这题交给 "+fx.Names[a1], "system", "",
		[]byte(`{"kind":"route","mode":"deterministic","agent_ids":["`+a1+`"]}`))
	normal := insertRoomMessageForTest(t, fx.RoomID, "system", "", "任务已停止", "system", "", nil)

	msgs := roomMessages(t, fx.RoomID)
	for _, m := range msgs {
		if uuidToString(m.ID) == uuidToString(hint.ID) {
			t.Fatalf("legacy route hint leaked in ListChatRoomMessages: %+v", m)
		}
	}
	foundNormal := false
	for _, m := range msgs {
		if uuidToString(m.ID) == uuidToString(normal.ID) {
			foundNormal = true
		}
	}
	if !foundNormal {
		t.Fatal("normal system message wrongly filtered from room messages")
	}

	w := callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet,
		"/api/chat/rooms/"+fx.RoomID+"/messages/search?q="+url.QueryEscape("这题交给"), nil,
		map[string]string{"roomId": fx.RoomID})
	results, meta := decodeSearchResults(t, w)
	if len(results) != 0 {
		t.Fatalf("legacy route hint leaked in search results: %+v (meta=%v)", results, meta)
	}
	w = callChatRoomHandler(t, testHandler.SearchChatRoomMessages, http.MethodGet,
		"/api/chat/rooms/"+fx.RoomID+"/messages/search?sender=system", nil,
		map[string]string{"roomId": fx.RoomID})
	results, _ = decodeSearchResults(t, w)
	if len(results) != 1 || results[0].ID != uuidToString(normal.ID) {
		t.Fatalf("system sender search = %+v, want only normal system message", results)
	}

	// Agent room history (model context) must also hide the legacy hint.
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 看下群历史")
	if len(tasks) != 1 || tasks[0].AgentTaskID == "" {
		t.Fatalf("setup mention task = %+v", tasks)
	}
	agentW := callAgentRoomHandler(t, testHandler.AgentRoomHistory, http.MethodGet, "/api/room/history", nil, tasks[0].AgentTaskID)
	if agentW.Code != http.StatusOK {
		t.Fatalf("AgentRoomHistory = %d: %s", agentW.Code, agentW.Body.String())
	}
	if strings.Contains(agentW.Body.String(), "这题交给") || strings.Contains(agentW.Body.String(), uuidToString(hint.ID)) {
		t.Fatalf("legacy route hint leaked in agent room history: %s", agentW.Body.String())
	}
}

func TestChatRoomDB_LeaderMentionDedupesAcrossRootsInSameTurn(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)

	t.Run("at_all_members_already_have_roots", func(t *testing.T) {
		setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
		fx := newChatRoomTestFixture(t, "", 2)
		a1, a2 := fx.Members[1], fx.Members[2]
		msg, tasks := sendRoomMessage(t, fx.RoomID, "@all 都来报个数")
		if len(tasks) != 3 {
			t.Fatalf("@all tasks = %d, want 3", len(tasks))
		}
		leadClaim := claimNextRoomTask(t, runtimeID)
		if leadClaim.AgentID != fx.LeadID {
			t.Fatalf("expected leader task first, got agent %s", leadClaim.AgentID)
		}
		startRoomAgentTask(t, leadClaim.ID)
		completeRoomAgentTask(t, leadClaim.ID, "1，"+fx.LeadName+"在。@"+fx.Names[a1]+" @"+fx.Names[a2]+" 都来报个数。", "")

		var assignments int
		if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'assignment'`, fx.RoomID).Scan(&assignments); err != nil {
			t.Fatalf("count assignments: %v", err)
		}
		if assignments != 0 {
			t.Fatalf("@all leader mention created %d duplicate assignments, want 0", assignments)
		}
		for _, owner := range []string{a1, a2} {
			var count int
			if err := testPool.QueryRow(ctx, `
				SELECT count(*) FROM chat_room_task
				WHERE room_id = $1 AND trigger_message_id = $2 AND owner_agent_id = $3
				  AND kind IN ('root','assignment','reply','reassign')
				  AND state NOT IN ('failed','cancelled')`, fx.RoomID, msg.ID, owner).Scan(&count); err != nil {
				t.Fatalf("count target tasks: %v", err)
			}
			if count != 1 {
				t.Fatalf("member %s has %d active tasks for one turn, want 1", fx.Names[owner], count)
			}
		}
	})

	t.Run("model_multi_select_leader_plus_member", func(t *testing.T) {
		fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
		memberID := fx.Members[1]
		msg, tasks := sendRoomMessage(t, fx.RoomID, "这个方案想请两位都出出主意")
		if len(tasks) != 0 {
			t.Fatalf("duty route returned visible tasks early: %+v", tasks)
		}
		routeClaim := claimNextRoomTask(t, dutyRuntimeID)
		if routeClaim.ChatRoom == nil || routeClaim.ChatRoom.InternalKind != service.ChatRoomInternalKindRoute {
			t.Fatalf("duty claim = %+v, want route", routeClaim)
		}
		startRoomAgentTask(t, routeClaim.ID)
		completeRoomAgentTask(t, routeClaim.ID, fmt.Sprintf(`{"action":"reply","agents":[%q,%q]}`, fx.LeadName, fx.Names[memberID]), "")

		leadClaim := claimNextRoomTask(t, runtimeID)
		if leadClaim.AgentID != fx.LeadID {
			t.Fatalf("expected leader visible task first, got agent %s", leadClaim.AgentID)
		}
		startRoomAgentTask(t, leadClaim.ID)
		completeRoomAgentTask(t, leadClaim.ID, "我先说个方向，@"+fx.Names[memberID]+" 你也补充一下。", "")

		var assignments int
		if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'assignment'`, fx.RoomID).Scan(&assignments); err != nil {
			t.Fatalf("count assignments: %v", err)
		}
		if assignments != 0 {
			t.Fatalf("model multi-select leader mention created %d duplicate assignments, want 0", assignments)
		}
		var memberTasks int
		if err := testPool.QueryRow(ctx, `
			SELECT count(*) FROM chat_room_task
			WHERE room_id = $1 AND trigger_message_id = $2 AND owner_agent_id = $3
			  AND kind IN ('root','assignment','reply','reassign')
			  AND state NOT IN ('failed','cancelled')`, fx.RoomID, msg.ID, memberID).Scan(&memberTasks); err != nil {
			t.Fatalf("count member tasks: %v", err)
		}
		if memberTasks != 1 {
			t.Fatalf("model-selected member has %d active tasks for one turn, want 1", memberTasks)
		}
	})
}

func TestChatRoomDB_LegacyRouteHintNotCountedUnread(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1 := fx.Members[1]
	insertRoomMessageForTest(t, fx.RoomID, "system", "",
		"这题交给 "+fx.Names[a1], "system", "",
		[]byte(`{"kind":"route","mode":"deterministic","agent_ids":["`+a1+`"]}`))

	listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 0 {
		t.Fatalf("legacy route hint counted as unread: unread_count=%d, want 0", listed.UnreadCount)
	}
	insertRoomMessageForTest(t, fx.RoomID, "system", "", "任务已停止", "system", "", nil)
	listed = findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID)
	if listed.UnreadCount != 1 {
		t.Fatalf("normal system message unread_count = %d, want 1", listed.UnreadCount)
	}
}
