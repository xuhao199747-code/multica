package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	chatRoomReminderDefaultTimezone = "Asia/Shanghai"
	chatRoomReminderMaxHorizon      = 180 * 24 * time.Hour
	chatRoomReminderMaxTextRunes    = 500
)

// parseRoomReminderFireAt validates the reminder payload produced by the duty
// route model. FireAt must be an RFC3339 timestamp in the future (within a
// bounded horizon) and the timezone must be a valid IANA name or left empty
// to default to Asia/Shanghai.
func parseRoomReminderFireAt(rem roomRouteReminder) (time.Time, *time.Location, string, error) {
	text := strings.TrimSpace(rem.Text)
	if text == "" || utf8.RuneCountInString(text) > chatRoomReminderMaxTextRunes {
		return time.Time{}, nil, "", fmt.Errorf("reminder text must be 1-%d characters", chatRoomReminderMaxTextRunes)
	}
	tz := strings.TrimSpace(rem.Timezone)
	if tz == "" {
		tz = chatRoomReminderDefaultTimezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, nil, "", fmt.Errorf("invalid reminder timezone %q", tz)
	}
	fireAt, err := time.Parse(time.RFC3339, strings.TrimSpace(rem.FireAt))
	if err != nil {
		return time.Time{}, nil, "", fmt.Errorf("invalid reminder fire_at %q", rem.FireAt)
	}
	now := time.Now()
	if !fireAt.After(now.Add(2 * time.Second)) {
		return time.Time{}, nil, "", errors.New("reminder fire_at must be in the future")
	}
	if fireAt.After(now.Add(chatRoomReminderMaxHorizon)) {
		return time.Time{}, nil, "", errors.New("reminder fire_at is too far in the future")
	}
	return fireAt.UTC(), loc, tz, nil
}

// createRoomReminderFromRoute materializes a one-shot reminder as an existing
// group routine: cron fires once (max_runs=1) at the requested local date/time
// in the selected timezone, posts the routine card and routes the reminder to
// the room. It also posts an immediate confirmation card in the room.
func (h *Handler) createRoomReminderFromRoute(
	ctx context.Context,
	room db.ChatRoom,
	rt db.ChatRoomTask,
	triggerMsg db.ChatRoomMessage,
	rem roomRouteReminder,
) (db.ChatRoomRoutine, time.Time, string, error) {
	fireAtUTC, loc, tz, err := parseRoomReminderFireAt(rem)
	if err != nil {
		return db.ChatRoomRoutine{}, time.Time{}, "", err
	}
	if !triggerMsg.ID.Valid {
		return db.ChatRoomRoutine{}, time.Time{}, "", errors.New("reminder trigger message is missing")
	}
	local := fireAtUTC.In(loc)
	// A 5-field cron expression can only repeat by month/day; verify the next
	// occurrence actually agrees with the requested timestamp before creating
	// a one-shot routine (this also catches the year-boundary edge case).
	cronExpr := fmt.Sprintf("%d %d %d %d *", local.Minute(), local.Hour(), local.Day(), int(local.Month()))
	next, nerr := service.NextOccurrenceAfterUTC(cronExpr, tz, time.Now().UTC())
	if nerr != nil {
		return db.ChatRoomRoutine{}, time.Time{}, "", nerr
	}
	if delta := next.Sub(fireAtUTC); delta < -90*time.Second || delta > 90*time.Second {
		return db.ChatRoomRoutine{}, time.Time{}, "", fmt.Errorf("reminder cron next occurrence %s does not match fire_at %s", next.Format(time.RFC3339), fireAtUTC.Format(time.RFC3339))
	}
	text := strings.TrimSpace(rem.Text)
	name := "提醒：" + truncateRoomRunes(text, 40)
	instruction := "提醒：" + text
	created, err := h.Queries.CreateChatRoomRoutine(ctx, db.CreateChatRoomRoutineParams{
		ID:              dbid.NewV7(),
		WorkspaceID:     room.WorkspaceID,
		RoomID:          room.ID,
		Name:            name,
		Instruction:     instruction,
		ScheduleType:    "cron",
		CronExpression:  pgtype.Text{String: cronExpr, Valid: true},
		IntervalSeconds: pgtype.Int4{},
		Timezone:        tz,
		TargetMode:      "route",
		TargetAgentIDs:  []byte("[]"),
		Status:          "active",
		MaxRuns:         pgtype.Int4{Int32: 1, Valid: true},
		MaxRunsPerDay:   pgtype.Int4{},
		MissedPolicy:    "catch_up",
		NextRunAt:       pgtype.Timestamptz{Time: fireAtUTC, Valid: true},
		CreatedByType:   "agent",
		CreatedByID:     rt.OwnerAgentID,
	})
	if err != nil {
		return db.ChatRoomRoutine{}, time.Time{}, "", fmt.Errorf("create room reminder routine: %w", err)
	}
	h.publishRoutineUpdate(ctx, room)

	// Immediate confirmation card in the room so the user can see the
	// reminder was scheduled (like the private-chat wakeup card).
	if seq, serr := h.Queries.NextChatRoomSequence(ctx, room.ID); serr == nil {
		meta, _ := json.Marshal(map[string]any{
			"source":       "reminder_set",
			"routine_id":   uuidToString(created.ID),
			"routine_name": created.Name,
			"fire_at":      fireAtUTC.Format(time.RFC3339),
		})
		content := fmt.Sprintf("已设置提醒：%s（%s）· %s", local.Format("01-02 15:04"), tz, text)
		if msg, merr := h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID:          dbid.NewV7(),
			RoomID:      room.ID,
			Sequence:    seq,
			SenderType:  "system",
			Content:     content,
			MessageKind: "routine",
			Metadata:    meta,
		}); merr == nil {
			h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
			})
		}
	}
	return created, local, tz, nil
}
