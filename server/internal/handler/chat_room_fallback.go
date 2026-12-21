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

var roomHelpRequestPatterns = []*regexp.Regexp{
	// Explicit polite/request framing before a help action. A follow-up check
	// still rejects relative clauses such as "帮我改的那个缓存问题…".
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:请|麻烦|拜托|求你|劳驾|烦请)[^。！？!?\n]{0,16}(?:接手|帮忙|帮一下|帮我|帮看|帮帮忙看|帮帮忙|支援|兜底|顶一下|接一下|处理一下|处理下|看一下|看下|协助)`),
	// Direct appeal to the addressed agent with an imperative/urgency lead.
	// Bare "你接手/你帮忙" is not enough: completion reports say "你接手前…"
	// and "这次是你帮忙排查的".
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:你|您)(?:来|先|快|快来|赶紧|直接)(?:接手|帮忙|帮一下|帮我|支援|兜底|顶一下|接一下|看一下|处理)`),
	// Direct request to the addressed agent with a help action:
	// "你帮忙看一下" / "你帮我看一下" / "这个你帮忙看一下" /
	// "你帮忙处理一下这个报错". A bare "你帮忙" is not enough ("你帮忙不少").
	// "确认" is intentionally not an action here: "你帮忙确认一下" is an
	// acceptance request for the user rather than a request to a standby.
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s]|的)(?:这个|那个|这|那|部分)?(?:你|您)(?:帮忙|帮我|帮一下|帮帮忙|帮看)(?:看一下|看下|看|处理|查|接手|接一下|改|修|解决|支援|兜底|顶一下)(?:一下|下)?(?:吧|好吗|行吗|可以吗)?`),
	// Direct request with a single look/takeover action: "你看一下这个问题" /
	// "你处理一下这个报错". The look/handle verb needs a request tail so a
	// statement like "你处理这个问题很快" is not a request.
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s]|的)(?:这个|那个|这|那|部分)?(?:你|您)(?:看一下|看下|看看|处理一下|处理下|接手一下|接手|支援一下|支援|兜底一下|兜底)(?:吧|好吗|行吗|可以吗)?`),
	// Direct appeal with an explicit request tail ("…吧/好吗/行吗").
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:你|您)(?:接手|帮忙|帮一下|帮我|支援|兜底|顶一下|接一下|看一下|处理)(?:一下|下)?(?:吧|好吗|行吗|可以吗)`),
	// Question-form request: "你能/能否/可以…接手吗？"
	regexp.MustCompile(`(?:你|您)(?:能|能不能|能否|可以|可不可以|愿意)[^。！？!?\n]{0,12}(?:接手|帮忙|帮一下|帮我|支援|兜底|顶一下|接一下|看一下|看下|处理)[^。！？!?\n]{0,4}[吗？?]`),
	// Handoff ask at a clause start, limited to imperative phrasing: "让后端来
	// 接手这个问题" / "让后端帮忙查一下这个报错" / "叫研发帮忙确认一下这个报错" /
	// "找同事看一下". Declarative reports such as "让后端帮忙查了一下" or
	// mid-sentence "我让后端接手后…" must not match.
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:让|叫|找)[^。！？!?\n，,]{0,8}?(?:来|去)?(?:帮忙|接手|支援|兜底|顶一下|处理|查|确认|看)(?:一下|下)?(?:吧|好吗|行吗|可以吗)?`),
	// Explicit need for help ("我这边需要帮忙，请接手处理").
	regexp.MustCompile(`(?:需要|急需)[^。！？!?\n]{0,12}(?:帮忙|支援|协助|接手|求助)`),
	// Imperative "来帮/快来接手" at a clause boundary.
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:来|快来|过来)(?:帮|接手|支援|兜底)`),
	// Fixed request phrases.
	regexp.MustCompile(`(?:帮帮我|帮帮忙|帮一下|救一下|顶一下|接手一下|接一下手|支援一下|兜底一下|搭把手)`),
	// Asking who can help.
	regexp.MustCompile(`(?:谁来|谁能来|谁能|有没有人能|有人能|谁愿意)[^。！？!?\n]{0,8}(?:帮|接手|支援|兜底)`),
	// Imperative "帮我/帮忙…" at a clause start, excluding relative clauses.
	regexp.MustCompile(`(?:^|[，,。；;！!？?\s])(?:帮我|帮忙)(?:看|处理|改|修|查|一下)?`),
}

// roomReplyHasExplicitHelpRequest only accepts imperative/request phrasing.
// Plain problem words (接手/卡住了/解决不了) appear in normal completion
// reports and must not promote a standby on their own.
//
// Completed-delivery context is evaluated per clause instead of short-circuiting
// the whole reply on a fixed result vocabulary: a review/confirm request after
// a delivery clause ("已重启，你看一下。", "构建通过了，你帮忙看一下。") is the
// primary asking the user to accept the result, not asking a standby for help.
// A later problem or contrast clause ("测试已经通过了，但上线前还是有点担心，你帮忙看一下")
// resets that delivery context, and nominalized results
// ("改好了的部分你帮忙看一下") are not delivery clauses.
func roomReplyHasExplicitHelpRequest(content string) bool {
	text := strings.ToLower(content)
	clauses := roomReplyClauseSpans(text)
	for _, re := range roomHelpRequestPatterns {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			if !roomReplyHelpMatchAllowed(text, loc[0], loc[1]) {
				continue
			}
			if roomReplyMatchIsAcceptanceAfterDelivery(text, loc[0], loc[1], clauses) {
				continue
			}
			return true
		}
	}
	return false
}

type roomReplyClauseSpan struct {
	start int
	end   int
}

func roomReplyClauseSpans(text string) []roomReplyClauseSpan {
	const clauseDelims = "。！？!?；;，,\n：:"
	spans := make([]roomReplyClauseSpan, 0, 4)
	start := 0
	for i, r := range text {
		if strings.ContainsRune(clauseDelims, r) {
			if i > start {
				spans = append(spans, roomReplyClauseSpan{start: start, end: i})
			}
			start = i + utf8.RuneLen(r)
		}
	}
	if start < len(text) {
		spans = append(spans, roomReplyClauseSpan{start: start, end: len(text)})
	}
	return spans
}

func roomReplyClauseIndexForPos(spans []roomReplyClauseSpan, pos int) int {
	for i, span := range spans {
		if pos < span.end {
			return i
		}
	}
	return len(spans) - 1
}

// roomReplyMatchIsReviewRequest reports whether a request match asks only for a
// look/confirmation (a review or acceptance request) rather than a strong
// handoff or repair action.
func roomReplyMatchIsReviewRequest(match string) bool {
	for _, strong := range []string{"接手", "接一下", "支援", "兜底", "顶一下", "处理", "解决", "修改", "修", "改", "查"} {
		if strings.Contains(match, strong) {
			return false
		}
	}
	for _, review := range []string{"看一下", "看下", "看看", "看", "确认", "验收"} {
		if strings.Contains(match, review) {
			return true
		}
	}
	return false
}

// roomReplyMatchIsAcceptanceAfterDelivery rejects a review/confirm request that
// directly follows a completed-delivery clause with no problem or contrast
// context in between. The clause holding the request itself is checked too, so
// "改好了你看一下" is treated the same as "改好了，你看一下".
func roomReplyMatchIsAcceptanceAfterDelivery(text string, start, end int, spans []roomReplyClauseSpan) bool {
	if len(spans) == 0 || !roomReplyMatchIsReviewRequest(text[start:end]) {
		return false
	}
	idx := roomReplyClauseIndexForPos(spans, start)
	if idx < 0 {
		return false
	}
	if idx >= 0 {
		prefixEnd := start
		if prefixEnd < spans[idx].start {
			prefixEnd = spans[idx].start
		}
		clausePrefix := text[spans[idx].start:prefixEnd]
		// A nominalized result ("已经改好的部分你帮忙看一下") describes the
		// object of the request, not a completed delivery.
		if !strings.Contains(clausePrefix, "的") && roomClauseHasDeliveryResult(text[spans[idx].start:spans[idx].end]) {
			return true
		}
	}
	for i := idx - 1; i >= 0; i-- {
		clause := text[spans[i].start:spans[i].end]
		if roomClauseIsProblemContext(clause) {
			return false
		}
		if roomClauseHasDeliveryResult(clause) {
			return true
		}
	}
	return false
}

// roomClauseIsProblemContext identifies clauses that report an unresolved
// problem or contrast against a previous result. Such clauses are context for
// a help request, not evidence that the task was delivered.
func roomClauseIsProblemContext(clause string) bool {
	for _, marker := range []string{
		"但", "不过", "可是", "然而", "却",
		"卡住", "不行", "复现", "报错", "错误", "异常", "失败", "担心",
		"搞不定", "还是", "另一个", "又出来", "又出现", "没解决", "未解决",
		"没修好", "无法", "不能", "有问题", "出问题", "挂了", "崩了", "超时",
		"还没", "仍在", "依然", "不通过",
	} {
		if strings.Contains(clause, marker) {
			return true
		}
	}
	return false
}

// roomClauseDeliveryWordRe covers grammatical completion/aspect markers
// (已/了/过) plus common delivery result words. It is applied per clause, never
// to the whole reply.
var roomClauseDeliveryWordRe = regexp.MustCompile(`已经|已|完成|搞定|改好|修好|弄好|做好|写完|弄完|做完|改完|修完|处理完|恢复正常|没问题|可以了|好了|修复|解决|部署|通过|恢复|成功|正常|了|过`)

// roomClauseHasDeliveryResult reports whether a clause asserts a completed
// delivery. Nominalized results ("改好了的部分") do not count, and problem or
// contrast clauses do not count even when they contain 了/已经.
func roomClauseHasDeliveryResult(clause string) bool {
	if roomClauseIsProblemContext(clause) {
		return false
	}
	for _, loc := range roomClauseDeliveryWordRe.FindAllStringIndex(clause, -1) {
		word := clause[loc[0]:loc[1]]
		if roomClauseDeliveryOccurrenceIsNominalized(clause, loc[1]) {
			continue
		}
		if word == "已" && loc[0] > 0 {
			if prev, _ := utf8.DecodeLastRuneInString(clause[:loc[0]]); prev == '而' {
				continue
			}
		}
		if (word == "正常" || word == "成功") && loc[0] > 0 {
			if prev, _ := utf8.DecodeLastRuneInString(clause[:loc[0]]); prev == '不' || prev == '未' {
				continue
			}
		}
		if word == "过" {
			if loc[0] > 0 {
				if prev, _ := utf8.DecodeLastRuneInString(clause[:loc[0]]); strings.ContainsRune("不通经超", prev) {
					continue
				}
			}
			rest := clause[loc[1]:]
			if strings.HasPrefix(rest, "去") || strings.HasPrefix(rest, "来") {
				continue
			}
		}
		return true
	}
	return false
}

func roomClauseDeliveryOccurrenceIsNominalized(clause string, end int) bool {
	rest := clause[end:]
	if strings.HasPrefix(rest, "了") {
		rest = rest[len("了"):]
	}
	if strings.HasPrefix(rest, "的") {
		return true
	}
	// "已经改好的部分": the delivery marker and its short verb phrase modify a
	// noun before 的, so they do not assert a completed delivery on their own.
	if idx := strings.Index(rest, "的"); idx >= 0 && utf8.RuneCountInString(rest[:idx]) <= 4 {
		return true
	}
	return false
}

// roomReplyHelpMatchAllowed rejects negated, past-tense/declarative and
// relative-clause uses such as "不需要你帮忙", "我已经让某人接手了" or
// "帮我改的那个缓存问题已经修复".
func roomReplyHelpMatchAllowed(text string, start, end int) bool {
	prefix := strings.TrimRight(text[:start], " \t\r\n，,。；;：:、")
	for _, marker := range []string{
		"不", "没", "没有", "未", "无需", "不用", "不必", "不要", "并不", "并没有",
		"不需要", "没必要", "不用你", "不必你",
	} {
		if strings.HasSuffix(prefix, marker) {
			return false
		}
	}
	for _, marker := range []string{
		"已经", "已", "刚才", "刚刚", "之前", "上次", "曾经", "是",
	} {
		if strings.HasSuffix(prefix, marker) {
			return false
		}
	}

	// Same-clause context: negation or past markers earlier in this clause also
	// rule out a request (e.g. "目前不需要你帮忙", "不需要你帮忙").
	// Patterns may include the leading clause delimiter in the match, so skip it
	// before locating the phrase and its clause boundaries. Markers in earlier
	// clauses are problem context ("已经卡住了，你帮忙看一下").
	const clauseDelims = "。！？!?；;，,\n：:"
	phraseStart := start
	if phraseStart < end {
		r, size := utf8.DecodeRuneInString(text[phraseStart:])
		if strings.ContainsRune("，,。；;！!？? \t\r\n", r) {
			phraseStart += size
		}
	}
	clauseStart := 0
	if idx := strings.LastIndexAny(text[:phraseStart], clauseDelims); idx >= 0 {
		_, size := utf8.DecodeRuneInString(text[idx:])
		clauseStart = idx + size
	}
	clauseEnd := len(text)
	if idx := strings.IndexAny(text[clauseStart:], clauseDelims); idx >= 0 {
		clauseEnd = clauseStart + idx
	}
	if clauseEnd < end {
		clauseEnd = end
	}
	clausePrefix := strings.TrimSpace(text[clauseStart:phraseStart])
	clause := text[clauseStart:clauseEnd]
	for _, marker := range []string{
		"不需要", "不用", "不必", "无需", "没必要", "没有必要", "不要", "不能", "无法",
	} {
		if strings.Contains(clausePrefix, marker) {
			return false
		}
	}
	// Any past/completion marker in the same clause turns the phrase into a
	// declarative report ("已经修复", "之前…", "刚才…") rather than a request.
	// "已" is checked as "已经/现已" so words like "而已" do not over-match;
	// the tighter prefix check above still catches "已让…".
	contextClause := clause
	if phraseStart < clauseEnd {
		if r, _ := utf8.DecodeRuneInString(text[phraseStart:]); r == '的' {
			// Text before a nominalizer ("已经改好的部分你帮忙看一下")
			// describes the object of the request, not a past-tense report.
			contextClause = text[phraseStart:clauseEnd]
		}
	}
	for _, marker := range []string{
		"已经", "现已", "刚才", "刚刚", "之前", "上次", "曾经",
	} {
		if strings.Contains(contextClause, marker) {
			return false
		}
	}

	// Reject declarative/relative/completed continuations right after the match
	// in the same clause: "你接手前…", "帮我改的那个…", "帮忙处理好了…",
	// "让后端帮忙查了一下…", "需要帮忙的事项…".
	remainder := strings.TrimSpace(text[end:clauseEnd])
	if remainder != "" {
		if strings.ContainsAny(remainder, "了过") {
			return false
		}
		if strings.HasPrefix(remainder, "的") ||
			strings.HasPrefix(remainder, "后") ||
			strings.HasPrefix(remainder, "前") ||
			strings.HasPrefix(remainder, "时") ||
			strings.HasPrefix(remainder, "完") {
			return false
		}
		// Asking the user to review/confirm the result is acceptance, not a
		// request to a standby ("改好了，你看一下效果。" / "你帮忙看看效果。").
		if strings.Contains(remainder, "效果") {
			return false
		}
		// A past-tense narrative such as "帮忙看下日志发现是超时" is a report,
		// not an imperative request.
		if strings.Contains(remainder, "发现") {
			return false
		}
		runes := []rune(remainder)
		if len(runes) > 4 {
			runes = runes[:4]
		}
		if strings.Contains(string(runes), "的") {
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
