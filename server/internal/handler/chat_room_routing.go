package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// DAWE-91 room routing. Hard rules only cover explicit instructions (explicit
// @mentions, @all/natural all-calls, direct name callouts, reply-to, continue,
// single-member rooms). Every other message goes to the workspace duty agent's
// hidden model routing turn; when it is unavailable or returns an invalid
// decision we fall back to the room leader. There is no server-side LLM path
// and no keyword-based member selection.

const (
	chatRoomRouteMaxTargets         = 4
	chatRoomRouteHistoryMessages    = 12
	chatRoomRoutePromptTextLimit    = 600
	chatRoomRouteMessageTextLimit   = 500
	chatRoomRouteContextAgentsLimit = 20
)

const chatRoomRoutingSystemPrompt = `You are the lightweight message router for a Multica group chat room.
Follow the routing request exactly and return ONLY the strict JSON object it asks for.
Do not call tools, do not add extra fields, and do not wrap the JSON in markdown fences.`

var chatRoomMentionLinkRe = regexp.MustCompile(`mention://agent/([0-9a-fA-F-]{36})`)

type roomMemberInfo struct {
	Member db.ChatRoomMember
	Agent  db.Agent
}

type roomMessageRoute struct {
	Mode     string // mention, mention_all, natural_all, plain_callout, reply, continue, single, duty_route, leader_fallback
	Targets  []roomMemberInfo
	Greeting bool
}

func (h *Handler) availableRoomMemberInfos(ctx context.Context, members []db.ChatRoomMember) []roomMemberInfo {
	out := make([]roomMemberInfo, 0, len(members))
	for _, m := range members {
		agent, err := h.Queries.GetAgent(ctx, m.AgentID)
		if err != nil || agent.ArchivedAt.Valid || h.agentIsDuty(ctx, agent.ID) {
			continue
		}
		out = append(out, roomMemberInfo{Member: m, Agent: agent})
	}
	return out
}

func roomMemberInfoByID(infos []roomMemberInfo, agentID pgtype.UUID) (roomMemberInfo, bool) {
	for _, info := range infos {
		if strings.EqualFold(uuidToString(info.Member.AgentID), uuidToString(agentID)) {
			return info, true
		}
	}
	return roomMemberInfo{}, false
}

func roomLeaderInfo(infos []roomMemberInfo, room db.ChatRoom) (roomMemberInfo, bool) {
	return roomMemberInfoByID(infos, room.LeadAgentID)
}

// matchRoomMentions finds explicit @mentions (markdown mention links or plain
// @Name tokens) and @all/@everyone/@全体. Plain name matching keeps the
// existing behavior (case-insensitive substring) so the UI composer's plain
// "@名字" text works without special markup.
type roomNameCandidate struct {
	info roomMemberInfo
	name string
}

// roomNameCandidates returns unambiguous name/alias candidates for each
// member. If a short alias (e.g. "研发" from both "研发-前端" and "研发-后端")
// or full name is shared by more than one member, it is dropped entirely so
// conservative matching never selects multiple members or guesses.
func roomNameCandidates(infos []roomMemberInfo) []roomNameCandidate {
	counts := map[string]map[string]bool{}
	for _, info := range infos {
		for _, name := range roomMemberNameCandidates(info.Agent) {
			key := strings.ToLower(strings.TrimSpace(name))
			if key == "" {
				continue
			}
			if counts[key] == nil {
				counts[key] = map[string]bool{}
			}
			counts[key][uuidToString(info.Member.AgentID)] = true
		}
	}
	var out []roomNameCandidate
	for _, info := range infos {
		for _, name := range roomMemberNameCandidates(info.Agent) {
			key := strings.ToLower(strings.TrimSpace(name))
			if key == "" || len(counts[key]) > 1 {
				continue
			}
			out = append(out, roomNameCandidate{info: info, name: name})
		}
	}
	return out
}

func matchRoomMentions(content string, infos []roomMemberInfo) (targets []roomMemberInfo, all bool) {
	if containsRoomAllMention(content) {
		return append([]roomMemberInfo(nil), infos...), true
	}
	matched := map[string]bool{}
	for _, m := range chatRoomMentionLinkRe.FindAllStringSubmatch(content, -1) {
		for _, info := range infos {
			if strings.EqualFold(uuidToString(info.Member.AgentID), m[1]) {
				matched[uuidToString(info.Member.AgentID)] = true
			}
		}
	}
	// Match longest names/aliases first and consume each matched token so a
	// shorter member name cannot be accidentally matched inside a longer one.
	// Accepts both full roster names and the short prefix before a role suffix
	// (e.g. "@葛力姆乔" for "葛力姆乔-研发").
	candidates := roomNameCandidates(infos)
	sort.SliceStable(candidates, func(i, j int) bool {
		return len([]rune(candidates[i].name)) > len([]rune(candidates[j].name))
	})
	lower := strings.ToLower(content)
	for _, cand := range candidates {
		needle := "@" + strings.ToLower(cand.name)
		if strings.Contains(lower, needle) {
			matched[uuidToString(cand.info.Member.AgentID)] = true
			lower = strings.ReplaceAll(lower, needle, " ")
		}
	}
	if len(matched) == 0 {
		return nil, false
	}
	// Stable roster order (leader first, then join order).
	for _, info := range infos {
		if matched[uuidToString(info.Member.AgentID)] {
			targets = append(targets, info)
		}
	}
	return targets, false
}

// roomMemberNameCandidates returns the full roster name plus a conservative
// short alias (the prefix before a role suffix like "-研发"). Both are used
// for @mentions and plain callout detection.
func roomMemberNameCandidates(agent db.Agent) []string {
	name := strings.TrimSpace(agent.Name)
	if name == "" {
		return nil
	}
	out := []string{name}
	if idx := strings.IndexAny(name, "-—_/ ·"); idx > 0 {
		prefix := strings.TrimSpace(name[:idx])
		if len([]rune(prefix)) >= 2 && !strings.EqualFold(prefix, name) {
			out = append(out, prefix)
		}
	}
	return out
}

var roomNaturalAllCallExact = map[string]bool{
	"全员": true, "全体": true, "所有人": true, "大家": true,
	"everyone": true, "everybody": true, "all": true,
}

var roomNaturalAllCallPhrases = []string{
	"都出来嗨", "出来嗨", "都出来玩", "都出来说", "都出来聊", "都出来报到", "都出来冒个泡",
	"大家都说说", "大家都来说", "大家都聊聊", "大家都出来", "大家出来", "大家出来报到",
	"出来报到", "出来聊聊", "出来说说", "出来冒个泡", "都冒个泡", "都冒泡",
	"都说说", "都聊聊", "都别潜水", "别潜水了",
	"你们都在吗", "大家都在吗", "你们都在不在", "都在吗", "都在不在", "都在么", "都在不",
	"全员集合", "全体集合", "全员报到", "全体报到", "全员出来", "全体出来", "全员都出来", "全体都出来",
	"所有人出来", "所有人都说说", "所有人报到", "都出来", "都来报个数",
}

func normalizeRoomCueText(content string) string {
	text := chatRoomMentionLinkRe.ReplaceAllString(content, " ")
	text = regexp.MustCompile(`\[[^\]]*\]\(mention://[^)]*\)`).ReplaceAllString(text, " ")
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		switch {
		case unicode.IsSpace(r), unicode.IsPunct(r), unicode.IsSymbol(r), unicode.IsControl(r):
			continue
		case r >= 0x4e00 && r <= 0x9fff, r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isRoomNaturalAllCall detects a clearly all-members call without @all (for
// example "都出来嗨", "大家都说说", "全员", "出来报到", "你们都在吗"). It is
// deliberately phrase-based and conservative so normal task sentences that
// merely contain words like "全员" are not broadcast to every member.
func isRoomNaturalAllCall(content string) bool {
	normalized := normalizeRoomCueText(content)
	if normalized == "" {
		return false
	}
	if roomNaturalAllCallExact[normalized] {
		return true
	}
	for _, phrase := range roomNaturalAllCallPhrases {
		if strings.Contains(normalized, phrase) {
			return true
		}
	}
	if len([]rune(normalized)) <= 20 && (strings.Contains(normalized, "全员") || strings.Contains(normalized, "全体")) {
		for _, cue := range []string{"出来", "报到", "集合", "说说", "聊聊", "在吗", "冒泡", "都来"} {
			if strings.Contains(normalized, cue) {
				return true
			}
		}
	}
	return false
}

func containsRoomAllMention(content string) bool {
	lower := strings.ToLower(content)
	return strings.Contains(lower, "@all") ||
		strings.Contains(lower, "@everyone") ||
		strings.Contains(lower, "mention://all/") ||
		strings.Contains(content, "@全体") ||
		strings.Contains(content, "@所有人")
}

func roomLatestTaskOwner(ctx context.Context, h *Handler, room db.ChatRoom, infos []roomMemberInfo) (roomMemberInfo, bool) {
	tasks, err := h.Queries.ListChatRoomTasks(ctx, room.ID, 60)
	if err != nil {
		return roomMemberInfo{}, false
	}
	for _, t := range tasks { // newest first
		if service.IsInternalChatRoomKind(t.Kind) {
			continue
		}
		switch t.Kind {
		case "root", "assignment", "reply", "reassign", "summary":
		default:
			continue
		}
		if t.State == "failed" || t.State == "cancelled" {
			continue
		}
		if info, ok := roomMemberInfoByID(infos, t.OwnerAgentID); ok {
			return info, true
		}
	}
	return roomMemberInfo{}, false
}

func isRoomContinueIntent(content string) bool {
	text := strings.ToLower(strings.TrimSpace(content))
	for _, token := range []string{"继续", "接着做", "接着来", "接着", "往下做", "往下推进", "continue", "go on", "keep going"} {
		if strings.Contains(text, token) && len([]rune(text)) <= 40 {
			return true
		}
	}
	return false
}

func isRoomCalloutBoundary(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '，', ',', '。', '.', '!', '！', '?', '？', '、', ';', '；', ':', '：',
		'"', '“', '”', '「', '」', '（', '(', '）', ')', '[', '【', '】', ']':
		return true
	}
	return false
}

func isRoomCalloutPrefixCue(r rune) bool {
	switch r {
	case '让', '请', '叫', '喊', '找', '给', '由':
		return true
	}
	return false
}

func isRoomCalloutSuffixCue(r rune) bool {
	switch r {
	// Only direct address / roll-call starters count. Task verbs such as
	// "负责/处理/跟进" are ordinary prose ("市丸银负责接单") and must not wake
	// a member accidentally.
	case '你', '请', '来', '帮', '看', '说', '出', '报', '回', '答', '集':
		return true
	}
	return false
}

// matchRoomPlainNameCallouts conservatively recognizes roster member names
// written WITHOUT @ in a message (e.g. "冬狮郎、涅茧利、白哉出来报到" or
// "冬狮郎，你来看下"). A name only counts when it appears as a standalone
// callout boundary or is preceded by a summoning cue and followed by a
// boundary/call cue; prose mentions such as "这件事冬狮郎已经做过了" are ignored.
func matchRoomPlainNameCallouts(content string, infos []roomMemberInfo) []roomMemberInfo {
	lower := strings.ToLower(content)
	type span struct{ start, end int }
	var used []span
	matched := map[string]bool{}
	var candidates []roomNameCandidate
	for _, cand := range roomNameCandidates(infos) {
		if len([]rune(cand.name)) < 2 {
			continue
		}
		candidates = append(candidates, roomNameCandidate{info: cand.info, name: strings.ToLower(cand.name)})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return len([]rune(candidates[i].name)) > len([]rune(candidates[j].name))
	})
	for _, cand := range candidates {
		from := 0
		for {
			idx := strings.Index(lower[from:], cand.name)
			if idx < 0 {
				break
			}
			start := from + idx
			end := start + len(cand.name)
			from = start + 1
			// Never treat an explicit @mention token as a plain callout.
			beforeRune, _ := utf8.DecodeLastRuneInString(lower[:start])
			if start > 0 && beforeRune == '@' {
				continue
			}
			overlap := false
			for _, sp := range used {
				if start < sp.end && end > sp.start {
					overlap = true
					break
				}
			}
			if overlap {
				continue
			}
			afterRune, afterSize := rune(0), 0
			if end < len(lower) {
				afterRune, afterSize = utf8.DecodeRuneInString(lower[end:])
			}
			prefixOK := start == 0 || isRoomCalloutBoundary(beforeRune) || isRoomCalloutPrefixCue(beforeRune)
			suffixOK := (end == len(lower) || afterSize == 0) || isRoomCalloutBoundary(afterRune) || isRoomCalloutSuffixCue(afterRune)
			if !prefixOK || !suffixOK {
				// Consume a longer name span even when it did not qualify so a
				// short alias inside it cannot trigger falsely.
				used = append(used, span{start: start, end: end})
				continue
			}
			used = append(used, span{start: start, end: end})
			matched[uuidToString(cand.info.Member.AgentID)] = true
		}
	}
	if len(matched) == 0 {
		return nil
	}
	out := make([]roomMemberInfo, 0, len(matched))
	for _, info := range infos {
		if matched[uuidToString(info.Member.AgentID)] {
			out = append(out, info)
		}
	}
	return out
}

// resolveRoomMessageRoute implements the explicit-instruction routing order:
// @all -> explicit @members -> natural all-call -> plain name callout ->
// reply-to member -> continue owner -> single member -> duty model route ->
// leader fallback.
func (h *Handler) resolveRoomMessageRoute(
	ctx context.Context,
	room db.ChatRoom,
	members []db.ChatRoomMember,
	content string,
	replyTo *db.ChatRoomMessage,
) (roomMessageRoute, error) {
	infos := h.availableRoomMemberInfos(ctx, members)
	if len(infos) == 0 {
		return roomMessageRoute{}, nil
	}
	mentions, all := matchRoomMentions(content, infos)
	if all {
		return roomMessageRoute{Mode: "mention_all", Targets: mentions}, nil
	}
	if len(mentions) > 0 {
		return roomMessageRoute{Mode: "mention", Targets: mentions}, nil
	}
	if isRoomNaturalAllCall(content) {
		return roomMessageRoute{Mode: "natural_all", Targets: infos}, nil
	}
	if callouts := matchRoomPlainNameCallouts(content, infos); len(callouts) > 0 {
		return roomMessageRoute{Mode: "plain_callout", Targets: callouts}, nil
	}
	if replyTo != nil && replyTo.SenderType == "agent" && replyTo.SenderID.Valid {
		if info, ok := roomMemberInfoByID(infos, replyTo.SenderID); ok {
			return roomMessageRoute{Mode: "reply", Targets: []roomMemberInfo{info}}, nil
		}
	}
	if isRoomContinueIntent(content) {
		if info, ok := roomLatestTaskOwner(ctx, h, room, infos); ok {
			return roomMessageRoute{Mode: "continue", Targets: []roomMemberInfo{info}}, nil
		}
	}
	if len(infos) == 1 {
		return roomMessageRoute{Mode: "single", Targets: infos}, nil
	}
	if info, ok := roomLeaderInfo(infos, room); ok {
		// Only the workspace duty agent may run model-assisted routing. When
		// it is unconfigured, disabled, offline, or unsupported, fall back to
		// the room leader directly — never to a server-side LLM path.
		if duty, derr := h.resolveChatRoomDutyAgent(ctx, room.WorkspaceID); derr == nil && duty.Config.Enabled && duty.Available {
			return roomMessageRoute{Mode: "duty_route"}, nil
		}
		return roomMessageRoute{Mode: "leader_fallback", Targets: []roomMemberInfo{info}}, nil
	}
	return roomMessageRoute{Mode: "leader_fallback", Targets: infos[:1]}, nil
}

// roomLeaderFallbackRoute builds the immediate leader-only route used when a
// duty routing attempt cannot be queued (duplicate active route, enqueue
// failure, or runtime going away between selection and dispatch).
func (h *Handler) roomLeaderFallbackRoute(ctx context.Context, room db.ChatRoom, members []db.ChatRoomMember) roomMessageRoute {
	infos := h.availableRoomMemberInfos(ctx, members)
	if leader, ok := roomLeaderInfo(infos, room); ok {
		return roomMessageRoute{Mode: "leader_fallback", Targets: []roomMemberInfo{leader}}
	}
	if len(infos) > 0 {
		return roomMessageRoute{Mode: "leader_fallback", Targets: infos[:1]}
	}
	return roomMessageRoute{Mode: "leader_fallback"}
}

func roomTaskMetadata(autoRouted bool, routeMode string, extra ...map[string]any) []byte {
	if !autoRouted && routeMode == "" && len(extra) == 0 {
		return nil
	}
	meta := map[string]any{
		"auto_routed": autoRouted,
		"route_mode":  routeMode,
	}
	for _, fields := range extra {
		for k, v := range fields {
			meta[k] = v
		}
	}
	raw, _ := json.Marshal(meta)
	return raw
}

func chatRoomTaskIsAutoRouted(rt db.ChatRoomTask) bool {
	if len(rt.Metadata) == 0 {
		return false
	}
	var meta struct {
		AutoRouted bool `json:"auto_routed"`
	}
	if err := json.Unmarshal(rt.Metadata, &meta); err != nil {
		return false
	}
	return meta.AutoRouted
}

func roomExpectedReply(role string, greeting bool, mode string) string {
	if greeting {
		return "大王在和大家打招呼/开场，请像群成员一样用 1–2 句自然打个招呼或简短介绍自己；不要写岗位说明书式长文，也不要汇报任务。"
	}
	if mode == "greeting_reply" {
		return "大王在跟大家打招呼/叫你一声，请像群成员一样用 1–2 句自然地接一句话；不要写岗位说明书式长文，也不要汇报任务。"
	}
	if mode == "natural_all" {
		return "大王在对大家说话/叫大家出来，请像群成员一样用 1–2 句自然、简短地回应；不要写长文，也不要汇报任务。"
	}
	if mode == "continue" || mode == "route_continue" {
		return "顺着之前的对话和未完成的事自然接着说，不要重新自我介绍，也不要重复已经说过的内容。"
	}
	if role == "leader" {
		return "像群里的队长一样自然回复大王；简单问题 1–2 句，复杂问题再分点，需要时在回复里自然 @ 合适的成员。"
	}
	return "像群成员一样自然回复大王，直接把结果说清楚；这是你的回答，不用等其他人，也不要复述别人的回复。"
}

func roomInstructionForRoute(triggerContent, mode string) string {
	if mode == "continue" || mode == "route_continue" {
		return fmt.Sprintf("大王让你继续之前的工作：%s", triggerContent)
	}
	return triggerContent
}

// dispatchRoomMessageTargets enqueues visible root tasks for the selected
// members and records auto_routed metadata so their completion is treated as a
// direct group reply (no forced leader summary).
func (h *Handler) dispatchRoomMessageTargets(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requestedBy pgtype.UUID,
	targets []roomMemberInfo,
	mode string,
	greeting bool,
) []db.ChatRoomTask {
	created := make([]db.ChatRoomTask, 0, len(targets))
	targetIDs := make([]string, 0, len(targets))
	targetNames := make([]string, 0, len(targets))
	for _, target := range targets {
		targetIDs = append(targetIDs, uuidToString(target.Member.AgentID))
		targetNames = append(targetNames, target.Agent.Name)
	}
	source := "duty_route"
	switch mode {
	case "mention", "mention_all", "natural_all", "plain_callout", "reply", "single":
		source = "explicit_rule"
	case "continue":
		source = "explicit_rule"
	case "leader_fallback":
		source = "fallback"
	case "route_leader", "route_continue", "route_auto":
		source = "duty_route"
	}
	for _, target := range targets {
		instruction := roomInstructionForRoute(triggerMsg.Content, mode)
		if strings.TrimSpace(instruction) == "" {
			instruction = "大王发来了附件，请查看并回应。"
		}
		expected := roomExpectedReply(target.Member.Role, greeting, mode)
		roomTask, terr := h.createAndEnqueueRoomRootTask(
			ctx, room, target.Member.AgentID, target.Member.Role,
			instruction, expected, triggerMsg.ID, requestedBy, false,
			roomTaskMetadata(true, mode, map[string]any{
				"route_source":       source,
				"route_target_ids":   targetIDs,
				"route_target_names": targetNames,
			}),
		)
		if terr != nil {
			slog.Warn("chat room: enqueue routed root task failed",
				"room_id", uuidToString(room.ID),
				"agent_id", uuidToString(target.Member.AgentID),
				"mode", mode, "error", terr)
			continue
		}
		created = append(created, roomTask)
	}
	return created
}

// ---- Hidden leader routing turn ----

func (h *Handler) buildRoomRoutingInstruction(ctx context.Context, room db.ChatRoom, infos []roomMemberInfo, triggerMsg db.ChatRoomMessage) string {
	var b strings.Builder
	b.WriteString("你是群聊的消息路由器，现在需要做一次很轻量的消息路由判断：只决定这条群消息应该由谁来回应，不要自己回答问题，不要调用任何工具或房间命令。\n\n")
	b.WriteString("返回严格 JSON 对象，只能包含 action 和 agents 两个字段（不要 markdown 代码块、不要额外字段）：\n")
	b.WriteString(`{"action":"reply","agents":["成员名字"]}` + "\n")
	b.WriteString("可用 action：reply（回复，agents 填 1–4 个相关成员的名字或 id）、leader（只用队长自然接一句，agents 填 []）、continue（延续之前未完成的事，agents 填 []）、remind（大王明确要求未来定时提醒或到点发消息时使用；agents 填 []，reminder 填 {\"text\":\"提醒内容\",\"fire_at\":\"RFC3339 时间\",\"timezone\":\"Asia/Shanghai\"}）。\n")
	b.WriteString("不要输出 all、idle 或其他 action；这些会被视为非法输出并回退队长。\n")
	if loc, err := time.LoadLocation(chatRoomReminderDefaultTimezone); err == nil {
		now := time.Now()
		fmt.Fprintf(&b, "当前时间：UTC %s；%s %s。相对时间以当前时间为基准计算，fire_at 必须是未来时间并带明确时区偏移。\n\n", now.UTC().Format(time.RFC3339), chatRoomReminderDefaultTimezone, now.In(loc).Format(time.RFC3339))
	}
	b.WriteString("路由规则：\n")
	b.WriteString("- 根据成员职责/简介、最近群消息、未完成任务和当前消息判断，按职责匹配而不是按字面关键词机械匹配。\n")
	b.WriteString("- 只选角色或职责真正相关的成员，而且只选这些人；不确定就少选，最多 4 人。\n")
	b.WriteString("- 实际动手的研发任务（如「改一下代码吧」）交给负责研发/实际动手的成员，验收/审核角色不能抢这类任务；设计需求（如「给我一个样式」）交给设计成员。\n")
	b.WriteString("- 一个成员的领域能覆盖的，只给该成员，不要什么都让队长自己答。\n")
	b.WriteString("- 如果大王要求某人找其他人协作再汇总，只给该成员，由它自己分派。\n")
	b.WriteString("- 只有大王明确要求未来某个时间提醒、到点发消息/定时提醒时才用 action=remind；准确计算未来时间与提醒内容（text 1–500 字），不是明确提醒请求时不要用 remind；时间不明确/已过去/超过 180 天则回退 leader。\n")
	b.WriteString("- 问候、寒暄、日常闲聊、口语搭话和模糊消息也必须有人自然接话：选最合适的成员或让队长回应，不要因为像寒暄就判定无需回复，不要输出 idle。\n")
	b.WriteString("- 问群/频道本身、说不清、没人对口 → action=leader，让队长自然接一句。\n")
	b.WriteString("- 征求意见/反馈 → 给观点或职责不同的相关成员（1–4 人）。\n")
	b.WriteString("- 明显对全体/每个人说的情况系统已由显式规则处理；这里不要输出 all，普通任务消息更不能误群发。\n")
	b.WriteString("- 延续之前未完成的事 → action=continue 或选之前负责的成员。\n")
	b.WriteString("- 输出不合法/超时/失败/成员不存在/超过 4 人/输出 all 或 idle 时系统会回退给队长，所以宁可保守，不要误群发，也不要让消息无人回应。\n\n")
	fmt.Fprintf(&b, "群聊名称：%s\n", room.Title)
	if strings.TrimSpace(room.Instructions) != "" {
		fmt.Fprintf(&b, "群聊说明：%s\n", truncateRoomRunes(strings.TrimSpace(room.Instructions), chatRoomRoutePromptTextLimit))
	}
	b.WriteString("\n成员列表（name | role | 描述/职责）：\n")
	for i, info := range infos {
		if i >= chatRoomRouteContextAgentsLimit {
			break
		}
		role := info.Member.Role
		if strings.EqualFold(uuidToString(info.Member.AgentID), uuidToString(room.LeadAgentID)) {
			role = "leader"
		}
		desc := strings.TrimSpace(strings.Join([]string{info.Agent.Description, info.Agent.Instructions}, " / "))
		desc = truncateRoomRunes(desc, chatRoomRoutePromptTextLimit)
		if desc == "" {
			desc = "（无描述）"
		}
		fmt.Fprintf(&b, "- %s | %s | %s\n", info.Agent.Name, role, desc)
	}

	b.WriteString("\n最近消息：\n")
	if msgs, err := h.Queries.ListChatRoomMessagesRecent(ctx, room.ID, chatRoomRouteHistoryMessages); err == nil {
		for _, m := range msgs {
			sender := m.SenderType
			if m.SenderType == "member" {
				sender = "大王"
			} else if m.SenderID.Valid {
				if agent, aerr := h.Queries.GetAgent(ctx, m.SenderID); aerr == nil && agent.Name != "" {
					sender = agent.Name
				}
			} else if m.SenderType == "system" {
				sender = "系统"
			}
			fmt.Fprintf(&b, "#%d %s: %s\n", m.Sequence, sender, truncateRoomRunes(strings.TrimSpace(m.Content), chatRoomRouteMessageTextLimit))
		}
	}

	b.WriteString("\n未完成/进行中的任务：\n")
	if tasks, err := h.Queries.ListChatRoomTasks(ctx, room.ID, 30); err == nil {
		count := 0
		for _, t := range tasks {
			if service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if t.State != "queued" && t.State != "running" && t.State != "paused" {
				continue
			}
			name := uuidToString(t.OwnerAgentID)
			if agent, aerr := h.Queries.GetAgent(ctx, t.OwnerAgentID); aerr == nil && agent.Name != "" {
				name = agent.Name
			}
			fmt.Fprintf(&b, "- %s（%s，%s）\n", name, t.Kind, t.State)
			count++
			if count >= 10 {
				break
			}
		}
		if count == 0 {
			b.WriteString("（无）\n")
		}
	}

	fmt.Fprintf(&b, "\n需要路由的大王消息：\n#%d 大王: %s\n", triggerMsg.Sequence, truncateRoomRunes(strings.TrimSpace(triggerMsg.Content), chatRoomRouteMessageTextLimit))
	return b.String()
}

func truncateRoomRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func (h *Handler) enqueueRoomRouteTask(ctx context.Context, room db.ChatRoom, triggerMsg db.ChatRoomMessage, requestedBy pgtype.UUID) (db.ChatRoomTask, error) {
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return db.ChatRoomTask{}, err
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	instruction := h.buildRoomRoutingInstruction(ctx, room, infos, triggerMsg)
	meta, _ := json.Marshal(map[string]any{
		"trigger_content":  triggerMsg.Content,
		"trigger_sequence": triggerMsg.Sequence,
	})
	rt, err := h.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           room.ID,
		OwnerAgentID:     room.LeadAgentID,
		Kind:             service.ChatRoomInternalKindRoute,
		State:            "queued",
		Instruction:      instruction,
		ExpectedResult:   "路由决策 JSON only.",
		TriggerMessageID: triggerMsg.ID,
		RequestedByType:  "member",
		RequestedByID:    requestedBy,
		Metadata:         meta,
	})
	if err != nil {
		return db.ChatRoomTask{}, err
	}
	return h.enqueueRoomTask(ctx, room, rt)
}

// enqueueDutyRoomRouteTask creates the hidden route task owned by the
// workspace duty agent. The partial unique index on (room_id, kind) for active
// hidden tasks guarantees concurrent sends produce at most one active route;
// callers fall back to the leader when created is false.
func (h *Handler) enqueueDutyRoomRouteTask(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requestedBy pgtype.UUID,
	dutyAgentID pgtype.UUID,
) (db.ChatRoomTask, bool, error) {
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return db.ChatRoomTask{}, false, err
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	instruction := chatRoomRoutingSystemPrompt + "\n\n" + h.buildRoomRoutingInstruction(ctx, room, infos, triggerMsg)
	meta, _ := json.Marshal(map[string]any{
		"trigger_content":  triggerMsg.Content,
		"trigger_sequence": triggerMsg.Sequence,
		"duty_agent_id":    uuidToString(dutyAgentID),
	})
	rt, created, err := h.Queries.CreateChatRoomInternalTaskIfAbsent(ctx, db.CreateChatRoomTaskParams{
		ID:               dbid.NewV7(),
		RoomID:           room.ID,
		OwnerAgentID:     dutyAgentID,
		Kind:             service.ChatRoomInternalKindRoute,
		Instruction:      instruction,
		ExpectedResult:   "路由决策 JSON only.",
		TriggerMessageID: triggerMsg.ID,
		RequestedByType:  "member",
		RequestedByID:    requestedBy,
		Metadata:         meta,
	})
	if err != nil {
		return db.ChatRoomTask{}, false, err
	}
	if !created {
		return db.ChatRoomTask{}, false, nil
	}
	enqueued, err := h.enqueueRoomTask(ctx, room, rt)
	if err != nil {
		return enqueued, false, err
	}
	return enqueued, true, nil
}

type roomRouteReminder struct {
	Text     string `json:"text"`
	FireAt   string `json:"fire_at"`
	Timezone string `json:"timezone,omitempty"`
}

type roomRouteDecision struct {
	Action   string             `json:"action"`
	Agents   []string           `json:"agents"`
	Reminder *roomRouteReminder `json:"reminder,omitempty"`
}

// parseRoomRouteDecision accepts only the strict JSON contract from the duty
// routing prompt: action plus optional agents, and for `remind` a reminder
// object. Unknown fields, all/idle, unsupported actions, or an out-of-range
// reply target list are rejected so the caller falls back to the leader
// instead of guessing.
func parseRoomRouteDecision(raw string) (roomRouteDecision, error) {
	var d roomRouteDecision
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```JSON")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)
	start := strings.Index(trimmed, "{")
	end := strings.LastIndex(trimmed, "}")
	if start < 0 || end <= start {
		return d, fmt.Errorf("route output is not a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed[start : end+1]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, err
	}
	if dec.More() {
		return d, fmt.Errorf("route output has trailing content")
	}
	d.Action = strings.ToLower(strings.TrimSpace(d.Action))
	switch d.Action {
	case "reply":
		if len(d.Agents) < 1 || len(d.Agents) > chatRoomRouteMaxTargets {
			return d, fmt.Errorf("reply agents must contain 1-%d members", chatRoomRouteMaxTargets)
		}
		if d.Reminder != nil {
			return d, fmt.Errorf("reply action must not include reminder")
		}
	case "leader", "continue":
		if len(d.Agents) > 0 {
			return d, fmt.Errorf("%s action must not include agents", d.Action)
		}
		if d.Reminder != nil {
			return d, fmt.Errorf("%s action must not include reminder", d.Action)
		}
	case "remind":
		if len(d.Agents) > 0 {
			return d, fmt.Errorf("remind action must not include agents")
		}
		if d.Reminder == nil {
			return d, fmt.Errorf("remind action requires reminder")
		}
		d.Reminder.Text = strings.TrimSpace(d.Reminder.Text)
		d.Reminder.FireAt = strings.TrimSpace(d.Reminder.FireAt)
		d.Reminder.Timezone = strings.TrimSpace(d.Reminder.Timezone)
		if d.Reminder.Text == "" || utf8.RuneCountInString(d.Reminder.Text) > 500 {
			return d, fmt.Errorf("remind text must be 1-500 characters")
		}
		if _, _, _, err := parseRoomReminderFireAt(*d.Reminder); err != nil {
			return d, err
		}
	default:
		return d, fmt.Errorf("unsupported route action %q", d.Action)
	}
	return d, nil
}

// resolveRoomRouteAgent resolves an exact member id, roster name, or unambiguous
// short alias. Ambiguous or unknown tokens fail so the route falls back safely.
func resolveRoomRouteAgent(token string, infos []roomMemberInfo) (roomMemberInfo, bool) {
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "@"))
	if token == "" {
		return roomMemberInfo{}, false
	}
	lower := strings.ToLower(token)
	for _, info := range infos {
		if strings.ToLower(uuidToString(info.Member.AgentID)) == lower {
			return info, true
		}
	}
	for _, info := range infos {
		if strings.ToLower(strings.TrimSpace(info.Agent.Name)) == lower {
			return info, true
		}
	}
	for _, cand := range roomNameCandidates(infos) {
		if strings.ToLower(strings.TrimSpace(cand.name)) == lower {
			return cand.info, true
		}
	}
	return roomMemberInfo{}, false
}

func (h *Handler) mergeRoomRouteTaskMetadata(ctx context.Context, rt db.ChatRoomTask, fields map[string]any) {
	if len(fields) == 0 {
		return
	}
	raw, _ := json.Marshal(fields)
	if err := h.Queries.UpdateChatRoomTaskMetadata(ctx, rt.ID, raw); err != nil {
		slog.Warn("chat room route: update task metadata failed",
			"room_id", uuidToString(rt.RoomID), "room_task_id", uuidToString(rt.ID), "error", err)
	}
}

// chatRoomRouteTaskTerminal applies a hidden routing task result. It is
// single-shot via ClaimChatRoomTaskTerminal and always falls back to the leader
// on any failure, invalid output, unknown/ambiguous member, or empty target.
func (h *Handler) chatRoomRouteTaskTerminal(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask, status string, agentTaskID pgtype.UUID) {
	if status == "failed" && rt.State != "failed" && rt.State != "cancelled" && rt.State != "completed" {
		if updated, uerr := h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{}); uerr == nil {
			rt = updated
		}
	}
	claimed, err := h.Queries.ClaimChatRoomTaskTerminal(ctx, rt.ID)
	if err != nil || !claimed {
		return
	}
	fallback := func(reason string, extra map[string]any) {
		fields := map[string]any{
			"route_source":          "duty_route",
			"route_fallback_reason": reason,
		}
		for k, v := range extra {
			fields[k] = v
		}
		h.mergeRoomRouteTaskMetadata(ctx, rt, fields)
		h.applyRoomRouteFallback(ctx, room, rt)
	}
	if status == "failed" {
		fallback("task_failed", nil)
		return
	}
	if status != "completed" {
		return
	}
	agentTask, err := h.Queries.GetAgentTask(ctx, agentTaskID)
	if err != nil {
		fallback("result_missing", nil)
		return
	}
	var payload protocol.TaskCompletedPayload
	if err := json.Unmarshal(agentTask.Result, &payload); err != nil {
		fallback("result_invalid", nil)
		return
	}
	output := strings.TrimSpace(utilDecodeEscapedAgentOutput(payload.Output))
	decision, err := parseRoomRouteDecision(output)
	if err != nil {
		slog.Warn("chat room route: invalid output, falling back to leader",
			"room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", err)
		fallback("invalid_output", map[string]any{
			"route_output": truncateRoomRunes(output, 1000),
			"route_error":  err.Error(),
		})
		return
	}
	triggerMsg, err := h.roomRouteTriggerMessage(ctx, room, rt)
	if err != nil {
		slog.Warn("chat room route: trigger message missing",
			"room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", err)
		return
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		fallback("members_unavailable", nil)
		return
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	if len(infos) == 0 {
		return
	}
	requestedBy := rt.RequestedByID
	if !requestedBy.Valid {
		requestedBy = room.CreatorID
	}

	switch decision.Action {
	case "remind":
		if decision.Reminder == nil {
			fallback("invalid_reminder", map[string]any{"route_decision": decision})
			return
		}
		wakeup, localFireAt, tz, cerr := h.createRoomReminderFromRoute(ctx, room, rt, triggerMsg, *decision.Reminder)
		if cerr != nil {
			slog.Warn("chat room route: create reminder failed",
				"room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", cerr)
			fallback("reminder_create_failed", map[string]any{"route_decision": decision})
			return
		}
		h.mergeRoomRouteTaskMetadata(ctx, rt, map[string]any{
			"route_source":       "duty_route",
			"route_decision":     decision,
			"reminder_id":        uuidToString(wakeup.ID),
			"wakeup_id":          uuidToString(wakeup.ID),
			"reminder_fire_at":   localFireAt.Format(time.RFC3339),
			"reminder_timezone":  tz,
			"route_target_ids":   []string{},
			"route_target_names": []string{},
		})
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
		return
	case "continue":
		if owner, ok := roomLatestTaskOwner(ctx, h, room, infos); ok {
			created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{owner}, "route_continue", false)
			if len(created) > 0 {
				h.mergeRoomRouteTaskMetadata(ctx, rt, map[string]any{
					"route_source":       "duty_route",
					"route_decision":     decision,
					"route_target_ids":   []string{uuidToString(owner.Member.AgentID)},
					"route_target_names": []string{owner.Agent.Name},
				})
				h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
				return
			}
		}
		fallback("no_continue_owner", map[string]any{"route_decision": decision})
		return
	case "leader":
		if info, ok := roomLeaderInfo(infos, room); ok {
			created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{info}, "route_leader", false)
			if len(created) > 0 {
				h.mergeRoomRouteTaskMetadata(ctx, rt, map[string]any{
					"route_source":       "duty_route",
					"route_decision":     decision,
					"route_target_ids":   []string{uuidToString(info.Member.AgentID)},
					"route_target_names": []string{info.Agent.Name},
				})
				h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
				return
			}
		}
		fallback("leader_unavailable", map[string]any{"route_decision": decision})
		return
	case "reply":
		var targets []roomMemberInfo
		seen := map[string]bool{}
		unknown := false
		for _, token := range decision.Agents {
			info, ok := resolveRoomRouteAgent(token, infos)
			if !ok {
				unknown = true
				break
			}
			key := uuidToString(info.Member.AgentID)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, info)
		}
		if unknown {
			fallback("unknown_agent", map[string]any{"route_decision": decision})
			return
		}
		if len(targets) == 0 || len(targets) > chatRoomRouteMaxTargets {
			fallback("invalid_target_count", map[string]any{"route_decision": decision})
			return
		}
		created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, targets, "route_auto", false)
		if len(created) == 0 {
			fallback("dispatch_failed", map[string]any{"route_decision": decision})
			return
		}
		targetIDs := make([]string, 0, len(targets))
		targetNames := make([]string, 0, len(targets))
		for _, t := range targets {
			targetIDs = append(targetIDs, uuidToString(t.Member.AgentID))
			targetNames = append(targetNames, t.Agent.Name)
		}
		h.mergeRoomRouteTaskMetadata(ctx, rt, map[string]any{
			"route_source":       "duty_route",
			"route_decision":     decision,
			"route_target_ids":   targetIDs,
			"route_target_names": targetNames,
		})
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
		return
	default:
		fallback("invalid_action", map[string]any{"route_decision": decision})
		return
	}
}

func (h *Handler) roomRouteTriggerMessage(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) (db.ChatRoomMessage, error) {
	if rt.TriggerMessageID.Valid {
		if msg, err := h.Queries.GetChatRoomMessage(ctx, rt.TriggerMessageID); err == nil && msg.RoomID == room.ID {
			return msg, nil
		}
	}
	var meta struct {
		TriggerContent  string `json:"trigger_content"`
		TriggerSequence int64  `json:"trigger_sequence"`
	}
	_ = json.Unmarshal(rt.Metadata, &meta)
	if strings.TrimSpace(meta.TriggerContent) == "" {
		return db.ChatRoomMessage{}, fmt.Errorf("route task %s missing trigger message", uuidToString(rt.ID))
	}
	// Fall back to a synthetic in-memory trigger for dispatch instruction.
	return db.ChatRoomMessage{
		RoomID:      room.ID,
		Sequence:    meta.TriggerSequence,
		SenderType:  "member",
		SenderID:    room.CreatorID,
		Content:     meta.TriggerContent,
		MessageKind: "message",
	}, nil
}

// applyRoomRouteFallback hands the original message to the leader as a normal
// visible reply. It is idempotent per trigger message so a timed-out route and
// a late completion can never double-dispatch.
func (h *Handler) applyRoomRouteFallback(ctx context.Context, room db.ChatRoom, rt db.ChatRoomTask) {
	triggerMsg, err := h.roomRouteTriggerMessage(ctx, room, rt)
	if err != nil {
		slog.Warn("chat room route fallback: trigger message missing", "room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", err)
		return
	}
	// Never duplicate a visible task already created for this trigger message.
	if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 100); terr == nil {
		for _, t := range tasks {
			if service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if t.TriggerMessageID.Valid && triggerMsg.ID.Valid && uuidToString(t.TriggerMessageID) == uuidToString(triggerMsg.ID) {
				return
			}
		}
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	leader, ok := roomLeaderInfo(infos, room)
	if !ok {
		return
	}
	requestedBy := rt.RequestedByID
	if !requestedBy.Valid {
		requestedBy = room.CreatorID
	}
	created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{leader}, "leader_fallback", false)
	if len(created) == 0 {
		return
	}
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
}

// ---- Leader reply @member parsing (works on old 0.13.0 runtimes) ----

// chatRoomDispatchLeaderMentions parses a completed leader message's explicit
// @member mentions and enqueues those members as natural assignments. Guardrail
// caps and same-root dedupe prevent loops; nothing is approved automatically
// and @all from an agent is ignored (only humans can wake everyone).
func (h *Handler) chatRoomDispatchLeaderMentions(ctx context.Context, room db.ChatRoom, leaderTask db.ChatRoomTask) {
	if !strings.EqualFold(uuidToString(leaderTask.OwnerAgentID), uuidToString(room.LeadAgentID)) {
		return
	}
	if !leaderTask.ResultMessageID.Valid {
		return
	}
	resultMsg, err := h.Queries.GetChatRoomMessage(ctx, leaderTask.ResultMessageID)
	if err != nil || resultMsg.SenderType != "agent" {
		return
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return
	}
	infos := h.availableRoomMemberInfos(ctx, members)
	mentioned, all := matchRoomMentions(resultMsg.Content, infos)
	if all {
		// Agents can never broadcast @all; only humans may wake everyone.
		return
	}
	// Backward-compatible with leaders that write member names without @
	// (e.g. "冬狮郎、涅茧利出来报到" or "冬狮郎，你来看下"); combine with any
	// explicit @mentions so both styles in one reply work together.
	plainMentioned := matchRoomPlainNameCallouts(resultMsg.Content, infos)
	if len(plainMentioned) > 0 {
		seen := make(map[string]bool, len(mentioned))
		for _, info := range mentioned {
			seen[uuidToString(info.Member.AgentID)] = true
		}
		for _, info := range plainMentioned {
			if !seen[uuidToString(info.Member.AgentID)] {
				mentioned = append(mentioned, info)
			}
		}
	}
	if len(mentioned) == 0 {
		return
	}
	root, err := h.Queries.GetChatRoomTask(ctx, leaderTask.RootTaskID)
	if err != nil {
		root = leaderTask
	}
	existingTasks, _ := h.Queries.ListChatRoomTasks(ctx, room.ID, 100)
	assignmentCount := root.AssignmentCount
	triggerMsgID := leaderTask.TriggerMessageID
	if !triggerMsgID.Valid {
		triggerMsgID = resultMsg.ID
	}
	for _, target := range mentioned {
		if strings.EqualFold(uuidToString(target.Member.AgentID), uuidToString(room.LeadAgentID)) {
			continue
		}
		// Same-root / same-trigger dedupe: a member is only pulled in once per
		// user turn, whether via CLI assign or natural @mention. @all, natural
		// all-calls and model multi-select create one root per member with the
		// same trigger message, so the root id alone is not enough.
		duplicate := false
		for _, t := range existingTasks {
			if service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if uuidToString(t.OwnerAgentID) != uuidToString(target.Member.AgentID) {
				continue
			}
			if t.State == "failed" || t.State == "cancelled" {
				continue
			}
			if t.Kind != "root" && t.Kind != "assignment" && t.Kind != "reply" && t.Kind != "reassign" {
				continue
			}
			sameRoot := uuidToString(t.RootTaskID) == uuidToString(root.ID)
			sameTurn := triggerMsgID.Valid && t.TriggerMessageID.Valid &&
				uuidToString(t.TriggerMessageID) == uuidToString(triggerMsgID)
			if sameRoot || sameTurn {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		root.AssignmentCount = assignmentCount
		if root.AssignmentCount >= chatRoomMaxAssignments {
			// The cap bounds loops; the room-wide concurrency throttle must not
			// drop an explicit leader roll call. Otherwise only the first two
			// mentioned members are woken and the rest silently never reply.
			slog.Info("chat room leader mention skipped: assignment cap",
				"room_id", uuidToString(room.ID),
				"target_agent_id", uuidToString(target.Member.AgentID))
			continue
		}
		if _, err := h.Queries.IncrementChatRoomTaskAssignments(ctx, root.ID); err != nil {
			slog.Warn("chat room leader mention: increment assignments failed", "room_id", uuidToString(room.ID), "error", err)
			continue
		}
		assignmentCount++
		rollbackAssignment := func(reason string) {
			if _, derr := h.Queries.DecrementChatRoomTaskAssignments(ctx, root.ID); derr != nil {
				slog.Warn("chat room leader mention: rollback assignments failed",
					"room_id", uuidToString(room.ID), "reason", reason, "error", derr)
				return
			}
			assignmentCount--
		}
		meta := roomTaskMetadata(true, "leader_mention")
		rt, err := h.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
			ID:               dbid.NewV7(),
			RoomID:           room.ID,
			RootTaskID:       root.ID,
			ParentTaskID:     leaderTask.ID,
			OwnerAgentID:     target.Member.AgentID,
			Kind:             "assignment",
			State:            "queued",
			Instruction:      resultMsg.Content,
			ExpectedResult:   "队长在群里点名 @ 了你，请像群成员一样自然回应并解决问题；直接用简短消息说结果，不要用任务汇报腔。",
			TriggerMessageID: triggerMsgID,
			ReplyToMessageID: resultMsg.ID,
			RequestedByType:  "agent",
			RequestedByID:    leaderTask.OwnerAgentID,
			Metadata:         meta,
		})
		if err != nil {
			slog.Warn("chat room leader mention: create task failed", "room_id", uuidToString(room.ID), "error", err)
			rollbackAssignment("create_task")
			continue
		}
		if _, err := h.enqueueRoomTask(ctx, room, rt); err != nil {
			slog.Warn("chat room leader mention: enqueue task failed", "room_id", uuidToString(room.ID), "error", err)
			_, _ = h.Queries.UpdateChatRoomTaskState(ctx, rt.ID, "failed", pgtype.UUID{}, pgtype.UUID{})
			rollbackAssignment("enqueue_task")
			continue
		}
		existingTasks = append([]db.ChatRoomTask{rt}, existingTasks...)
		slog.Info("chat room leader mention dispatched",
			"room_id", uuidToString(room.ID),
			"leader_task_id", uuidToString(leaderTask.ID),
			"target_agent_id", uuidToString(target.Member.AgentID))
	}
}

// utilDecodeEscapedAgentOutput mirrors util.DecodeEscapedAgentOutput without
// pulling the daemon-only helper into this file's imports.
func utilDecodeEscapedAgentOutput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) {
		var decoded string
		if err := json.Unmarshal([]byte(trimmed), &decoded); err == nil {
			return decoded
		}
	}
	return raw
}
