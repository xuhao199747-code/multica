package handler

import (
	"context"
	"encoding/json"
	"testing"
)

func TestChatRoomDB_Dawe117_DeliveryRepliesDoNotPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "deployed and ask user to look",
			reply: "已重启，你看一下。",
		},
		{
			name:  "restarted and ask user to look",
			reply: "重启了一下，你看一下。",
		},
		{
			name:  "rerun and ask user to look",
			reply: "重新跑了一遍，你看一下。",
		},
		{
			name:  "adjusted and ask user for help to look",
			reply: "调了一下，你帮忙看一下。",
		},
		{
			name:  "log checked and ask user for help to look",
			reply: "日志看过了，你帮忙看一下。",
		},
		{
			name:  "tried without problem and ask user to look",
			reply: "试了一下没问题，你看一下。",
		},
		{
			name:  "all checked and ask user to look",
			reply: "都检查过了，你看一下。",
		},
		{
			name:  "deployed and ask user to look",
			reply: "已部署，你看一下。",
		},
		{
			name:  "build passed and ask user for help to look",
			reply: "构建通过了，你帮忙看一下。",
		},
	}

	for _, tc := range replies {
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
			completeRoomAgentTask(t, claim.ID, tc.reply, "")

			roots := dawe108RootTasksByTrigger(t, fx.RoomID, msg.ID)
			if len(roots) != 1 {
				t.Fatalf("root tasks after normal completion = %d, want 1", len(roots))
			}
			for _, root := range roots {
				var meta struct {
					TriggerReason string `json:"fallback_trigger_reason"`
				}
				if err := json.Unmarshal(root.Metadata, &meta); err == nil && meta.TriggerReason == "help" {
					t.Fatalf("unexpected fallback promotion reason=help for reply %q", tc.reply)
				}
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

func TestChatRoomDB_Dawe117_MixedRepliesPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "fixed this error but another appeared take over",
			reply: "这个报错我已经修复了但另一个又出来了，你来接手吧",
		},
		{
			// DAWE-118 口径调整：弱动作改为强移交指令，保留混合回复提升断言。
			name:  "tests passed but worried before release ask to take over",
			reply: "测试已经通过了，但上线前还是有点担心，麻烦你接手一下",
		},
	}

	for _, tc := range replies {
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
			completeRoomAgentTask(t, claim.ID, tc.reply, "")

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
	}
}
