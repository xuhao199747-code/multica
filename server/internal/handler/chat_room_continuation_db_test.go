package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func completeOnlyRoomTaskReply(t *testing.T, runtimeID, reply string) (agentTaskID string) {
	t.Helper()
	claim := claimNextRoomTask(t, runtimeID)
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, reply, "")
	return claim.ID
}

func roomContinuationState(t *testing.T, roomID string) (agentID, source string, at time.Time) {
	t.Helper()
	var agentCol *string
	var atCol *time.Time
	if err := testPool.QueryRow(context.Background(), `
		SELECT last_visible_reply_agent_id::text, last_visible_reply_source, last_visible_reply_at
		FROM chat_room WHERE id = $1`, roomID).Scan(&agentCol, &source, &atCol); err != nil {
		t.Fatalf("read continuation state: %v", err)
	}
	if agentCol != nil {
		agentID = *agentCol
	}
	if atCol != nil {
		at = *atCol
	}
	return agentID, source, at
}

func latestAgentMessageID(t *testing.T, roomID, senderID string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(), `
		SELECT id::text FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'agent' AND sender_id = $2
		ORDER BY sequence DESC LIMIT 1`, roomID, senderID).Scan(&id); err != nil {
		t.Fatalf("find latest agent message: %v", err)
	}
	return id
}

func TestChatRoomDB_ContinuationRoutesToRecentVisibleMemberWithoutRouteRPC(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	runtimeID := handlerTestRuntimeID(t)
	memberID := fx.Members[1]
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "1000")
	fake := withRoomRouteOutput(t, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[fx.Members[2]]))

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 帮我写一段介绍")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("@member tasks = %+v, want %s", tasks, memberID)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "这是我们团队的介绍。")
	agentID, source, at := roomContinuationState(t, fx.RoomID)
	if agentID != memberID || source != roomContinuationSourceMember || time.Since(at) > time.Minute {
		t.Fatalf("continuation state = agent:%s source:%s at:%s, want member_reply for %s", agentID, source, at, memberID)
	}

	// No @, no reply-to, no continue keyword: within the window the recent
	// visible replier is continued directly with zero route RPC calls and no
	// assigning state.
	_, tasks = sendRoomMessage(t, fx.RoomID, "那你觉得下一步应该怎么推进")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("continuation tasks = %+v, want only %s", tasks, memberID)
	}
	if fake.callCount() != 0 {
		t.Fatalf("continuation made %d route RPC calls, want 0", fake.callCount())
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("continuation wrote %d hidden route tasks, want 0", got)
	}
	var meta struct {
		RouteMode   string `json:"route_mode"`
		RouteSource string `json:"route_source"`
	}
	if err := json.Unmarshal([]byte(taskMetadataJSON(t, tasks[0].ID)), &meta); err != nil ||
		meta.RouteMode != "continue" || meta.RouteSource != "explicit_rule" {
		t.Fatalf("continuation task metadata = %s, want continue/explicit_rule", taskMetadataJSON(t, tasks[0].ID))
	}
}

func TestChatRoomDB_ContinuationSwitchesAfterExplicitAtAndReply(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	runtimeID := handlerTestRuntimeID(t)
	m1, m2 := fx.Members[1], fx.Members[2]
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "1000")
	fake := withRoomRouteOutput(t, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m1]))

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[m1]+" 你先说说")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("setup @m1 tasks = %+v", tasks)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m1 第一版想法")
	m1MsgID := latestAgentMessageID(t, fx.RoomID, m1)

	// @ other member switches the target immediately and, after their visible
	// reply, continuation follows the new member.
	_, tasks = sendRoomMessage(t, fx.RoomID, "@"+fx.Names[m2]+" 你也来看看")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
		t.Fatalf("@m2 tasks = %+v, want %s", tasks, m2)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m2 的补充意见")
	_, tasks = sendRoomMessage(t, fx.RoomID, "那最后怎么定")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
		t.Fatalf("continuation after @m2 tasks = %+v, want %s", tasks, m2)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m2 给出了最终建议")

	// Reply-to another member's message dispatches that member immediately;
	// their visible reply then becomes the continuation target.
	_, tasks = sendRoomMessageWithReply(t, fx.RoomID, "再补充一下刚才的方案", m1MsgID)
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("reply-to m1 tasks = %+v, want %s", tasks, m1)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m1 补充了刚才的方案")
	_, tasks = sendRoomMessage(t, fx.RoomID, "后来还有别的建议吗")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("continuation after reply switch = %+v, want %s", tasks, m1)
	}
	if fake.callCount() != 0 {
		t.Fatalf("explicit switches/continuation made %d route RPC calls, want 0", fake.callCount())
	}
}

func TestChatRoomDB_ContinuationExpiryOfflineAndFallbackReturnToRouteLayer(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)

	t.Run("window_expired", func(t *testing.T) {
		fx, _, _ := setupDutyRouteRoom(t)
		m1, m2 := fx.Members[1], fx.Members[2]
		t.Setenv(chatRoomRouteCoalesceEnv, "0")
		t.Setenv(chatRoomRouteBudgetEnv, "1000")
		fake := withRoomRouteOutput(t, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m2]))
		_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[m1]+" 先说一句")
		if len(tasks) != 1 {
			t.Fatalf("setup tasks = %+v", tasks)
		}
		completeOnlyRoomTaskReply(t, runtimeID, "m1 的回复")
		if _, err := testPool.Exec(ctx, `UPDATE chat_room SET last_visible_reply_at = now() - interval '11 minutes' WHERE id = $1`, fx.RoomID); err != nil {
			t.Fatalf("expire continuation: %v", err)
		}
		_, tasks = sendRoomMessage(t, fx.RoomID, "接下来这个方向怎么看")
		if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
			t.Fatalf("expired continuation tasks = %+v, want routed to %s", tasks, m2)
		}
		if fake.callCount() != 1 {
			t.Fatalf("expired continuation route RPC calls = %d, want 1", fake.callCount())
		}
	})

	t.Run("member_offline", func(t *testing.T) {
		fx, _, _ := setupDutyRouteRoom(t)
		m1, m2 := fx.Members[1], fx.Members[2]
		t.Setenv(chatRoomRouteCoalesceEnv, "0")
		t.Setenv(chatRoomRouteBudgetEnv, "1000")
		fake := withRoomRouteOutput(t, fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m2]))
		_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[m1]+" 先说一句")
		if len(tasks) != 1 {
			t.Fatalf("setup tasks = %+v", tasks)
		}
		completeOnlyRoomTaskReply(t, runtimeID, "m1 的回复")
		var memberRuntimeID string
		if err := testPool.QueryRow(ctx, `SELECT runtime_id::text FROM agent WHERE id = $1`, m1).Scan(&memberRuntimeID); err != nil {
			t.Fatalf("load member runtime: %v", err)
		}
		if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, memberRuntimeID); err != nil {
			t.Fatalf("offline member runtime: %v", err)
		}
		t.Cleanup(func() {
			_, _ = testPool.Exec(context.Background(), `UPDATE agent_runtime SET status = 'online' WHERE id = $1`, memberRuntimeID)
		})
		_, tasks = sendRoomMessage(t, fx.RoomID, "继续推进这个方案怎么样")
		// Contains 继续 so it is treated as continue intent: the original owner
		// m1 is offline, so continuation must not select them...
		if len(tasks) == 1 && tasks[0].OwnerAgentID == m1 {
			t.Fatalf("offline member was still continued: %+v", tasks)
		}
		// ...regardless of whether the path was continue intent or plain
		// continuation, it went back through the route layer.
		if fake.callCount() != 1 {
			t.Fatalf("offline continuation route RPC calls = %d, want 1", fake.callCount())
		}
		if tasks[0].OwnerAgentID != m2 {
			t.Fatalf("offline continuation routed tasks = %+v, want %s", tasks, m2)
		}
	})

	t.Run("leader_fallback_does_not_establish_continuation", func(t *testing.T) {
		fx, _, _ := setupDutyRouteRoom(t)
		m2 := fx.Members[2]
		t.Setenv(chatRoomRouteCoalesceEnv, "0")
		t.Setenv(chatRoomRouteBudgetEnv, "1000")
		calls := 0
		fake := withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
			calls++
			out := "not json"
			if calls > 1 {
				out = fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m2])
			}
			return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: out}, nil
		})
		_, tasks := sendRoomMessage(t, fx.RoomID, "这个新话题你怎么看")
		if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
			t.Fatalf("fallback tasks = %+v, want leader %s", tasks, fx.LeadID)
		}
		completeOnlyRoomTaskReply(t, runtimeID, "我是队长，先接一句")
		agentID, source, _ := roomContinuationState(t, fx.RoomID)
		if agentID != fx.LeadID || source != roomContinuationSourceFallback {
			t.Fatalf("fallback continuation state = agent:%s source:%s, want leader_fallback", agentID, source)
		}
		// Next unmentioned message must go back to the route layer, not continue
		// the leader fallback.
		_, tasks = sendRoomMessage(t, fx.RoomID, "那另一个问题怎么看")
		if fake.callCount() != 2 {
			t.Fatalf("post-fallback route RPC calls = %d, want 2", fake.callCount())
		}
		if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
			t.Fatalf("post-fallback routed tasks = %+v, want %s", tasks, m2)
		}
	})
}

func TestChatRoomDB_ContinueIntentSkipsLeaderFallbackOwners(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	m1 := fx.Members[1]
	runtimeID := handlerTestRuntimeID(t)
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "1000")
	calls := 0
	withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		calls++
		out := "not json"
		if calls > 1 {
			out = fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m1])
		}
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: out}, nil
	})

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[m1]+" 先做这个")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("setup tasks = %+v", tasks)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m1 完成了第一版")
	// Age the recent-replier pointer out of the window so the next message
	// must go to the route layer and produce a leader fallback reply.
	if _, err := testPool.Exec(context.Background(), `UPDATE chat_room SET last_visible_reply_at = now() - interval '11 minutes' WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("age continuation: %v", err)
	}

	// A newer leader fallback reply must never become the "continue" owner.
	_, tasks = sendRoomMessage(t, fx.RoomID, "这个新问题谁来处理")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("fallback tasks = %+v, want leader", tasks)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "队长先兜底回答")
	// Force the continuation timestamp out of the window so "继续" can only
	// exercise the task-owner path, not the recent-visible-replier path.
	if _, err := testPool.Exec(context.Background(), `UPDATE chat_room SET last_visible_reply_at = now() - interval '11 minutes' WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("age continuation: %v", err)
	}
	_, tasks = sendRoomMessage(t, fx.RoomID, "继续")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("continue intent tasks = %+v, want earlier valid owner %s", tasks, m1)
	}
	if calls != 1 {
		t.Fatalf("continue intent used route RPC %d times, want 0 for valid owner (total calls %d)", calls-1, calls)
	}
}

func TestChatRoomDB_ContinueIntentWithoutValidOwnerReturnsToRouteLayer(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	m1 := fx.Members[1]
	runtimeID := handlerTestRuntimeID(t)
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "1000")
	calls := 0
	withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		calls++
		out := "not json"
		if calls > 1 {
			out = fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m1])
		}
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID, Output: out}, nil
	})
	_, tasks := sendRoomMessage(t, fx.RoomID, "这个新问题你怎么看")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != fx.LeadID {
		t.Fatalf("fallback tasks = %+v, want leader", tasks)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "队长兜底")
	if strings.TrimSpace(taskMetadataJSON(t, tasks[0].ID)) == "" {
		t.Fatal("missing fallback metadata")
	}
	_, tasks = sendRoomMessage(t, fx.RoomID, "继续")
	if calls != 2 {
		t.Fatalf("continue without valid owner route RPC calls = %d, want 1 new call (total 2)", calls)
	}
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("continue without owner tasks = %+v, want routed to %s", tasks, m1)
	}
}

// TestChatRoomDB_NoAtContinuationLatencyAndNoHiddenTasks collects local
// evidence for DAWE-99: rule-layer @/continuation sends stay synchronous with
// no route round trip, a new topic waits once for the lightweight runtime
// route, explicit @ switches the target immediately, and none of the paths
// write hidden route tasks or duty-agent queue rows.
func TestChatRoomDB_NoAtContinuationLatencyAndNoHiddenTasks(t *testing.T) {
	requireDB(t)
	fx, dutyAgentID, _ := setupDutyRouteRoom(t)
	runtimeID := handlerTestRuntimeID(t)
	m1, m2 := fx.Members[1], fx.Members[2]
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "1000")
	fake := withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		time.Sleep(50 * time.Millisecond)
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID,
			Output: fmt.Sprintf(`{"action":"reply","agents":[%q]}`, fx.Names[m2])}, nil
	})

	measure := func(content string) (time.Duration, []ChatRoomTaskResponse) {
		start := time.Now()
		_, tasks := sendRoomMessage(t, fx.RoomID, content)
		return time.Since(start), tasks
	}

	ruleLatency, tasks := measure("@" + fx.Names[m1] + " 先看一下这个")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("rule @m1 tasks = %+v", tasks)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m1 看了，给出了第一版意见")

	continueLatency, tasks := measure("那你展开说说具体思路")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m1 {
		t.Fatalf("continuation tasks = %+v, want %s", tasks, m1)
	}
	if fake.callCount() != 0 {
		t.Fatalf("continuation triggered %d route calls, want 0", fake.callCount())
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m1 展开了具体思路")

	// Expire continuation so the next message is a new topic that needs the
	// lightweight model route.
	if _, err := testPool.Exec(context.Background(), `UPDATE chat_room SET last_visible_reply_at = now() - interval '11 minutes' WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("expire continuation: %v", err)
	}
	routeLatency, tasks := measure("换个新话题：这个合作方案还需要谁来补位")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
		t.Fatalf("new-topic route tasks = %+v, want %s", tasks, m2)
	}
	if fake.callCount() != 1 {
		t.Fatalf("new-topic route calls = %d, want 1", fake.callCount())
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m2 接了这个新话题")

	switchLatency, tasks := measure("@" + fx.Names[m2] + " 直接换你来讲")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
		t.Fatalf("@ switch tasks = %+v", tasks)
	}
	completeOnlyRoomTaskReply(t, runtimeID, "m2 直接接话了")
	followLatency, tasks := measure("继续说说你刚才的思路")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != m2 {
		t.Fatalf("post-switch continuation tasks = %+v, want %s", tasks, m2)
	}
	if fake.callCount() != 1 {
		t.Fatalf("post-switch continuation added route calls: %d, want 1 total", fake.callCount())
	}

	t.Logf("latencies(ms): @rule=%.1f continuation=%.1f model_route=%.1f @switch=%.1f followup_continue=%.1f",
		float64(ruleLatency.Microseconds())/1000, float64(continueLatency.Microseconds())/1000,
		float64(routeLatency.Microseconds())/1000, float64(switchLatency.Microseconds())/1000,
		float64(followLatency.Microseconds())/1000)
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("hidden route tasks = %d, want 0", got)
	}
	if got := roomTaskCountByRow(t, `SELECT count(*) FROM agent_task_queue WHERE context->>'chat_room_id' = $1 AND agent_id = $2`, fx.RoomID, dutyAgentID); got != 0 {
		t.Fatalf("duty agent queue rows = %d, want 0", got)
	}
}

func roomMessagesLastMemberMessageID(t *testing.T, roomID string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(), `
		SELECT id::text FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'member'
		ORDER BY sequence DESC LIMIT 1`, roomID).Scan(&id); err != nil {
		t.Fatalf("load latest member message: %v", err)
	}
	return id
}

func TestChatRoomDB_SendReturnsImmediatelyWhileRoutingRunsAsync(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	memberID := fx.Members[1]
	memberName := fx.Names[memberID]
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "3000")

	sendRaw := func(content string) (time.Duration, int, string) {
		start := time.Now()
		w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/messages",
			map[string]any{"content": content}, map[string]string{"roomId": fx.RoomID})
		elapsed := time.Since(start)
		var resp struct {
			Message ChatRoomMessageResponse `json:"message"`
			Tasks   []ChatRoomTaskResponse  `json:"tasks"`
			Routing bool                    `json:"routing"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if len(resp.Tasks) != 0 || resp.Routing {
			t.Fatalf("send response must be immediate with no routing outcome, got tasks=%+v routing=%v", resp.Tasks, resp.Routing)
		}
		return elapsed, w.Code, resp.Message.ID
	}

	// Rule-direct @ send: HTTP response returns before async dispatch completes.
	ruleSendLatency, code, firstMsgID := sendRaw("@" + fx.Names[memberID] + " 请看一下")
	if code != http.StatusCreated || firstMsgID == "" {
		t.Fatalf("rule send code=%d msg=%s", code, firstMsgID)
	}
	if ruleSendLatency > 500*time.Millisecond {
		t.Fatalf("rule send HTTP latency = %s, want millisecond-level response", ruleSendLatency)
	}
	waitRoomRoutingForTest(t, fx.RoomID)
	if tasks := routedRootTasksForTrigger(t, fx.RoomID, firstMsgID); len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("async rule dispatch tasks = %+v, want %s", tasks, memberID)
	}

	// Model route: the send response must still be immediate even while the
	// runtime RPC is blocked for a long time.
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	withRoomRouteCaller(t, func(_ context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		once.Do(func() { close(started) })
		<-release
		return protocol.ChatRoomRouteResponsePayload{RequestID: req.RequestID, RuntimeID: runtimeID,
			Output: fmt.Sprintf(`{"action":"reply","agents":[%q]}`, memberName)}, nil
	})
	modelSendLatency, code, modelMsgID := sendRaw("这个新话题你怎么看")
	if code != http.StatusCreated || modelMsgID == "" {
		t.Fatalf("model route send code=%d msg=%s", code, modelMsgID)
	}
	if modelSendLatency > 500*time.Millisecond {
		t.Fatalf("model route send HTTP latency = %s, want immediate response independent of runtime RPC", modelSendLatency)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("async route RPC did not start after send returned")
	}
	if detail := getChatRoomDetail(t, fx.RoomID); !detail.Routing {
		t.Fatal("room did not expose assigning state while async runtime route waits")
	}
	close(release)
	waitRoomRoutingForTest(t, fx.RoomID)
	if detail := getChatRoomDetail(t, fx.RoomID); detail.Routing || detail.ActiveTasks == 0 {
		t.Fatalf("room after async route = routing:%v active_tasks:%d, want routing:false with task", detail.Routing, detail.ActiveTasks)
	}
	if tasks := routedRootTasksForTrigger(t, fx.RoomID, modelMsgID); len(tasks) != 1 || tasks[0].OwnerAgentID != memberID {
		t.Fatalf("async model dispatch tasks = %+v, want %s", tasks, memberID)
	}
	t.Logf("send HTTP latencies(ms): rule=%.1f model_while_rpc_blocked=%.1f", float64(ruleSendLatency.Microseconds())/1000, float64(modelSendLatency.Microseconds())/1000)
}

func TestChatRoomDB_SendStaysMillisecondFastOnRouteTimeout(t *testing.T) {
	requireDB(t)
	fx, _, _ := setupDutyRouteRoom(t)
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomRouteBudgetEnv, "120")
	withRoomRouteCaller(t, func(callCtx context.Context, _ string, _ protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error) {
		<-callCtx.Done()
		return protocol.ChatRoomRouteResponsePayload{}, callCtx.Err()
	})
	start := time.Now()
	w := callChatRoomHandler(t, testHandler.SendChatRoomMessage, http.MethodPost, "/api/chat/rooms/"+fx.RoomID+"/messages",
		map[string]any{"content": "这个新话题需要模型判断"}, map[string]string{"roomId": fx.RoomID})
	sendElapsed := time.Since(start)
	if w.Code != http.StatusCreated {
		t.Fatalf("send during route timeout = %d: %s", w.Code, w.Body.String())
	}
	if sendElapsed > 300*time.Millisecond {
		t.Fatalf("send latency during route timeout = %s, want millisecond-level independent of routing", sendElapsed)
	}
	// Only the reply side waits for the timeout and falls back to the leader.
	waitRoomRoutingForTest(t, fx.RoomID)
	if listed := findListedRoom(t, listChatRoomsViaHandler(t), fx.RoomID); listed.Routing || listed.ActiveTasks != 1 {
		t.Fatalf("room after route timeout = routing:%v active_tasks:%d, want routing:false active_tasks:1", listed.Routing, listed.ActiveTasks)
	}
	var owner string
	if err := testPool.QueryRow(context.Background(), `
		SELECT owner_agent_id::text FROM chat_room_task
		WHERE room_id = $1 AND kind = 'root' ORDER BY created_at DESC LIMIT 1`, fx.RoomID).Scan(&owner); err != nil {
		t.Fatalf("load fallback task: %v", err)
	}
	if owner != fx.LeadID {
		t.Fatalf("timeout fallback owner = %s, want leader %s", owner, fx.LeadID)
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoute); got != 0 {
		t.Fatalf("timeout route wrote %d hidden route tasks, want 0", got)
	}
	t.Logf("send HTTP latency during 120ms route timeout: %.1fms", float64(sendElapsed.Microseconds())/1000)
}
