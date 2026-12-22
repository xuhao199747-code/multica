package handler

import (
	"context"
	"testing"
)

func TestChatRoomDB_Dawe114_NormalCompletionStatementsDoNotPromoteStandby(t *testing.T) {
	requireDB(t)
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)

	replies := []struct {
		name  string
		reply string
	}{
		{
			name:  "resolved issue with negated need for help",
			reply: "卡住的问题已经解决，不需要你帮忙。",
		},
		{
			name:  "relative clause describing fixed cache issue",
			reply: "帮我改的那个缓存问题已经修复并验证通过。",
		},
		{
			name:  "declarative mid-sentence handoff to backend",
			reply: "我让后端接手后定位到问题，已修复并验证通过。",
		},
		{
			name:  "declarative statement about problems before takeover",
			reply: "你接手前留下的问题都已修复，验证通过。",
		},
		{
			name:  "gratitude for help already given",
			reply: "这次是你帮忙排查的，谢谢。",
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
