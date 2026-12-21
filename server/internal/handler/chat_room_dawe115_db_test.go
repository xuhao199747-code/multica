package handler

import (
	"context"
	"testing"
)

func TestChatRoomDB_Dawe115_NormalCompletionStatementsDoNotPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "declarative report with let-help-checked-completed",
			reply: "让后端帮忙查了一下，已经修复。",
		},
		{
			name:  "declarative report with let-help-looked-completed",
			reply: "让后端帮忙看了一下，已经修复。",
		},
		{
			name:  "declarative report with ask-rd-confirm-completed",
			reply: "叫研发帮忙确认了一下，已经解决。",
		},
		{
			name:  "declarative report with find-colleague-look-completed",
			reply: "找同事帮忙看了一下，已解决。",
		},
		{
			name:  "declarative report with help-handled-completed",
			reply: "帮忙处理好了这个问题。",
		},
		{
			name:  "declarative report with help-me-handled-completed",
			reply: "帮我处理好了这个报错。",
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
