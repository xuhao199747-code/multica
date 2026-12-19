package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestChatRoomDB_DutyModelReminderCreatesOneShotRoutine(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	fireAt := time.Now().In(loc).Add(10 * time.Minute).Truncate(time.Second)
	payload, _ := json.Marshal(map[string]any{
		"action": "remind",
		"agents": []string{},
		"reminder": map[string]any{
			"text":     "喝水",
			"fire_at":  fireAt.Format(time.RFC3339),
			"timezone": "Asia/Shanghai",
		},
	})

	_, tasks := sendRoomMessage(t, fx.RoomID, "十分钟后提醒我喝水")
	if len(tasks) != 0 {
		t.Fatalf("reminder message created visible tasks before routing: %+v", tasks)
	}
	_ = roomTaskByKind(t, fx.RoomID, "route")
	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != "route" {
		t.Fatalf("duty claim = %+v, want route", claim)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, string(payload), "")

	var name, instruction, scheduleType, cronExpr, timezone, status, targetMode, missed string
	var maxRuns int32
	var nextRun time.Time
	if err := testPool.QueryRow(ctx, `
		SELECT name, instruction, schedule_type, cron_expression, timezone, status,
		       target_mode, missed_policy, max_runs, next_run_at
		FROM chat_room_routine WHERE room_id = $1`, fx.RoomID,
	).Scan(&name, &instruction, &scheduleType, &cronExpr, &timezone, &status,
		&targetMode, &missed, &maxRuns, &nextRun); err != nil {
		t.Fatalf("reminder routine missing: %v", err)
	}
	if !strings.HasPrefix(name, "提醒：") || !strings.Contains(instruction, "喝水") ||
		scheduleType != "cron" || timezone != "Asia/Shanghai" || status != "active" ||
		targetMode != "route" || missed != "catch_up" || maxRuns != 1 {
		t.Fatalf("unexpected reminder routine: name=%q instruction=%q type=%s cron=%s tz=%s status=%s target=%s missed=%s max=%d",
			name, instruction, scheduleType, cronExpr, timezone, status, targetMode, missed, maxRuns)
	}
	if delta := nextRun.Sub(fireAt.UTC()); delta < -time.Minute || delta > time.Minute {
		t.Fatalf("reminder next_run_at = %s, want near %s", nextRun, fireAt)
	}

	var cardCount int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND message_kind = 'routine'
		  AND metadata->>'source' = 'reminder_set'`, fx.RoomID).Scan(&cardCount); err != nil {
		t.Fatalf("count reminder confirmation card: %v", err)
	}
	if cardCount != 1 {
		t.Fatalf("reminder confirmation cards = %d, want 1", cardCount)
	}
}
