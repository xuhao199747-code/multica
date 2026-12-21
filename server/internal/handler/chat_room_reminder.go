package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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

// createRoomReminderFromRoute materializes a duty-route "remind" action through
// the unified ChatWakeupService: one scope='room' row in chat_wakeup, plus the
// confirmation card (source=reminder_set) emitted by the service. No group
// routine is created anymore; the old "提醒：" routine path is migration-only.
func (h *Handler) createRoomReminderFromRoute(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requester pgtype.UUID,
	rem roomRouteReminder,
) (db.ChatWakeup, time.Time, string, error) {
	fireAtUTC, loc, tz, err := parseRoomReminderFireAt(rem)
	if err != nil {
		return db.ChatWakeup{}, time.Time{}, "", err
	}
	if !triggerMsg.ID.Valid {
		return db.ChatWakeup{}, time.Time{}, "", errors.New("reminder trigger message is missing")
	}
	text := strings.TrimSpace(rem.Text)
	if !requester.Valid {
		requester = room.CreatorID
	}
	// DAWE-99: reminders are created from the lightweight runtime route, so
	// there is no hidden source route task anymore. SourceRoomMessageID still
	// ties the wakeup to the triggering human message and the service's
	// room-content dedupe keeps repeated routing idempotent.
	created, err := h.chatWakeups().CreateRoom(ctx, room.ID, service.RoomWakeupCreate{
		ChatWakeupInput: service.ChatWakeupInput{
			Title:       text,
			Instruction: text,
			At:          &fireAtUTC,
		},
		RequesterID:         requester,
		SourceRoomMessageID: triggerMsg.ID,
		TargetMode:          "route",
		Timezone:            tz,
	})
	if err != nil {
		return db.ChatWakeup{}, time.Time{}, "", err
	}
	return created, fireAtUTC.In(loc), tz, nil
}
