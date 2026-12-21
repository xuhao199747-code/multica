package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func dawe108RootTasksByTrigger(t *testing.T, roomID, triggerMessageID string) []db.ChatRoomTask {
	t.Helper()
	rows, err := testPool.Query(context.Background(), `
		SELECT id::text FROM chat_room_task
		WHERE room_id = $1 AND trigger_message_id = $2 AND kind = 'root'
		ORDER BY created_at ASC, id ASC`, roomID, triggerMessageID)
	if err != nil {
		t.Fatalf("query root tasks: %v", err)
	}
	defer rows.Close()
	var out []db.ChatRoomTask
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan root task id: %v", err)
		}
		out = append(out, roomTaskByID(t, id))
	}
	return out
}

func dawe108FailRoomAgentTask(t *testing.T, taskID string) {
	t.Helper()
	req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/fail", map[string]any{
		"error": "simulated primary failure",
	}), "taskId", taskID)
	testutil.Call(t, testHandler.FailTask, req).Want(http.StatusOK)
}

func dawe108ConditionalMessage(names ...string) string {
	return "@" + names[0] + " 按这个改；如果还是卡着，@" + names[1] + " 直接接手。"
}

func TestChatRoomDB_Dawe108_ConditionalDoubleMentionDispatchesOnlyPrimary(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("conditional double-@ tasks = %+v, want only primary %s (%s)", tasks, a1, fx.Names[a1])
	}
	roots := dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)
	if len(roots) != 1 {
		t.Fatalf("root tasks for conditional message = %d, want 1", len(roots))
	}
	if got := roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_task rt
		JOIN agent_task_queue t ON t.id = rt.agent_task_id
		WHERE rt.room_id = $1 AND rt.owner_agent_id = $2 AND t.status IN ('queued','dispatched','running')`,
		fx.RoomID, a2); got != 0 {
		t.Fatalf("standby agent has %d active agent tasks, want 0", got)
	}

	var fallback struct {
		state         string
		fallbackAgent string
		primaryTaskID string
		primaryAgent  string
		reason        string
	}
	if err := testPool.QueryRow(ctx, `
		SELECT state, fallback_agent_id::text, COALESCE(primary_room_task_id::text, ''),
		       primary_agent_id::text, reason
		FROM chat_room_task_fallback
		WHERE room_id = $1 AND trigger_message_id = $2`, fx.RoomID, msg.ID).Scan(
		&fallback.state, &fallback.fallbackAgent, &fallback.primaryTaskID, &fallback.primaryAgent, &fallback.reason); err != nil {
		t.Fatalf("load fallback standby: %v", err)
	}
	if fallback.state != "standby" || fallback.fallbackAgent != a2 || fallback.primaryTaskID != tasks[0].ID ||
		fallback.primaryAgent != a1 || fallback.reason != "conditional" {
		t.Fatalf("fallback row = %+v, want standby a2/primary %s conditional", fallback, a1)
	}

	var owner, roomTaskID, state string
	if err := testPool.QueryRow(ctx, `
		SELECT owner_agent_id::text, COALESCE(room_task_id::text, ''), state
		FROM chat_room_message_claim WHERE room_id = $1 AND message_id = $2`, fx.RoomID, msg.ID).Scan(
		&owner, &roomTaskID, &state); err != nil {
		t.Fatalf("load message claim: %v", err)
	}
	if owner != a1 || roomTaskID != tasks[0].ID || state != "claimed" {
		t.Fatalf("message claim = owner:%s task:%s state:%s, want %s/%s/claimed", owner, roomTaskID, state, a1, tasks[0].ID)
	}

	var meta struct {
		RouteMode        string   `json:"route_mode"`
		RouteSource      string   `json:"route_source"`
		FallbackReason   string   `json:"fallback_reason"`
		FallbackAgentIDs []string `json:"fallback_agent_ids"`
	}
	if err := json.Unmarshal([]byte(taskMetadataJSON(t, tasks[0].ID)), &meta); err != nil {
		t.Fatalf("decode task metadata: %v", err)
	}
	if meta.RouteMode != "mention_fallback" || meta.RouteSource != "explicit_rule" ||
		meta.FallbackReason != "conditional" || len(meta.FallbackAgentIDs) != 1 || meta.FallbackAgentIDs[0] != a2 {
		t.Fatalf("primary task metadata = %+v, want mention_fallback/conditional with standby %s", meta, a2)
	}
}

func TestChatRoomDB_Dawe108_PrimaryFailurePromotesStandbyOnce(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
	if len(tasks) != 1 {
		t.Fatalf("setup tasks = %d, want 1", len(tasks))
	}
	primary := tasks[0]
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ID != primary.AgentTaskID {
		t.Fatalf("claimed task = %s, want primary agent task %s", claim.ID, primary.AgentTaskID)
	}
	startRoomAgentTask(t, claim.ID)
	dawe108FailRoomAgentTask(t, claim.ID)

	roots := dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)
	if len(roots) != 2 {
		t.Fatalf("root tasks after primary failure = %d, want 2 (primary + fallback)", len(roots))
	}
	fallbackTask := roots[1]
	if uuidToString(fallbackTask.OwnerAgentID) != a2 {
		t.Fatalf("fallback task owner = %s, want %s (%s)", fallbackTask.OwnerAgentID, a2, fx.Names[a2])
	}
	if fallbackTask.Kind != "root" || fallbackTask.State != "queued" {
		t.Fatalf("fallback task = %+v, want queued root", fallbackTask)
	}
	var meta struct {
		RouteMode      string `json:"route_mode"`
		TriggerReason  string `json:"fallback_trigger_reason"`
		FromPrimaryID  string `json:"fallback_from_task_id"`
		FromPrimaryUID string `json:"fallback_from_agent_id"`
	}
	if err := json.Unmarshal([]byte(taskMetadataJSON(t, uuidToString(fallbackTask.ID))), &meta); err != nil {
		t.Fatalf("decode fallback metadata: %v", err)
	}
	if meta.RouteMode != "fallback_standby" || meta.TriggerReason != "failed" ||
		meta.FromPrimaryID != primary.ID || meta.FromPrimaryUID != a1 {
		t.Fatalf("fallback metadata = %+v, want failed promotion from %s/%s", meta, primary.ID, a1)
	}
	var fbState, fbResultTask string
	if err := testPool.QueryRow(ctx, `
		SELECT state, COALESCE(triggered_room_task_id::text, '')
		FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2`,
		fx.RoomID, msg.ID).Scan(&fbState, &fbResultTask); err != nil {
		t.Fatalf("load fallback row: %v", err)
	}
	if fbState != "triggered" || fbResultTask != uuidToString(fallbackTask.ID) {
		t.Fatalf("fallback row = state:%s task:%s, want triggered/%s", fbState, fbResultTask, uuidToString(fallbackTask.ID))
	}
	var owner, claimTask string
	if err := testPool.QueryRow(ctx, `
		SELECT owner_agent_id::text, COALESCE(room_task_id::text, '')
		FROM chat_room_message_claim WHERE room_id = $1 AND message_id = $2`,
		fx.RoomID, msg.ID).Scan(&owner, &claimTask); err != nil {
		t.Fatalf("load claim after promotion: %v", err)
	}
	if owner != a2 || claimTask != uuidToString(fallbackTask.ID) {
		t.Fatalf("claim after promotion = owner:%s task:%s, want %s/%s", owner, claimTask, a2, uuidToString(fallbackTask.ID))
	}
	// A duplicate/late trigger is idempotent and never creates a third task.
	reloaded := roomTaskByID(t, primary.ID)
	if again := testHandler.triggerRoomTaskFallbacks(ctx, mustGetRoom(t, fx.RoomID), reloaded, "failed"); len(again) != 0 {
		t.Fatalf("duplicate trigger created tasks: %+v", again)
	}
	if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 2 {
		t.Fatalf("root tasks after duplicate trigger = %d, want 2", got)
	}
	// The generic retry notice is replaced by the visible handover notice.
	var sawHandover, sawGenericRetry bool
	for _, m := range roomMessages(t, fx.RoomID) {
		if m.SenderType == "system" && strings.Contains(m.Content, "已由备选") {
			sawHandover = true
		}
		if m.SenderType == "system" && strings.Contains(m.Content, "刚才那条回复没成功") {
			sawGenericRetry = true
		}
	}
	if !sawHandover || sawGenericRetry {
		t.Fatalf("notices handover=%v genericRetry=%v, want handover notice only", sawHandover, sawGenericRetry)
	}
	if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 2 {
		t.Fatalf("final root task count = %d, want 2", got)
	}
}

func mustGetRoom(t *testing.T, roomID string) db.ChatRoom {
	t.Helper()
	room, err := testHandler.Queries.GetChatRoom(context.Background(), parseUUID(roomID))
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	return room
}

func TestChatRoomDB_Dawe108_PrimaryTimeoutPromotesStandby(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
	if len(tasks) != 1 {
		t.Fatalf("setup tasks = %d, want 1", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ID != tasks[0].AgentTaskID {
		t.Fatalf("claimed task = %s, want primary %s", claim.ID, tasks[0].AgentTaskID)
	}
	startRoomAgentTask(t, claim.ID)
	// DAWE-107 counts real live activity (room task updated_at AND the backing
	// agent task's started_at / messages). Age both so this task is genuinely
	// idle past the 15-minute cutoff.
	ageRoomTaskForSweep(t, tasks[0].ID, tasks[0].AgentTaskID, 30*time.Minute)
	if changed := testHandler.SweepStaleChatRoomTasks(ctx, 15*time.Minute, 100); changed < 1 {
		t.Fatalf("stale sweep changed = %d, want >= 1", changed)
	}
	roots := dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)
	if len(roots) != 2 || uuidToString(roots[1].OwnerAgentID) != a2 {
		t.Fatalf("root tasks after timeout = %+v, want primary + fallback %s", roots, a2)
	}
	var meta struct {
		TriggerReason string `json:"fallback_trigger_reason"`
	}
	if err := json.Unmarshal(roots[1].Metadata, &meta); err != nil || meta.TriggerReason != "timeout" {
		t.Fatalf("fallback trigger reason = %q (err=%v), want timeout", meta.TriggerReason, err)
	}
	var fbState string
	if err := testPool.QueryRow(ctx, `
		SELECT state FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2`,
		fx.RoomID, msg.ID).Scan(&fbState); err != nil || fbState != "triggered" {
		t.Fatalf("fallback state = %q (err=%v), want triggered", fbState, err)
	}
	if got := roomTaskByID(t, tasks[0].ID).State; got != "failed" {
		t.Fatalf("primary room task state = %q, want failed", got)
	}
}

func TestChatRoomDB_Dawe108_HelpRequestPromotesStandbyAndNormalCompletionCancels(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	t.Run("explicit help in reply", func(t *testing.T) {
		fx := newChatRoomTestFixture(t, "", 2)
		a1, a2 := fx.Members[1], fx.Members[2]
		msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
		if len(tasks) != 1 {
			t.Fatalf("setup tasks = %d, want 1", len(tasks))
		}
		claim := claimNextRoomTask(t, runtimeID)
		if claim.ID != tasks[0].AgentTaskID {
			t.Fatalf("claimed task = %s, want primary %s", claim.ID, tasks[0].AgentTaskID)
		}
		startRoomAgentTask(t, claim.ID)
		completeRoomAgentTask(t, claim.ID, "@"+fx.Names[a2]+" 我这边卡住了，你来接手", "")

		roots := dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)
		if len(roots) != 2 || uuidToString(roots[1].OwnerAgentID) != a2 {
			t.Fatalf("root tasks after help reply = %+v, want primary + fallback %s", roots, a2)
		}
		var meta struct {
			TriggerReason string `json:"fallback_trigger_reason"`
		}
		if err := json.Unmarshal(roots[1].Metadata, &meta); err != nil || meta.TriggerReason != "help" {
			t.Fatalf("fallback trigger reason = %q (err=%v), want help", meta.TriggerReason, err)
		}
	})

	t.Run("normal completion cancels standby", func(t *testing.T) {
		fx := newChatRoomTestFixture(t, "", 2)
		a1, a2 := fx.Members[1], fx.Members[2]
		msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
		if len(tasks) != 1 {
			t.Fatalf("setup tasks = %d, want 1", len(tasks))
		}
		claim := claimNextRoomTask(t, runtimeID)
		startRoomAgentTask(t, claim.ID)
		completeRoomAgentTask(t, claim.ID, "已经改好了。", "")

		if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 1 {
			t.Fatalf("root tasks after normal completion = %d, want 1", got)
		}
		var state string
		if err := testPool.QueryRow(context.Background(), `
			SELECT state FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2`,
			fx.RoomID, msg.ID).Scan(&state); err != nil || state != "cancelled" {
			t.Fatalf("standby state after normal completion = %q (err=%v), want cancelled", state, err)
		}
	})
}

func TestChatRoomDB_Dawe108_ParallelMentionsStillDispatchAll(t *testing.T) {
	requireDB(t)
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]
	msg, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" @"+fx.Names[a2]+" 你们一起看一下")
	if len(tasks) != 2 {
		t.Fatalf("parallel mention tasks = %d, want 2", len(tasks))
	}
	owners := map[string]bool{}
	for _, task := range tasks {
		owners[task.OwnerAgentID] = true
	}
	if !owners[a1] || !owners[a2] {
		t.Fatalf("parallel owners = %+v, want both %s and %s", owners, a1, a2)
	}
	if got := roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_message_claim WHERE room_id = $1 AND message_id = $2`,
		fx.RoomID, msg.ID); got != 2 {
		t.Fatalf("parallel per-agent claims = %d, want 2", got)
	}
	if got := roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2`,
		fx.RoomID, msg.ID); got != 0 {
		t.Fatalf("parallel route recorded %d standbys, want 0", got)
	}
}

func TestChatRoomDB_Dawe108_ConcurrentAndLateClaimsAreAtomic(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 2)
	a1, a2 := fx.Members[1], fx.Members[2]

	t.Run("concurrent claim has one winner", func(t *testing.T) {
		seq, err := testHandler.Queries.NextChatRoomSequence(ctx, parseUUID(fx.RoomID))
		if err != nil {
			t.Fatalf("next sequence: %v", err)
		}
		msg, err := testHandler.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID: dbid.NewV7(), RoomID: parseUUID(fx.RoomID), Sequence: seq,
			SenderType: "member", SenderID: parseUUID(testUserID), Content: "并发认领测试",
		})
		if err != nil {
			t.Fatalf("create message: %v", err)
		}
		claimKey := roomMessageClaimKey(parseUUID(fx.RoomID), msg.ID, parseUUID(a1), false)
		agents := []string{a1, a2, fx.LeadID, a1, a2, fx.LeadID, a1, a2}
		var wg sync.WaitGroup
		var mu sync.Mutex
		winners := 0
		for i, agentID := range agents {
			wg.Add(1)
			go func(i int, agentID string) {
				defer wg.Done()
				_, won, cerr := testHandler.Queries.ClaimChatRoomMessage(ctx, dbid.NewV7(),
					parseUUID(fx.RoomID), msg.ID, parseUUID(agentID), claimKey)
				if cerr != nil {
					t.Errorf("claim goroutine %d: %v", i, cerr)
					return
				}
				if won {
					mu.Lock()
					winners++
					mu.Unlock()
				}
			}(i, agentID)
		}
		wg.Wait()
		if winners != 1 {
			t.Fatalf("concurrent claim winners = %d, want exactly 1", winners)
		}
		if got := roomTaskCountByRow(t, `
			SELECT count(*) FROM chat_room_message_claim WHERE room_id = $1 AND message_id = $2`,
			fx.RoomID, msg.ID); got != 1 {
			t.Fatalf("claim rows = %d, want 1", got)
		}
	})

	t.Run("late duplicate dispatch is rejected and recorded as standby", func(t *testing.T) {
		msg, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 帮我处理")
		if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
			t.Fatalf("setup single-@ tasks = %+v, want only %s", tasks, a1)
		}
		members, err := testHandler.Queries.ListChatRoomMembers(ctx, parseUUID(fx.RoomID))
		if err != nil {
			t.Fatalf("list members: %v", err)
		}
		infos := testHandler.availableRoomMemberInfos(ctx, members)
		target, ok := roomMemberInfoByID(infos, parseUUID(a2))
		if !ok {
			t.Fatal("missing standby member info")
		}
		dbMsg, err := testHandler.Queries.GetChatRoomMessage(ctx, parseUUID(msg.ID))
		if err != nil {
			t.Fatalf("load trigger message: %v", err)
		}
		if created := testHandler.dispatchRoomMessageTargets(ctx, mustGetRoom(t, fx.RoomID), dbMsg,
			parseUUID(testUserID), []roomMemberInfo{target}, "mention", false); len(created) != 0 {
			t.Fatalf("late duplicate dispatch created %+v, want none", created)
		}
		if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 1 {
			t.Fatalf("root tasks after late duplicate = %d, want 1", got)
		}
		var state, reason, primaryTask string
		if err := testPool.QueryRow(ctx, `
			SELECT state, reason, COALESCE(primary_room_task_id::text, '')
			FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2 AND fallback_agent_id = $3`,
			fx.RoomID, msg.ID, a2).Scan(&state, &reason, &primaryTask); err != nil {
			t.Fatalf("load late-conflict standby: %v", err)
		}
		if state != "standby" || reason != "claim_conflict" || primaryTask != tasks[0].ID {
			t.Fatalf("late-conflict standby = state:%s reason:%s primary:%s, want standby/claim_conflict/%s",
				state, reason, primaryTask, tasks[0].ID)
		}
	})

	t.Run("concurrent fallback triggers promote only one task", func(t *testing.T) {
		msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
		if len(tasks) != 1 {
			t.Fatalf("setup conditional tasks = %d, want 1", len(tasks))
		}
		if _, err := testHandler.Queries.UpdateChatRoomTaskState(ctx, parseUUID(tasks[0].ID), "failed", pgtype.UUID{}, pgtype.UUID{}); err != nil {
			t.Fatalf("mark primary failed: %v", err)
		}
		primary := roomTaskByID(t, tasks[0].ID)
		room := mustGetRoom(t, fx.RoomID)
		var wg sync.WaitGroup
		var mu sync.Mutex
		created := 0
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out := testHandler.triggerRoomTaskFallbacks(ctx, room, primary, "failed")
				mu.Lock()
				created += len(out)
				mu.Unlock()
			}()
		}
		wg.Wait()
		if created != 1 {
			t.Fatalf("concurrent fallback created = %d, want exactly 1", created)
		}
		if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 2 {
			t.Fatalf("root tasks after concurrent fallback = %d, want 2", got)
		}
	})
}
