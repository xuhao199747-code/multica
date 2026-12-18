package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

func TestChatRoomDB_GreetingOpeningWakesAllBrieflyOnce(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1 := fx.Members[1]

	_, tasks := sendRoomMessage(t, fx.RoomID, "大家好")
	if len(tasks) != 3 {
		t.Fatalf("greeting opening created %d tasks, want all 3 members", len(tasks))
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		owners[task.OwnerAgentID] = true
		if !strings.Contains(task.ExpectedResult, "打招呼") || !strings.Contains(task.ExpectedResult, "1–2 句") {
			t.Fatalf("greeting task expected_result = %q, want brief greeting guidance", task.ExpectedResult)
		}
		var meta struct {
			RouteMode string `json:"route_mode"`
		}
		if err := json.Unmarshal([]byte(taskMetadataJSON(t, task.ID)), &meta); err != nil || meta.RouteMode != "greeting" {
			t.Fatalf("greeting task metadata missing greeting mode: %s (err=%v)", taskMetadataJSON(t, task.ID), err)
		}
	}
	for _, id := range fx.Members {
		if !owners[id] {
			t.Fatalf("greeting missed member %s: owners=%+v", id, owners)
		}
	}
	// A second greeting before any reply must not broadcast again.
	_, tasks = sendRoomMessage(t, fx.RoomID, "嗨")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("repeated greeting tasks = %+v, want only leader fallback", tasks)
	}
	// Complete one greeting reply: auto-routed member replies do not wake the
	// leader for a forced summary.
	runtimeID := handlerTestRuntimeID(t)
	claimedIDs := map[string]bool{}
	for i := 0; i < 3; i++ {
		claim := claimNextRoomTask(t, runtimeID)
		claimedIDs[claim.ChatRoom.RoomTaskID] = true
		startRoomAgentTask(t, claim.ID)
		completeRoomAgentTask(t, claim.ID, "大家好，我是成员"+a1[:4], "")
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "summary"); got != 0 {
		t.Fatalf("auto-routed greeting created %d forced leader summaries, want 0", got)
	}
}

// TestChatRoomDB_CasualGreetingsRouteToLeaderNotIdle replays the DAWE-87
// incident: after the room already has a visible agent reply, casual pings like
// 「雷猴」「在吗」「有人吗」 used to fall through to the routing model, which
// answered idle and dropped the message. They must deterministically produce a
// visible leader reply without even calling the model.
func TestChatRoomDB_CasualGreetingsRouteToLeaderNotIdle(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1 := fx.Members[1]

	// Seed an actual visible agent reply so the opening-greeting branch is not
	// the one handling these messages.
	_, setupTasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 打个招呼")
	if len(setupTasks) != 1 || setupTasks[0].OwnerAgentID != a1 {
		t.Fatalf("setup tasks = %+v, want only %s", setupTasks, a1)
	}
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "大家好，我在。", "")
	resetChatRoomMaintenanceState(fx.RoomID)

	calls := withRoomLLMCalls(t, func(_ int, _, _ string) (int, string) {
		return http.StatusOK, `{"action":"idle","agents":[]}`
	})
	for _, content := range []string{"雷猴", "在吗", "有人吗"} {
		_, tasks := sendRoomMessage(t, fx.RoomID, content)
		if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
			t.Fatalf("%q tasks = %+v, want a single visible leader reply", content, tasks)
		}
		if !strings.Contains(tasks[0].ExpectedResult, "接一句") {
			t.Fatalf("%q expected_result = %q, want natural casual reply guidance", content, tasks[0].ExpectedResult)
		}
		var meta struct {
			RouteMode string `json:"route_mode"`
		}
		if err := json.Unmarshal([]byte(taskMetadataJSON(t, tasks[0].ID)), &meta); err != nil || meta.RouteMode != "greeting_reply" {
			t.Fatalf("%q metadata = %s (err=%v), want greeting_reply", content, taskMetadataJSON(t, tasks[0].ID), err)
		}
	}
	if got := len(*calls); got != 0 {
		t.Fatalf("casual greetings called the routing model %d times, want 0", got)
	}

	// Pure emoji still skips without a task.
	_, emojiTasks := sendRoomMessage(t, fx.RoomID, "👋")
	if len(emojiTasks) != 0 {
		t.Fatalf("pure emoji tasks = %+v, want 0", emojiTasks)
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

func TestChatRoomDB_DeterministicRoleRoutingSingleAndMulti(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	setRoomAgentProfile(t, a1, "负责研发和代码，排查报错", "")
	setRoomAgentProfile(t, a2, "负责视觉设计、海报和界面配色", "")

	// Single domain -> the matching member answers directly, not the leader.
	_, tasks := sendRoomMessage(t, fx.RoomID, "帮我看看这段代码的报错")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("single-domain routing tasks = %+v, want only dev member %s", tasks, a1)
	}
	msgs := roomMessages(t, fx.RoomID)
	foundHint := false
	for _, m := range msgs {
		if m.SenderType == "system" && strings.Contains(m.Content, "这题交给") && strings.Contains(m.Content, fx.Names[a1]) {
			foundHint = true
		}
	}
	if !foundHint {
		t.Fatalf("visible route hint missing for deterministic routing: %+v", msgs)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "route"); got != 0 {
		t.Fatalf("deterministic routing created %d hidden route tasks, want 0", got)
	}

	// Cross domain -> both relevant members answer independently.
	_, tasks = sendRoomMessage(t, fx.RoomID, "帮我改代码，再做一张海报")
	if len(tasks) != 2 {
		t.Fatalf("cross-domain routing tasks = %d, want 2: %+v", len(tasks), tasks)
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		owners[task.OwnerAgentID] = true
	}
	if !owners[a1] || !owners[a2] || owners[fx.LeadID] {
		t.Fatalf("cross-domain owners = %+v, want dev+design without leader", owners)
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

func TestChatRoomDB_LeaderKeywordDoesNotCompeteWithMatchingMember(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	// Both the leader description and the dev member description carry the
	// same keywords; only the non-leader member may be selected.
	setRoomAgentProfile(t, fx.LeadID, "负责研发代码和报错处理的队长", "")
	setRoomAgentProfile(t, a1, "负责研发和代码，排查报错", "")
	setRoomAgentProfile(t, a2, "负责视觉设计、海报和界面配色", "")

	_, tasks := sendRoomMessage(t, fx.RoomID, "帮我看看这段代码的报错")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("leader-keyword routing tasks = %+v, want only member %s (leader %s must not be included)", tasks, a1, fx.LeadID)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, "route"); got != 0 {
		t.Fatalf("leader-keyword deterministic routing created %d hidden route tasks, want 0", got)
	}

	// When no non-leader member matches, the leader may still be the
	// deterministic target for a leader-domain keyword.
	fx2 := newChatRoomTestFixture(t, "", 2)
	setRoomAgentProfile(t, fx2.LeadID, "负责项目排期和进度协调", "")
	setRoomAgentProfile(t, fx2.Members[1], "负责研发和代码", "")
	setRoomAgentProfile(t, fx2.Members[2], "负责视觉设计和海报", "")
	_, tasks = sendRoomMessage(t, fx2.RoomID, "帮我安排一下项目排期和进度")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx2.LeadID {
		t.Fatalf("leader fallback keyword routing tasks = %+v, want only leader %s", tasks, fx2.LeadID)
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

func TestChatRoomDB_GreetingAndAtAllNotifyOnlyAfterLastVisibleReply(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)

	for _, tc := range []struct {
		name    string
		message string
	}{
		{"greeting_opening", "大家好"},
		{"human_at_all", "@all 大家各自说一句"},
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
