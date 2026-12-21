package handler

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

	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// DeliverRoomWakeup is the handler side of the unified room reminder delivery:
// it posts the "提醒 · …" fire card once per wakeup+fire_at (idempotent across
// retries), then dispatches the room task to the configured targets/route,
// falling back to the leader and finally to a visible system notice.
func (h *Handler) DeliverRoomWakeup(ctx context.Context, w db.ChatWakeup, reason string, _ map[string]any) error {
	room, err := h.Queries.GetChatRoom(ctx, w.ChatRoomID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("chat room no longer exists")
	}
	if err != nil {
		return err
	}
	if room.Status != "active" {
		return errors.New("chat room is archived")
	}
	card, err := h.ensureRoomReminderFireCard(ctx, room, w, reason)
	if err != nil {
		return err
	}
	// Retries of the same fire must not enqueue duplicate visible tasks.
	if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 200); terr == nil {
		for _, t := range tasks {
			if service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if t.TriggerMessageID.Valid && t.TriggerMessageID == card.ID {
				return nil
			}
		}
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return err
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	requestedBy := w.RequesterID
	if !requestedBy.Valid {
		requestedBy = room.CreatorID
	}
	targets := h.roomReminderTargets(ctx, room, members, infos, w)
	created := 0
	for _, target := range targets {
		if _, terr := h.enqueueRoomReminderTask(ctx, room, card, target, w, requestedBy, false); terr != nil {
			slog.Warn("chat room reminder: enqueue target failed",
				"room_id", uuidToString(room.ID), "wakeup_id", uuidToString(w.ID),
				"agent_id", uuidToString(target.Member.AgentID), "error", terr)
			continue
		}
		created++
	}
	if created == 0 {
		if leader, ok := roomLeaderInfo(infos, room); ok && !roomMemberInfoIn(targets, leader.Member.AgentID) {
			if _, terr := h.enqueueRoomReminderTask(ctx, room, card, leader, w, requestedBy, true); terr == nil {
				created++
			} else {
				slog.Warn("chat room reminder: leader fallback failed",
					"room_id", uuidToString(room.ID), "wakeup_id", uuidToString(w.ID), "error", terr)
			}
		}
	}
	if created == 0 {
		h.postRoomSystemMessage(ctx, room, "提醒已到点，但当前没有可用成员接话。")
		return nil
	}
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
	return nil
}

// DeliverRoomWakeupFailure posts a visible notice when all delivery retries
// exhausted, so a failed reminder is never silent.
func (h *Handler) DeliverRoomWakeupFailure(ctx context.Context, w db.ChatWakeup, cause error) error {
	room, err := h.Queries.GetChatRoom(ctx, w.ChatRoomID)
	if err != nil || room.Status != "active" {
		return nil
	}
	_ = cause
	h.postRoomSystemMessage(ctx, room, fmt.Sprintf("提醒「%s」投递失败，请稍后重试。", w.Title))
	return nil
}

func roomMemberInfoIn(infos []roomMemberInfo, agentID pgtype.UUID) bool {
	for _, info := range infos {
		if info.Member.AgentID == agentID {
			return true
		}
	}
	return false
}

func (h *Handler) roomReminderTargets(
	ctx context.Context,
	room db.ChatRoom,
	members []db.ChatRoomMember,
	infos []roomMemberInfo,
	w db.ChatWakeup,
) []roomMemberInfo {
	parseTargets := func() map[string]bool {
		out := map[string]bool{}
		var ids []string
		if len(w.TargetAgentIds) > 0 {
			_ = json.Unmarshal(w.TargetAgentIds, &ids)
		}
		for _, id := range ids {
			out[strings.ToLower(strings.TrimSpace(id))] = true
		}
		return out
	}
	switch w.TargetMode {
	case "members":
		wanted := parseTargets()
		var targets []roomMemberInfo
		for _, info := range infos {
			if wanted[strings.ToLower(uuidToString(info.Member.AgentID))] {
				targets = append(targets, info)
			}
		}
		return targets
	case "leader":
		if leader, ok := roomLeaderInfo(infos, room); ok {
			return []roomMemberInfo{leader}
		}
		return nil
	default:
		route, err := h.resolveRoomMessageRoute(ctx, room, members, w.Title, nil)
		if err != nil {
			return nil
		}
		if route.Mode == "duty_route" {
			// DAWE-99: reminder fire delivery is server-scheduled and has no
			// live send waiting on a lightweight runtime route; fall back to
			// the leader when no deterministic rule matched.
			route = h.roomLeaderFallbackRoute(ctx, room, members)
		}
		if len(route.Targets) > 0 {
			return route.Targets
		}
		if leader, ok := roomLeaderInfo(infos, room); ok {
			return []roomMemberInfo{leader}
		}
		return nil
	}
}

func (h *Handler) roomReminderMemberAvailable(ctx context.Context, agentID pgtype.UUID) bool {
	agent, err := h.Queries.GetAgent(ctx, agentID)
	if err != nil || agent.ArchivedAt.Valid || h.agentIsDuty(ctx, agent.ID) {
		return false
	}
	if !agent.RuntimeID.Valid {
		return false
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, agent.RuntimeID)
	if err != nil {
		return false
	}
	return runtime.Status == "online"
}

func (h *Handler) enqueueRoomReminderTask(
	ctx context.Context,
	room db.ChatRoom,
	card db.ChatRoomMessage,
	target roomMemberInfo,
	w db.ChatWakeup,
	requestedBy pgtype.UUID,
	fallback bool,
) (db.ChatRoomTask, error) {
	if !h.roomReminderMemberAvailable(ctx, target.Member.AgentID) {
		return db.ChatRoomTask{}, errors.New("member runtime is not online")
	}
	content := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(w.Instruction), "提醒："))
	if content == "" {
		content = w.Title
	}
	instruction := fmt.Sprintf("提醒到点了，请在群里用 1–2 句自然回复提醒内容：%s", content)
	expected := roomExpectedReply(target.Member.Role, false, "route_auto")
	if fallback {
		instruction = fmt.Sprintf("刚才的提醒没有成功送达，请你作为队长在群里自然补一句提醒：%s", content)
	}
	metaFields := map[string]any{
		"auto_routed":              true,
		"route_mode":               "reminder",
		"route_source":             "reminder",
		"wakeup_id":                uuidToString(w.ID),
		"reminder_card_message_id": uuidToString(card.ID),
		"route_target_ids":         []string{uuidToString(target.Member.AgentID)},
		"route_target_names":       []string{target.Agent.Name},
	}
	if fallback {
		metaFields["route_mode"] = "leader_fallback"
		metaFields["route_source"] = "fallback"
		metaFields["reminder_fallback"] = true
	}
	raw, _ := json.Marshal(metaFields)
	return h.createAndEnqueueRoomRootTask(ctx, room, target.Member.AgentID, target.Member.Role,
		instruction, expected, card.ID, requestedBy, false, raw)
}

func (h *Handler) ensureRoomReminderFireCard(ctx context.Context, room db.ChatRoom, w db.ChatWakeup, reason string) (db.ChatRoomMessage, error) {
	if !w.LastFiredAt.Valid {
		return db.ChatRoomMessage{}, errors.New("room wakeup fire timestamp is missing")
	}
	fireKey := w.LastFiredAt.Time.UTC().Format(time.RFC3339Nano)
	var existingID string
	err := h.DB.QueryRow(ctx, `
		SELECT id::text FROM chat_room_message
		WHERE room_id = $1
		  AND message_kind = 'routine'
		  AND metadata->>'source' = 'reminder_fire'
		  AND metadata->>'wakeup_id' = $2
		  AND metadata->>'fire_at' = $3
		LIMIT 1`, room.ID, uuidToString(w.ID), fireKey).Scan(&existingID)
	if err == nil && existingID != "" {
		if existing, gerr := h.Queries.GetChatRoomMessage(ctx, parseUUID(existingID)); gerr == nil {
			return existing, nil
		}
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return db.ChatRoomMessage{}, err
	}
	title := w.Title
	content := "提醒 · " + title
	if reason == service.ChatWakeupReasonExpired {
		content = "提醒已到期 · " + title
	}
	meta, _ := json.Marshal(map[string]any{
		"source":      "reminder_fire",
		"scope":       "room",
		"wakeup_id":   uuidToString(w.ID),
		"title":       title,
		"kind":        w.Kind,
		"fire_at":     fireKey,
		"reason":      reason,
		"check_count": w.CheckCount,
	})
	seq, err := h.Queries.NextChatRoomSequence(ctx, room.ID)
	if err != nil {
		return db.ChatRoomMessage{}, err
	}
	msg, err := h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID:          dbid.NewV7(),
		RoomID:      room.ID,
		Sequence:    seq,
		SenderType:  "system",
		Content:     content,
		MessageKind: "routine",
		Metadata:    meta,
	})
	if err != nil {
		return db.ChatRoomMessage{}, err
	}
	h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
	})
	return msg, nil
}

func parseReminderTaskMeta(raw []byte) (wakeupID, cardID string, fallback, done bool) {
	if len(raw) == 0 {
		return "", "", false, false
	}
	var meta struct {
		WakeupID              string `json:"wakeup_id"`
		ReminderCardMessageID string `json:"reminder_card_message_id"`
		ReminderFallback      bool   `json:"reminder_fallback"`
		ReminderFallbackDone  bool   `json:"reminder_fallback_done"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return "", "", false, false
	}
	return meta.WakeupID, meta.ReminderCardMessageID, meta.ReminderFallback, meta.ReminderFallbackDone
}

func (h *Handler) mergeRoomTaskMetadata(ctx context.Context, rt db.ChatRoomTask, fields map[string]any) {
	meta := map[string]any{}
	if len(rt.Metadata) > 0 {
		_ = json.Unmarshal(rt.Metadata, &meta)
	}
	for k, v := range fields {
		meta[k] = v
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return
	}
	if err := h.Queries.UpdateChatRoomTaskMetadata(ctx, rt.ID, raw); err != nil {
		slog.Warn("chat room reminder: update task metadata failed",
			"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", err)
	}
}

// fallbackReminderTask hands a failed/timed-out reminder task to the leader,
// and if the leader is unavailable too, posts a visible system notice.
func (h *Handler) fallbackReminderTask(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) bool {
	wakeupID, cardID, isFallback, done := parseReminderTaskMeta(rt.Metadata)
	if wakeupID == "" || cardID == "" {
		return false
	}
	if done {
		return true
	}
	notice := func() {
		h.postRoomSystemMessage(ctx, room, "提醒已到点，但当前没有可用成员接话。")
		h.mergeRoomTaskMetadata(ctx, rt, map[string]any{"reminder_fallback_done": true})
	}
	if isFallback {
		notice()
		return true
	}
	card, err := h.Queries.GetChatRoomMessage(ctx, parseUUID(cardID))
	if err != nil || card.RoomID != room.ID {
		notice()
		return true
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		notice()
		return true
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	leader, ok := roomLeaderInfo(infos, room)
	if !ok || leader.Member.AgentID == rt.OwnerAgentID {
		notice()
		return true
	}
	// Do not duplicate if a leader fallback task for this card already exists.
	if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 200); terr == nil {
		for _, t := range tasks {
			if t.ID == rt.ID || !t.TriggerMessageID.Valid || t.TriggerMessageID != card.ID {
				continue
			}
			if _, _, fallback, _ := parseReminderTaskMeta(t.Metadata); fallback {
				h.mergeRoomTaskMetadata(ctx, rt, map[string]any{"reminder_fallback_done": true})
				return true
			}
		}
	}
	content := "请自然补一句提醒。"
	if w, werr := h.Queries.GetChatWakeup(ctx, parseUUID(wakeupID)); werr == nil {
		content = w.Title
		if instruction := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(w.Instruction), "提醒：")); instruction != "" {
			content = instruction
		}
	}
	instruction := fmt.Sprintf("刚才的提醒没有成功送达，请你作为队长在群里自然补一句提醒：%s", content)
	meta, _ := json.Marshal(map[string]any{
		"auto_routed":              true,
		"route_mode":               "leader_fallback",
		"route_source":             "fallback",
		"wakeup_id":                wakeupID,
		"reminder_card_message_id": cardID,
		"reminder_fallback":        true,
		"route_target_ids":         []string{uuidToString(leader.Member.AgentID)},
		"route_target_names":       []string{leader.Agent.Name},
	})
	if !h.roomReminderMemberAvailable(ctx, leader.Member.AgentID) {
		notice()
		return true
	}
	requestedBy := rt.RequestedByID
	if !requestedBy.Valid {
		requestedBy = room.CreatorID
	}
	if _, terr := h.createAndEnqueueRoomRootTask(ctx, room, leader.Member.AgentID, leader.Member.Role,
		instruction, roomExpectedReply(leader.Member.Role, false, "route_auto"), card.ID, requestedBy, false, meta); terr != nil {
		slog.Warn("chat room reminder: leader fallback enqueue failed",
			"room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", terr)
		notice()
		return true
	}
	h.mergeRoomTaskMetadata(ctx, rt, map[string]any{"reminder_fallback_done": true})
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
	return true
}
