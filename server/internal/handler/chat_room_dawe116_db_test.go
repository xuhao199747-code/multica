package handler

import (
	"context"
	"testing"
)

func TestChatRoomDB_Dawe116_AcceptanceRepliesDoNotPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "completion asking user to check result",
			reply: "改好了，你看一下效果。",
		},
		{
			name:  "completion asking user to confirm",
			reply: "已处理完，你帮忙确认一下。",
		},
		{
			name:  "completion report about looking at logs",
			reply: "帮忙看下日志发现是超时，已经修复。",
		},
		{
			name:  "statement about fast handling",
			reply: "你处理这个问题很快，已经好了。",
		},
		{
			name:  "statement about recovery after handling",
			reply: "你处理完这个问题后已恢复正常。",
		},
		{
			name:  "appreciation for help",
			reply: "你帮忙不少，辛苦。",
		},
		{
			name:  "completion asking user to check effect after done",
			reply: "可以了，你帮忙看看效果。",
		},
		{
			name:  "completion no-problem asking user to check effect",
			reply: "没问题了，你帮忙看看效果。",
		},
		{
			name:  "fixed then ask to look",
			reply: "改好了，你看一下。",
		},
		{
			name:  "repaired then ask for help to look",
			reply: "修好了，你帮忙看一下。",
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
