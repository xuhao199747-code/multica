package handler

import (
	"context"
	"encoding/json"
	"testing"
)

func TestChatRoomDB_Dawe118_DeliveryRepliesDoNotPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "error already fixed and ask user to look",
			reply: "报错已经修复了，你看一下。",
		},
		{
			name:  "timeout issue already fixed and ask user to look",
			reply: "超时问题已经修复了，你看一下。",
		},
		{
			name:  "exception already handled and ask user for help to look",
			reply: "这个异常已经处理了，你帮忙看一下。",
		},
		{
			name:  "failure recovered and ask user to look",
			reply: "失败已恢复，你看一下。",
		},
		{
			name:  "just ran and ask user to look",
			reply: "刚跑完，你看一下。",
		},
		{
			name:  "just released and ask user to look",
			reply: "刚发布完，你看一下。",
		},
		{
			name:  "just ran unit tests and ask user to look",
			reply: "刚跑完单测，你看一下。",
		},
		{
			name:  "just tested and ask user to look",
			reply: "刚测完，你看一下。",
		},
		{
			name:  "just verified and ask user to look",
			reply: "刚验证完，你看一下。",
		},
		{
			name:  "first person let me handle it",
			reply: "让我来处理吧。",
		},
		{
			name:  "statement you solve this issue quickly",
			reply: "你解决这个问题很快，已经好了。",
		},
		{
			name:  "statement you solved this error timely",
			reply: "你解决这个报错很及时。",
		},
		{
			name:  "statement you solved it timely and done",
			reply: "你解决得很及时，已经好了。",
		},
		{
			name:  "temporal clause let backend solve then recovered",
			reply: "让后端解决这个问题后，系统恢复了。",
		},
		{
			name:  "temporal clause let backend solve a bit then recovered",
			reply: "让后端解决一下这个问题后，系统恢复了。",
		},
		{
			name:  "statement you took over this issue smoothly",
			reply: "你接手这个问题很顺利",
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

func TestChatRoomDB_Dawe118_StrongHelpRequestPromotesStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "mixed reply completed then strong takeover",
			reply: "这个报错我已经修复了但另一个又出来了，你来接手吧",
		},
		{
			name:  "explicit polite takeover",
			reply: "麻烦你接手一下",
		},
		{
			name:  "explicit help solve",
			reply: "请帮忙解决一下这个问题",
		},
		{
			name:  "third party solve",
			reply: "让后端来解决这个问题",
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
