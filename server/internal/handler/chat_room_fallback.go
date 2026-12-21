package handler

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// triggerRoomTaskFallbacks promotes the earliest standby attached to a failed,
// timed-out, or help-requesting primary task. Claim ownership is transferred
// with an atomic conditional UPDATE on chat_room_message_claim, so duplicate
// or concurrent triggers create at most one fallback task.
func (h *Handler) triggerRoomTaskFallbacks(ctx context.Context, room db.ChatRoom, primary db.ChatRoomTask, reason string) []db.ChatRoomTask {
	if !primary.TriggerMessageID.Valid {
		return nil
	}
	standbys, err := h.Queries.ListStandbyChatRoomTaskFallbacksForTask(ctx, room.ID, primary.ID, primary.TriggerMessageID, primary.OwnerAgentID)
	if err != nil {
		slog.Warn("chat room fallback: list standby failed",
			"room_id", uuidToString(room.ID), "primary_task_id", uuidToString(primary.ID), "error", err)
		return nil
	}
	if len(standbys) == 0 {
		return nil
	}
	standby := standbys[0]
	claimKey := roomMessageClaimKey(room.ID, primary.TriggerMessageID, pgtype.UUID{}, false)
	moved, err := h.Queries.TransferChatRoomMessageClaim(ctx, claimKey, room.ID, primary.TriggerMessageID, primary.OwnerAgentID, standby.FallbackAgentID)
	if err != nil {
		slog.Warn("chat room fallback: transfer claim failed",
			"room_id", uuidToString(room.ID), "primary_task_id", uuidToString(primary.ID), "error", err)
		return nil
	}
	if !moved {
		// Another fallback already took over, or the primary no longer owns
		// the message claim. Never create a duplicate fallback task.
		return nil
	}
	updated, ok, err := h.Queries.MarkChatRoomTaskFallbackTriggered(ctx, standby.ID, primary.OwnerAgentID)
	if err != nil || !ok {
		if err != nil {
			slog.Warn("chat room fallback: mark triggered failed",
				"room_id", uuidToString(room.ID), "fallback_id", uuidToString(standby.ID), "error", err)
		}
		_, _ = h.Queries.RevertChatRoomMessageClaim(ctx, claimKey, room.ID, primary.TriggerMessageID,
			standby.FallbackAgentID, primary.OwnerAgentID, primary.ID)
		return nil
	}
	revert := func(reason string) {
		_, _ = h.Queries.RevertChatRoomMessageClaim(ctx, claimKey, room.ID, primary.TriggerMessageID,
			standby.FallbackAgentID, primary.OwnerAgentID, primary.ID)
		if rerr := h.Queries.RevertTriggeredChatRoomTaskFallback(ctx, updated.ID); rerr != nil {
			slog.Warn("chat room fallback: revert standby failed",
				"room_id", uuidToString(room.ID), "fallback_id", uuidToString(updated.ID), "reason", reason, "error", rerr)
		}
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		revert("load_members")
		return nil
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	target, ok := roomMemberInfoByID(infos, standby.FallbackAgentID)
	if !ok {
		revert("fallback_unavailable")
		return nil
	}
	triggerMsg, err := h.Queries.GetChatRoomMessage(ctx, primary.TriggerMessageID)
	if err != nil {
		revert("load_trigger_message")
		return nil
	}
	primaryName := uuidToString(primary.OwnerAgentID)
	if agent, aerr := h.Queries.GetAgent(ctx, primary.OwnerAgentID); aerr == nil && agent.Name != "" {
		primaryName = agent.Name
	}
	meta := roomTaskMetadata(true, "fallback_standby", map[string]any{
		"route_source":             "explicit_rule",
		"fallback_from_task_id":    uuidToString(primary.ID),
		"fallback_from_agent_id":   uuidToString(primary.OwnerAgentID),
		"fallback_from_agent_name": primaryName,
		"fallback_trigger_reason":  reason,
		"fallback_standby_reason":  updated.Reason,
	})
	rt, terr := h.createAndEnqueueRoomRootTask(
		ctx, room, target.Member.AgentID, target.Member.Role,
		roomInstructionForRoute(triggerMsg.Content, "fallback_standby"),
		roomExpectedReply(target.Member.Role, false, "fallback_standby"),
		primary.TriggerMessageID, primary.RequestedByID, false, meta,
	)
	if terr != nil {
		slog.Warn("chat room fallback: enqueue fallback task failed",
			"room_id", uuidToString(room.ID),
			"fallback_agent_id", uuidToString(target.Member.AgentID), "error", terr)
		revert("enqueue_failed")
		return nil
	}
	if aerr := h.Queries.AttachChatRoomTaskFallbackResult(ctx, updated.ID, rt.ID); aerr != nil {
		slog.Warn("chat room fallback: attach fallback task failed",
			"room_id", uuidToString(room.ID), "fallback_id", uuidToString(updated.ID), "error", aerr)
	}
	if claim, cerr := h.Queries.GetChatRoomMessageClaimByKey(ctx, claimKey); cerr == nil {
		_ = h.Queries.AttachChatRoomMessageClaimTask(ctx, claim.ID, rt.ID)
	}
	if rerr := h.Queries.ReassignStandbyChatRoomTaskFallbacks(ctx, room.ID, primary.ID, rt.ID,
		standby.FallbackAgentID, standby.FallbackAgentID, "next_standby"); rerr != nil {
		slog.Warn("chat room fallback: reassign remaining standbys failed",
			"room_id", uuidToString(room.ID), "fallback_task_id", uuidToString(rt.ID), "error", rerr)
	}
	h.postRoomSystemMessage(ctx, room, fmt.Sprintf("%s 暂时未能完成，已由备选 %s 接手。", primaryName, target.Agent.Name))
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
	slog.Info("chat room fallback: standby promoted",
		"room_id", uuidToString(room.ID),
		"primary_task_id", uuidToString(primary.ID),
		"fallback_task_id", uuidToString(rt.ID),
		"fallback_agent_id", uuidToString(target.Member.AgentID),
		"reason", reason)
	return []db.ChatRoomTask{rt}
}

// handleRoomTaskCompletionFallback either promotes a standby when the primary
// explicitly asks for help, or cancels the standby once the primary finishes
// normally.
func (h *Handler) handleRoomTaskCompletionFallback(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) {
	standbys, err := h.Queries.ListStandbyChatRoomTaskFallbacksForTask(ctx, room.ID, rt.ID, rt.TriggerMessageID, rt.OwnerAgentID)
	if err != nil || len(standbys) == 0 {
		return
	}
	if rt.ResultMessageID.Valid {
		if msg, merr := h.Queries.GetChatRoomMessage(ctx, rt.ResultMessageID); merr == nil {
			if h.roomReplyRequestsHelp(ctx, room, msg.Content, standbys) {
				if len(h.triggerRoomTaskFallbacks(ctx, room, rt, "help")) > 0 {
					return
				}
			}
		}
	}
	if cerr := h.Queries.CancelStandbyChatRoomTaskFallbacks(ctx, room.ID, rt.ID, rt.TriggerMessageID, rt.OwnerAgentID); cerr != nil {
		slog.Warn("chat room fallback: cancel standby after completion failed",
			"room_id", uuidToString(room.ID), "primary_task_id", uuidToString(rt.ID), "error", cerr)
	}
}

var roomHelpRequestPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?:请|麻烦|拜托|求你)[^。！？!?\n]{0,12}(?:接手|帮忙|帮一下|帮我|帮看|帮帮忙看|支援|兜底|顶一下|处理一下|看一下|看下)`),
	regexp.MustCompile(`(?:你|您)(?:来|先|快|快来|赶紧)?(?:接手|帮忙|帮一下|帮我|支援|兜底|顶一下|接一下|看一下)`),
	regexp.MustCompile(`(?:让|叫|找)[^。！？!?\n]{0,8}(?:接手|帮忙|支援|兜底|顶一下)`),
	regexp.MustCompile(`(?:需要|求)[^。！？!?\n]{0,12}(?:帮忙|支援|协助|接手|求助)`),
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:来|快来|过来)(?:帮|接手|支援|兜底)`),
	regexp.MustCompile(`(?:帮帮我|帮帮忙|帮一下|救一下|顶一下|接手一下|接一下手|支援一下|兜底一下|搭把手)`),
	regexp.MustCompile(`(?:谁来|谁能来|谁能|有没有人能|有人能|谁愿意)[^。！？!?\n]{0,8}(?:帮|接手|支援|兜底)`),
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:帮我|帮忙)(?:看|处理|改|修|查|一下)?`),
}

// roomReplyHasExplicitHelpRequest only accepts imperative/request phrasing.
// Plain problem words (接手/卡住了/解决不了) appear in normal completion
// reports and must not promote a standby on their own.
func roomReplyHasExplicitHelpRequest(content string) bool {
	text := strings.ToLower(content)
	for _, re := range roomHelpRequestPatterns {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			if roomReplyHelpMatchAllowed(text, loc[0]) {
				return true
			}
		}
	}
	return false
}

// roomReplyHelpMatchAllowed rejects negated and past-tense/declarative uses
// such as "不需要帮忙" or "我已经让某人接手了".
func roomReplyHelpMatchAllowed(text string, start int) bool {
	prefix := strings.TrimRight(text[:start], " \t\r\n，,。；;：:")
	for _, marker := range []string{
		"不", "没", "没有", "未", "无需", "不用", "不必", "不要", "并不", "并没有",
	} {
		if strings.HasSuffix(prefix, marker) {
			return false
		}
	}
	for _, marker := range []string{"已经", "已", "刚才", "刚刚", "之前"} {
		if strings.HasSuffix(prefix, marker) {
			return false
		}
	}
	return true
}

func (h *Handler) roomReplyRequestsHelp(ctx context.Context, room db.ChatRoom, content string, standbys []db.ChatRoomTaskFallback) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	// A canonical mention link to a standby member is an explicit call for
	// that member. Plain-text names and bare keywords are not enough: normal
	// completion replies often mention a teammate's name or contain words like
	// "接手" / "卡住了" / "解决不了".
	linked := map[string]bool{}
	for _, m := range chatRoomMentionLinkRe.FindAllStringSubmatch(content, -1) {
		if len(m) >= 2 {
			linked[strings.ToLower(m[1])] = true
		}
	}
	for _, sb := range standbys {
		if linked[strings.ToLower(uuidToString(sb.FallbackAgentID))] {
			return true
		}
	}
	return roomReplyHasExplicitHelpRequest(content)
}
