package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// RoomWakeupCreate is the room-scoped half of CreateRoom: who asked, which
// duty task/message produced it, and how the fired reminder should be routed
// inside the room.
type RoomWakeupCreate struct {
	ChatWakeupInput
	RequesterID         pgtype.UUID
	SourceRoomTaskID    pgtype.UUID
	SourceRoomMessageID pgtype.UUID
	TargetMode          string
	TargetAgentIDs      []string
	Timezone            string
}

func normalizeChatRoomWakeupText(in ChatWakeupInput) (string, string, error) {
	title := strings.Join(strings.Fields(in.Title), " ")
	instruction := strings.TrimSpace(in.Instruction)
	if instruction == "" {
		instruction = title
	}
	switch {
	case title == "":
		return "", "", chatWakeupInputError("reminder text is required")
	case runeLen(title) > chatWakeupRoomTitleMax:
		return "", "", chatWakeupInputError("reminder text is limited to %d characters", chatWakeupRoomTitleMax)
	case runeLen(instruction) > chatWakeupInstructionMax:
		return "", "", chatWakeupInputError("instruction is limited to %d characters", chatWakeupInstructionMax)
	}
	return title, instruction, nil
}

func runeLen(s string) int {
	return len([]rune(s))
}

// CreateRoom records a unified room-scoped reminder in chat_wakeup. It is the
// only creation path for group reminders: the duty route handler calls it,
// and member-facing room APIs use the same service method. A confirmation
// card (source=reminder_set, with wakeup_id) is posted once in the room.
func (s *ChatWakeupService) CreateRoom(ctx context.Context, roomID pgtype.UUID, in RoomWakeupCreate) (db.ChatWakeup, error) {
	q := s.Tasks.Queries
	room, err := q.GetChatRoom(ctx, roomID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ChatWakeup{}, chatWakeupInputError("this chat room no longer exists")
	}
	if err != nil {
		return db.ChatWakeup{}, err
	}
	if room.Status != "active" {
		return db.ChatWakeup{}, chatWakeupInputError("this chat room is archived")
	}
	title, instruction, err := normalizeChatRoomWakeupText(in.ChatWakeupInput)
	if err != nil {
		return db.ChatWakeup{}, err
	}
	now := s.clock()
	plan, err := in.planRoom(now)
	if err != nil {
		return db.ChatWakeup{}, err
	}
	targetMode := strings.TrimSpace(in.TargetMode)
	if targetMode == "" {
		targetMode = "route"
	}
	if targetMode != "route" && targetMode != "members" && targetMode != "leader" {
		return db.ChatWakeup{}, chatWakeupInputError("invalid reminder target_mode")
	}
	targetIDs := make([]string, 0, len(in.TargetAgentIDs))
	for _, raw := range in.TargetAgentIDs {
		parsed, perr := util.ParseUUID(strings.TrimSpace(raw))
		if perr != nil {
			return db.ChatWakeup{}, chatWakeupInputError("invalid target_agent_ids")
		}
		targetIDs = append(targetIDs, util.UUIDToString(parsed))
	}
	if targetMode == "members" && len(targetIDs) == 0 {
		return db.ChatWakeup{}, chatWakeupInputError("target_mode=members requires at least one target_agent_ids entry")
	}
	targetJSON, err := json.Marshal(targetIDs)
	if err != nil {
		return db.ChatWakeup{}, err
	}
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = chatWakeupRoomDefaultTimezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return db.ChatWakeup{}, chatWakeupInputError("invalid reminder timezone %q", tz)
	}
	requester := in.RequesterID
	if !requester.Valid {
		requester = room.CreatorID
	}

	var created db.ChatWakeup
	var cardMsg db.ChatRoomMessage
	inserted := false
	err = s.inTx(ctx, func(tx pgx.Tx, qtx *db.Queries) error {
		freshRoom, err := qtx.GetChatRoom(ctx, room.ID)
		if err != nil {
			return err
		}
		if freshRoom.Status != "active" {
			return chatWakeupInputError("this chat room is archived")
		}
		if in.SourceRoomTaskID.Valid {
			existing, ierr := qtx.FindChatWakeupBySourceRoomTask(ctx, in.SourceRoomTaskID)
			if ierr == nil {
				created = existing
				return nil
			}
			if !errors.Is(ierr, pgx.ErrNoRows) {
				return ierr
			}
		}
		existing, ierr := qtx.FindActiveChatWakeupInRoomByContent(ctx, db.FindActiveChatWakeupInRoomByContentParams{
			ChatRoomID: room.ID, Kind: plan.kind, Title: title, Instruction: instruction, FireAt: plan.fireAt,
		})
		if ierr == nil {
			created = existing
			return nil
		}
		if !errors.Is(ierr, pgx.ErrNoRows) {
			return ierr
		}
		if n, cerr := qtx.CountActiveChatWakeupsForRoom(ctx, room.ID); cerr != nil {
			return cerr
		} else if n >= ChatWakeupMaxPerRoom {
			return fmt.Errorf("%w: this room already has %d active reminders; cancel one before adding another", ErrChatWakeupLimit, n)
		}
		if n, cerr := qtx.CountActiveChatWakeupsForRequester(ctx, db.CountActiveChatWakeupsForRequesterParams{
			WorkspaceID: room.WorkspaceID, RequesterID: requester,
		}); cerr != nil {
			return cerr
		} else if n >= ChatWakeupMaxPerRequester {
			return fmt.Errorf("%w: this person already has %d active wakeups across their conversations", ErrChatWakeupLimit, n)
		}
		if plan.kind == "condition" {
			agent, aerr := qtx.GetAgent(ctx, room.LeadAgentID)
			if aerr != nil {
				return aerr
			}
			normalized, verr := s.validateChatCondition(ctx, tx, qtx, room.WorkspaceID, requester, agent.OwnerID, plan.condition, now)
			if verr != nil {
				return verr
			}
			plan.condition = normalized
		}
		created, err = qtx.CreateChatRoomWakeup(ctx, db.CreateChatRoomWakeupParams{
			ID:                  dbid.NewV7(),
			WorkspaceID:         room.WorkspaceID,
			ChatRoomID:          room.ID,
			AgentID:             room.LeadAgentID,
			RequesterID:         requester,
			SourceRoomTaskID:    in.SourceRoomTaskID,
			SourceRoomMessageID: in.SourceRoomMessageID,
			Title:               title,
			Instruction:         instruction,
			Kind:                plan.kind,
			Condition:           plan.condition,
			IntervalSeconds:     plan.interval,
			FireAt:              plan.fireAt,
			NextEvalAt:          pgtype.Timestamptz{Time: plan.nextEval, Valid: true},
			ExpiresAt:           pgtype.Timestamptz{Time: plan.expiresAt, Valid: true},
			TargetMode:          targetMode,
			TargetAgentIds:      targetJSON,
		})
		if err != nil {
			return err
		}
		created, err = s.baseline(ctx, tx, qtx, created)
		if err != nil {
			return err
		}
		inserted = true
		seq, err := qtx.NextChatRoomSequence(ctx, room.ID)
		if err != nil {
			return err
		}
		meta, _ := json.Marshal(map[string]any{
			"source":    "reminder_set",
			"scope":     "room",
			"wakeup_id": util.UUIDToString(created.ID),
			"title":     created.Title,
			"kind":      created.Kind,
			"fire_at":   roomWakeupFireAt(created),
			"timezone":  tz,
		})
		content := roomWakeupSetCardContent(created, loc, tz)
		cardMsg, err = qtx.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID:          dbid.NewV7(),
			RoomID:      room.ID,
			Sequence:    seq,
			SenderType:  "system",
			Content:     content,
			MessageKind: "routine",
			Metadata:    meta,
		})
		return err
	})
	if err != nil {
		return db.ChatWakeup{}, err
	}
	if inserted {
		s.publishRoomMessage(ctx, room, cardMsg)
		s.publish(ctx, created, pgtype.UUID{})
	}
	return created, nil
}

func roomWakeupFireAt(w db.ChatWakeup) string {
	switch w.Kind {
	case "at":
		if w.FireAt.Valid {
			return w.FireAt.Time.UTC().Format(time.RFC3339)
		}
	case "check":
		if w.NextEvalAt.Valid {
			return w.NextEvalAt.Time.UTC().Format(time.RFC3339)
		}
	}
	if w.ExpiresAt.Valid {
		return w.ExpiresAt.Time.UTC().Format(time.RFC3339)
	}
	return ""
}

func roomWakeupSetCardContent(w db.ChatWakeup, loc *time.Location, tz string) string {
	if w.Kind == "at" && w.FireAt.Valid {
		return fmt.Sprintf("已设置提醒：%s（%s）· %s", w.FireAt.Time.In(loc).Format("01-02 15:04"), tz, w.Title)
	}
	return fmt.Sprintf("已设置提醒：%s", w.Title)
}

func roomMessageEventPayload(m db.ChatRoomMessage) map[string]any {
	resp := map[string]any{
		"id":           util.UUIDToString(m.ID),
		"room_id":      util.UUIDToString(m.RoomID),
		"sequence":     m.Sequence,
		"sender_type":  m.SenderType,
		"content":      m.Content,
		"message_kind": m.MessageKind,
		"created_at":   m.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
	}
	if m.SenderID.Valid {
		resp["sender_id"] = util.UUIDToString(m.SenderID)
	}
	if m.ReplyToMessageID.Valid {
		resp["reply_to_message_id"] = util.UUIDToString(m.ReplyToMessageID)
	}
	if m.TaskID.Valid {
		resp["task_id"] = util.UUIDToString(m.TaskID)
	}
	if len(m.Metadata) > 0 && string(m.Metadata) != "{}" {
		resp["metadata"] = json.RawMessage(m.Metadata)
	}
	return resp
}

func (s *ChatWakeupService) publishRoomMessage(ctx context.Context, room db.ChatRoom, msg db.ChatRoomMessage) {
	if s.Tasks.Bus == nil || !msg.ID.Valid {
		return
	}
	s.Tasks.Bus.Publish(events.Event{
		Type:               protocol.EventChatRoomMessage,
		WorkspaceID:        util.UUIDToString(room.WorkspaceID),
		ActorType:          "member",
		ActorID:            util.UUIDToString(room.CreatorID),
		ChatSessionID:      util.UUIDToString(room.ID),
		ChatSessionOwnerID: util.UUIDToString(room.CreatorID),
		Payload: map[string]any{
			"room_id": util.UUIDToString(room.ID),
			"message": roomMessageEventPayload(msg),
		},
	})
}

// CancelInRoom ends an active room reminder. Ending an already-ended reminder
// returns its current row unchanged (idempotent).
func (s *ChatWakeupService) CancelInRoom(ctx context.Context, roomID, id pgtype.UUID, by string) (db.ChatWakeup, error) {
	var ended db.ChatWakeup
	err := s.inTx(ctx, func(_ pgx.Tx, qtx *db.Queries) error {
		current, err := qtx.LockChatWakeupInRoom(ctx, db.LockChatWakeupInRoomParams{ID: id, ChatRoomID: roomID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrChatWakeupNotFound
		}
		if err != nil {
			return err
		}
		if current.Status != "active" {
			ended = current
			return nil
		}
		updated, err := qtx.EndChatWakeup(ctx, db.EndChatWakeupParams{
			ID: id, Status: "cancelled", EndReason: pgtype.Text{String: "cancelled_by_" + by, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			ended, err = qtx.GetChatWakeup(ctx, id)
			return err
		}
		if err != nil {
			return err
		}
		ended = updated
		return nil
	})
	if err != nil {
		return db.ChatWakeup{}, err
	}
	s.publish(ctx, ended, pgtype.UUID{})
	return ended, nil
}

// RescheduleInRoom changes when an active room reminder runs using the same
// timing rules and component contract as private chat wakeups.
func (s *ChatWakeupService) RescheduleInRoom(ctx context.Context, roomID, id pgtype.UUID, timing ChatWakeupTiming) (db.ChatWakeup, error) {
	now := s.clock()
	var updated db.ChatWakeup
	err := s.inTx(ctx, func(_ pgx.Tx, qtx *db.Queries) error {
		current, err := qtx.LockChatWakeupInRoom(ctx, db.LockChatWakeupInRoomParams{ID: id, ChatRoomID: roomID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrChatWakeupNotFound
		}
		if err != nil {
			return err
		}
		if current.Status != "active" {
			return ErrChatWakeupEnded
		}
		in, err := timing.input(current)
		if err != nil {
			return err
		}
		plan, err := in.planRoom(now)
		if err != nil {
			return err
		}
		next := plan.nextEval
		if current.Kind == "condition" || (current.Kind == "check" && timing.IntervalSeconds == 0) {
			next = current.NextEvalAt.Time
			if next.After(plan.expiresAt) {
				next = plan.expiresAt
			}
		}
		updated, err = qtx.UpdateChatWakeupConfig(ctx, db.UpdateChatWakeupConfigParams{
			ID:              id,
			Title:           current.Title,
			Instruction:     current.Instruction,
			Condition:       current.Condition,
			ConditionState:  current.ConditionState,
			IntervalSeconds: plan.interval,
			FireAt:          plan.fireAt,
			NextEvalAt:      pgtype.Timestamptz{Time: next, Valid: true},
			ExpiresAt:       pgtype.Timestamptz{Time: plan.expiresAt, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrChatWakeupEnded
		}
		return err
	})
	if err != nil {
		return db.ChatWakeup{}, err
	}
	s.publish(ctx, updated, pgtype.UUID{})
	return updated, nil
}

// EndForArchivedRoom ends a room's active reminders when the room is archived.
func (s *ChatWakeupService) EndForArchivedRoom(ctx context.Context, roomID pgtype.UUID) {
	ended, err := s.Tasks.Queries.EndActiveChatWakeupsForRoom(ctx, db.EndActiveChatWakeupsForRoomParams{
		ChatRoomID: roomID, EndReason: pgtype.Text{String: "room_archived", Valid: true},
	})
	if err != nil {
		slog.Warn("chat room wakeup: end for archived room failed", "chat_room_id", util.UUIDToString(roomID), "error", err)
		return
	}
	for _, w := range ended {
		s.publish(ctx, w, pgtype.UUID{})
	}
}

// DeleteForRoom removes a deleted room's reminders (no FK by repo rule).
func (s *ChatWakeupService) DeleteForRoom(ctx context.Context, roomID pgtype.UUID) error {
	return s.Tasks.Queries.DeleteChatWakeupsByRoom(ctx, roomID)
}

func (s *ChatWakeupService) roomRetryReason(w db.ChatWakeup, now time.Time) string {
	switch w.Kind {
	case "at":
		return ChatWakeupReasonTime
	case "condition":
		return ChatWakeupReasonCondition
	case "check":
		if !now.Before(w.ExpiresAt.Time) {
			return ChatWakeupReasonExpired
		}
		return ChatWakeupReasonCheck
	}
	return ChatWakeupReasonTime
}

// processRoom claims a due room reminder atomically, asks the room delivery
// hook to post the fire card and dispatch targets, and advances the unified
// lifecycle: success ends one-shot reminders, reschedules checks, or records
// a retry/failure with 1m / 5m / 15m backoff and a visible fallback notice.
func (s *ChatWakeupService) processRoom(ctx context.Context, id pgtype.UUID) error {
	var deliver db.ChatWakeup
	var locked db.ChatWakeup
	var reason string
	var observed map[string]any
	err := s.inTx(ctx, func(tx pgx.Tx, qtx *db.Queries) error {
		w, err := qtx.LockChatWakeup(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		locked = w
		now := s.clock()
		if w.Scope != "room" || w.Status != "active" || w.NextEvalAt.Time.After(now) {
			return nil
		}
		if w.DeliveryAttempts > 0 {
			reason = s.roomRetryReason(w, now)
			claimed, err := qtx.RetryChatWakeupRoomDelivery(ctx, db.RetryChatWakeupRoomDeliveryParams{
				ID: id, LeaseUntil: pgtype.Timestamptz{Time: now.Add(chatWakeupRoomDeliveryLease), Valid: true},
			})
			if err != nil {
				return err
			}
			deliver = claimed
			return nil
		}
		decision, err := s.decide(ctx, tx, qtx, w, now)
		if err != nil {
			return err
		}
		if decision == nil {
			return nil
		}
		claimed, err := qtx.ClaimChatWakeupRoomFire(ctx, db.ClaimChatWakeupRoomFireParams{
			ID: id, LeaseUntil: pgtype.Timestamptz{Time: now.Add(chatWakeupRoomDeliveryLease), Valid: true},
		})
		if err != nil {
			return err
		}
		reason = decision.reason
		observed = decision.observed
		deliver = claimed
		return nil
	})
	if errors.Is(err, errChatWakeupAccessLost) {
		return s.fail(ctx, locked, "access_lost", err)
	}
	if err != nil {
		return err
	}
	if !deliver.ID.Valid {
		return nil
	}
	if s.RoomDelivery == nil {
		return s.roomDeliveryFailed(ctx, deliver, errors.New("chat wakeup: room delivery is not configured"))
	}
	if err := s.RoomDelivery.DeliverRoomWakeup(ctx, deliver, reason, observed); err != nil {
		return s.roomDeliveryFailed(ctx, deliver, err)
	}
	return s.completeRoomDelivery(ctx, deliver, reason)
}

func (s *ChatWakeupService) completeRoomDelivery(ctx context.Context, w db.ChatWakeup, reason string) error {
	now := s.clock()
	status := "fired"
	endReason := reason
	endedAt := pgtype.Timestamptz{Time: now, Valid: true}
	nextEval := now
	checkCount := w.CheckCount
	if reason == ChatWakeupReasonExpired {
		status = "expired"
		endReason = "expired"
	}
	if w.Kind == "check" && reason != ChatWakeupReasonExpired {
		status = "active"
		endReason = ""
		endedAt = pgtype.Timestamptz{}
		checkCount = w.CheckCount + 1
		nextEval = now.Add(time.Duration(w.IntervalSeconds.Int64) * time.Second)
		if nextEval.After(w.ExpiresAt.Time) {
			nextEval = w.ExpiresAt.Time
		}
	}
	updated, err := s.Tasks.Queries.CompleteChatWakeupRoomDelivery(ctx, db.CompleteChatWakeupRoomDeliveryParams{
		ID:         w.ID,
		Status:     status,
		EndReason:  pgtype.Text{String: endReason, Valid: status != "active"},
		EndedAt:    endedAt,
		CheckCount: checkCount,
		NextEvalAt: pgtype.Timestamptz{Time: nextEval, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	slog.Info("chat room wakeup delivered", "wakeup_id", util.UUIDToString(w.ID), "reason", reason,
		"chat_room_id", util.UUIDToString(w.ChatRoomID), "status", updated.Status)
	s.publish(ctx, updated, pgtype.UUID{})
	return nil
}

func (s *ChatWakeupService) roomDeliveryFailed(ctx context.Context, w db.ChatWakeup, cause error) error {
	errText := truncateRunes(cause.Error(), 500)
	now := s.clock()
	backoffs := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}
	if int(w.DeliveryAttempts) <= len(backoffs) {
		next := now.Add(backoffs[int(w.DeliveryAttempts)-1])
		_, err := s.Tasks.Queries.ScheduleChatWakeupRoomRetry(ctx, db.ScheduleChatWakeupRoomRetryParams{
			ID: w.ID, NextEvalAt: pgtype.Timestamptz{Time: next, Valid: true}, Error: pgtype.Text{String: errText, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		slog.Warn("chat room wakeup delivery failed, retrying", "wakeup_id", util.UUIDToString(w.ID),
			"attempt", w.DeliveryAttempts, "retry_at", next, "error", errText)
		return err
	}
	failed, err := s.Tasks.Queries.FailChatWakeupRoomDelivery(ctx, db.FailChatWakeupRoomDeliveryParams{
		ID: w.ID, EndReason: pgtype.Text{String: "room_delivery_failed", Valid: true}, Error: pgtype.Text{String: errText, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	slog.Warn("chat room wakeup delivery failed permanently", "wakeup_id", util.UUIDToString(w.ID), "error", errText)
	s.publish(ctx, failed, pgtype.UUID{})
	if s.RoomDelivery != nil {
		_ = s.RoomDelivery.DeliverRoomWakeupFailure(ctx, failed, cause)
	}
	return nil
}
