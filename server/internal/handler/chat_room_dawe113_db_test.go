package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestChatRoomDB_Dawe113_NormalCompletionRepliesDoNotPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	cases := []struct {
		name  string
		reply func(fx chatRoomTestFixture) string
	}{
		{
			name: "mentions taking over and frozen cache",
			reply: func(fx chatRoomTestFixture) string {
				return "已经改好了：这个任务我接手后定位到缓存卡住了，现已修复并恢复正常。"
			},
		},
		{
			name: "negated unsolvable phrase",
			reply: func(fx chatRoomTestFixture) string {
				return "没有解决不了的问题，已经全部修复并验证通过。"
			},
		},
		{
			name: "plain-text standby name without mention",
			reply: func(fx chatRoomTestFixture) string {
				return "已完成修改并验证通过，结果已同步给 " + fx.Names[fx.Members[2]] + " 知悉。"
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
			completeRoomAgentTask(t, claim.ID, tc.reply(fx), "")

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
}

func TestChatRoomDB_Dawe113_NullPrimaryTaskStandbyCancelledOnCompletion(t *testing.T) {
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
	if _, err := testPool.Exec(ctx, `
		UPDATE chat_room_task_fallback SET primary_room_task_id = NULL
		WHERE room_id = $1 AND trigger_message_id = $2`, fx.RoomID, msg.ID); err != nil {
		t.Fatalf("clear primary_room_task_id: %v", err)
	}
	var nullCount int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM chat_room_task_fallback
		WHERE room_id = $1 AND trigger_message_id = $2 AND primary_room_task_id IS NULL`,
		fx.RoomID, msg.ID).Scan(&nullCount); err != nil || nullCount != 1 {
		t.Fatalf("null primary fallback rows = %d (err=%v), want 1", nullCount, err)
	}

	claim := claimNextRoomTask(t, runtimeID)
	if claim.ID != tasks[0].AgentTaskID {
		t.Fatalf("claimed task = %s, want primary %s", claim.ID, tasks[0].AgentTaskID)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "已经改好了。", "")

	if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 1 {
		t.Fatalf("root tasks after normal completion = %d, want 1", got)
	}
	var state string
	if err := testPool.QueryRow(ctx, `
		SELECT state FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2`,
		fx.RoomID, msg.ID).Scan(&state); err != nil || state != "cancelled" {
		t.Fatalf("standby state with null primary_room_task_id = %q (err=%v), want cancelled", state, err)
	}
}

func TestChatRoomDB_Dawe113_PrimaryOfflineHandoverNoticeAndMetadata(t *testing.T) {
	t.Run("primary offline fallback online", func(t *testing.T) {
		requireDB(t)
		ctx := context.Background()
		runtimeID := handlerTestRuntimeID(t)
		setTestRuntimeMetadata(t, runtimeID, dawe100RoomReplyLaneMetadata)
		fx := newChatRoomTestFixture(t, "", 2)
		a1, a2 := fx.Members[1], fx.Members[2]

		var fallbackRuntimeID string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_runtime (
				workspace_id, daemon_id, name, runtime_mode, provider, status,
				device_info, metadata, owner_id, last_seen_at
			) VALUES ($1, NULL, $2, 'cloud', $3, 'online', $4, $5::jsonb, $6, now())
			RETURNING id
		`, testWorkspaceID, "Dawe113 Fallback Runtime", "handler_test_runtime", "Dawe113 fallback runtime",
			dawe100RoomReplyLaneMetadata, testUserID).Scan(&fallbackRuntimeID); err != nil {
			t.Fatalf("create fallback runtime: %v", err)
		}
		if _, err := testPool.Exec(ctx, `UPDATE agent SET runtime_id = $1 WHERE id = $2`, fallbackRuntimeID, a2); err != nil {
			t.Fatalf("bind fallback runtime: %v", err)
		}
		t.Cleanup(func() {
			_, _ = testPool.Exec(context.Background(), `UPDATE agent SET runtime_id = $1 WHERE id = $2`, runtimeID, a2)
			_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_runtime WHERE id = $1`, fallbackRuntimeID)
		})
		setTestRuntimeStatus(t, runtimeID, "offline")

		msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
		if len(tasks) != 1 || tasks[0].OwnerAgentID != a2 {
			t.Fatalf("offline primary handover tasks = %+v, want only fallback %s (%s)", tasks, a2, fx.Names[a2])
		}
		if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 1 {
			t.Fatalf("root tasks after offline handover = %d, want 1", got)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(taskMetadataJSON(t, tasks[0].ID)), &meta); err != nil {
			t.Fatalf("decode handover metadata: %v", err)
		}
		if meta["route_mode"] != "mention_fallback" {
			t.Fatalf("handover route_mode = %v, want mention_fallback", meta["route_mode"])
		}
		if meta["fallback_trigger_reason"] != "primary_dispatch_failed" {
			t.Fatalf("handover fallback_trigger_reason = %v, want primary_dispatch_failed", meta["fallback_trigger_reason"])
		}
		if meta["fallback_from_agent_id"] != a1 || meta["fallback_from_agent_name"] != fx.Names[a1] {
			t.Fatalf("handover fallback_from = %v/%v, want %s/%s",
				meta["fallback_from_agent_id"], meta["fallback_from_agent_name"], a1, fx.Names[a1])
		}
		if _, ok := meta["fallback_from_task_id"]; !ok {
			t.Fatalf("handover metadata missing fallback_from_task_id: %+v", meta)
		}

		var handoverNotice string
		for _, m := range roomMessages(t, fx.RoomID) {
			if m.SenderType == "system" && strings.Contains(m.Content, "离线") && strings.Contains(m.Content, "备选") &&
				strings.Contains(m.Content, "接手") {
				handoverNotice = m.Content
			}
		}
		if handoverNotice == "" {
			t.Fatalf("missing primary-offline/fallback-handover system notice; messages=%+v", roomMessages(t, fx.RoomID))
		}
		if !strings.Contains(handoverNotice, fx.Names[a1]) || !strings.Contains(handoverNotice, fx.Names[a2]) {
			t.Fatalf("handover notice %q missing primary/fallback names", handoverNotice)
		}
	})

	t.Run("both primary and fallback offline", func(t *testing.T) {
		requireDB(t)
		runtimeID := handlerTestRuntimeID(t)
		setTestRuntimeMetadata(t, runtimeID, dawe100RoomReplyLaneMetadata)
		setTestRuntimeStatus(t, runtimeID, "offline")
		fx := newChatRoomTestFixture(t, "", 2)
		a1, a2 := fx.Members[1], fx.Members[2]

		msg, tasks := sendRoomMessage(t, fx.RoomID, dawe108ConditionalMessage(fx.Names[a1], fx.Names[a2]))
		if len(tasks) != 0 {
			t.Fatalf("both-offline tasks = %+v, want none", tasks)
		}
		if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 0 {
			t.Fatalf("both-offline root tasks = %d, want 0", got)
		}
		var failureNotice string
		for _, m := range roomMessages(t, fx.RoomID) {
			if m.SenderType == "system" && strings.Contains(m.Content, "没能交给") {
				failureNotice = m.Content
			}
		}
		if failureNotice == "" {
			t.Fatalf("missing dispatch failure notice; messages=%+v", roomMessages(t, fx.RoomID))
		}
		if !strings.Contains(failureNotice, fx.Names[a1]) || !strings.Contains(failureNotice, fx.Names[a2]) {
			t.Fatalf("both-offline notice %q lost primary or fallback name", failureNotice)
		}
		if strings.Count(failureNotice, "离线") < 2 {
			t.Fatalf("both-offline notice %q missing offline reasons", failureNotice)
		}
	})
}

func TestChatRoomDB_Dawe113_SameAgentLateDuplicateIsNotStandby(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 2)
	a1 := fx.Members[1]

	msg, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 帮我处理")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("setup single-@ tasks = %+v, want only %s", tasks, a1)
	}
	members, err := testHandler.Queries.ListChatRoomMembers(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	infos := testHandler.availableRoomMemberInfos(ctx, members)
	target, ok := roomMemberInfoByID(infos, parseUUID(a1))
	if !ok {
		t.Fatal("missing primary member info")
	}
	dbMsg, err := testHandler.Queries.GetChatRoomMessage(ctx, parseUUID(msg.ID))
	if err != nil {
		t.Fatalf("load trigger message: %v", err)
	}
	if created := testHandler.dispatchRoomMessageTargets(ctx, mustGetRoom(t, fx.RoomID), dbMsg,
		parseUUID(testUserID), []roomMemberInfo{target}, "mention", false); len(created) != 0 {
		t.Fatalf("late duplicate dispatch created %+v, want none", created)
	}
	if got := roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_task_fallback WHERE room_id = $1 AND trigger_message_id = $2`,
		fx.RoomID, msg.ID); got != 0 {
		t.Fatalf("same-agent late duplicate recorded %d standby rows, want 0", got)
	}
	if got := len(dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)); got != 1 {
		t.Fatalf("root tasks after same-agent late duplicate = %d, want 1", got)
	}
}
