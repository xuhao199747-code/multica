package handler

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"unicode/utf8"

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

// Auto-promotion on a primary completion reply is conservative by default:
// only a canonical mention link to a standby or an explicit strong handoff
// request promotes the standby. Generic review/acceptance asks
// ("你看一下" / "你帮忙看一下" / "帮忙确认一下") and open-ended keyword lists are
// intentionally not treated as help requests, so normal delivery replies never
// spin up a duplicate fallback task.
//
// Strong handoff actions are limited to explicit transfer-of-ownership
// semantics: 接手 / 兜底 / 支援 / 顶一下 / 来处理 / 来解决 / 帮忙处理 / 帮忙解决
// (plus 处理一下 in request-framed or third-party directives). Review-only
// verbs (看一下 / 看看 / 确认 / 检查 / 验收 / 效果) never count.
var roomHelpRequestPatterns = []*regexp.Regexp{
	// Polite/request framing followed by a strong handoff action:
	// "请接手处理" / "麻烦你接手一下" / "麻烦你支援一下" / "请帮忙解决一下".
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:请|麻烦|烦请|拜托|求你|劳驾)[^。！？!?\n，,]{0,8}?(?:来|去)?(?:帮忙)?(?:接手|接一下|接过来|兜底|支援|顶一下|来处理|来解决|解决|帮忙处理|帮忙解决|处理一下|处理下)`),
	// Explicit need directed at a strong handoff action:
	// "需要你帮忙接手处理" / "这边需要 @备选 接手处理" / "这个问题需要你解决一下".
	regexp.MustCompile(`(?:需要|急需)[^。！？!?\n，,]{0,24}?(?:接手|接一下|接过来|兜底|支援|顶一下|来处理|来解决|解决|帮忙处理|帮忙解决)`),
	// Second-person imperative with an explicit imperative lead:
	// "你来接手" / "你来接手吧" / "你来解决一下这个问题".
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:这个|那个|这|那|部分)?(?:你|您)(?:来|先|快|快来|赶紧|直接)(?:帮忙)?(?:接手|接一下|接过来|兜底|支援|顶一下|来处理|来解决|解决)`),
	// Second-person with "帮忙" framing:
	// "你帮忙接手处理" / "你帮忙解决一下".
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:这个|那个|这|那|部分)?(?:你|您)帮忙(?:接手|接一下|接过来|兜底|支援|顶一下|来处理|来解决|解决)`),
	// Second-person bare strong action with a request tail:
	// "这个你接手吧" / "你解决一下" / "你接手好吗". Statements such as
	// "你解决这个问题很快" / "你接手这个问题很顺利" must not match.
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:这个|那个|这|那|部分)?(?:你|您)(?:接手|接一下|接过来|兜底|支援|顶一下|来处理|来解决|解决)(?:(?:一下|下)(?:吧|好吗|行吗|可以吗)?|吧|好吗|行吗|可以吗)`),
	// Question-form strong handoff request: "这个问题你能接手吗？"
	regexp.MustCompile(`(?:你|您)(?:能|能不能|能否|可以|可不可以|愿意)[^。！？!?\n]{0,12}?(?:接手|接一下|接过来|兜底|支援|顶一下|帮忙处理|帮忙解决|来处理|来解决|解决)[^。！？!?\n]{0,6}[吗？?]`),
	// Third-party directive to a strong handoff action. The target span
	// excludes first-person pronouns (我/咱) so normal completion replies like
	// "让我来处理吧" or "让我们来处理这个问题" never promote a standby:
	// "让后端来接手这个问题" / "让后端处理一下这个问题" / "叫研发接手处理一下".
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:让|叫|找)[^。！？!?\n，,我咱]{0,12}?(?:来|去)?(?:接手|接一下|接过来|兜底|支援|顶一下|来处理|来解决|解决|帮忙处理|帮忙解决|处理一下|处理下)`),
}

// roomReplyHasExplicitHelpRequest reports whether the reply contains an
// explicit strong handoff request. Completion/negation marks are evaluated per
// clause so an earlier completed clause ("我已经修复了，但另一个又出来了，你来接手吧")
// does not suppress a later strong request, while declarative reports
// ("你接手前留下的问题都已修复" / "我已经让后端接手了") never match.
func roomReplyHasExplicitHelpRequest(content string) bool {
	text := strings.ToLower(content)
	for _, re := range roomHelpRequestPatterns {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			if roomReplyHelpMatchAllowed(text, loc[0], loc[1]) {
				return true
			}
		}
	}
	return false
}

// roomReplyHelpMatchAllowed rejects matches whose clause is negated, reports a
// completed/past action, or continues as a relative/declarative clause.
func roomReplyHelpMatchAllowed(text string, start, end int) bool {
	const clauseDelims = "。！？!?；;，,\n：:"
	const leadingDelims = " \t\r\n，,。；;！!？?：:"

	phraseStart := start
	for phraseStart < end {
		r, size := utf8.DecodeRuneInString(text[phraseStart:])
		if !strings.ContainsRune(leadingDelims, r) {
			break
		}
		phraseStart += size
	}
	clauseStart := 0
	if idx := strings.LastIndexAny(text[:phraseStart], clauseDelims); idx >= 0 {
		_, size := utf8.DecodeRuneInString(text[idx:])
		clauseStart = idx + size
	}
	clauseEnd := len(text)
	if idx := strings.IndexAny(text[phraseStart:], clauseDelims); idx >= 0 {
		clauseEnd = phraseStart + idx
	}
	if clauseEnd < end {
		clauseEnd = end
	}
	clause := text[clauseStart:clauseEnd]
	trimmedClause := strings.TrimSpace(clause)
	// A clause ending in 后/时 is a completed or temporal subordinate clause
	// ("让后端解决这个问题后，系统恢复了"), not a request.
	for _, suffix := range []string{"后", "时", "的时候"} {
		if strings.HasSuffix(trimmedClause, suffix) {
			return false
		}
	}

	negationScope := strings.ReplaceAll(clause, "能不能", "")
	negationScope = strings.ReplaceAll(negationScope, "可不可以", "")
	for _, marker := range []string{
		"不需要", "没必要", "没有必要", "无需", "不用", "不必", "不要", "不", "没", "未",
	} {
		if strings.Contains(negationScope, marker) {
			return false
		}
	}

	for _, marker := range []string{
		"已经", "现已", "已", "刚才", "刚刚", "之前", "上次", "曾经",
		"完成", "搞定", "好了", "修好", "改好", "弄好", "做好",
		"通过", "成功", "正常", "可以了", "没问题",
		"了", "过", "完",
	} {
		if strings.Contains(clause, marker) {
			return false
		}
	}

	remainder := strings.TrimSpace(text[end:clauseEnd])
	if remainder != "" {
		for _, prefix := range []string{"的", "后", "前", "时", "完", "了", "过"} {
			if strings.HasPrefix(remainder, prefix) {
				return false
			}
		}
		if strings.Contains(remainder, "发现") {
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
