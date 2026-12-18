package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// DAWE-78 OpenBot-style room routing. Deterministic rules run first on the
// server (explicit @, @all, reply-to, continue, single member, greeting,
// obvious role keywords) so they work on every runtime including 0.13.0.
// Only genuinely ambiguous messages with role metadata on the squad invoke a
// hidden, short-lived leader routing turn; any failure falls back to the
// leader directly and never broadcasts to the whole room.

const (
	chatRoomRouteMaxTargets         = 4
	chatRoomRouteHistoryMessages    = 12
	chatRoomRoutePromptTextLimit    = 600
	chatRoomRouteMessageTextLimit   = 500
	chatRoomRouteContextAgentsLimit = 20
)

// chatRoomRouteLLMTimeout bounds the server-side lightweight routing call.
// Routing is deliberately a single short upstream request: a slow or failed
// model must fall back to the leader quickly instead of holding the message.
var chatRoomRouteLLMTimeout = 5 * time.Second

const chatRoomRoutingSystemPrompt = `You are the lightweight message router for a Multica group chat room.
Follow the routing request exactly and return ONLY the strict JSON object it asks for.
Do not call tools, do not add extra fields, and do not wrap the JSON in markdown fences.`

var chatRoomMentionLinkRe = regexp.MustCompile(`mention://agent/([0-9a-fA-F-]{36})`)

type roomMemberInfo struct {
	Member db.ChatRoomMember
	Agent  db.Agent
}

type roomMessageRoute struct {
	Mode     string // mention, mention_all, reply, continue, greeting, single, deterministic, leader_route, leader_fallback
	Targets  []roomMemberInfo
	Greeting bool
}

// roomDomainKeywords is intentionally small and conservative: it only routes
// deterministically when a keyword appears both in the owner's message and in
// a single member's role profile. Everything else still goes through the
// leader routing turn (or leader fallback on legacy runtimes).
var roomDomainKeywords = []string{
	"代码", "编程", "开发", "研发", "程序", "bug", "报错", "调试", "接口", "api",
	"数据库", "sql", "前端", "后端", "部署", "服务器", "脚本", "测试", "技术", "架构",
	"设计", "ui", "ux", "界面", "视觉", "海报", "配色", "排版", "交互", "原型", "插画", "品牌",
	"产品", "需求", "prd", "用户故事", "产品经理",
	"文案", "写作", "文章", "翻译", "运营", "市场", "推广", "增长", "内容",
	"项目", "排期", "进度", "协调", "规划", "项目管理",
	"数据", "分析", "报表", "指标", "统计",
}

func (h *Handler) availableRoomMemberInfos(ctx context.Context, members []db.ChatRoomMember) []roomMemberInfo {
	out := make([]roomMemberInfo, 0, len(members))
	for _, m := range members {
		agent, err := h.Queries.GetAgent(ctx, m.AgentID)
		if err != nil || agent.ArchivedAt.Valid {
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
	"所有人出来", "所有人都说说", "所有人报到", "都出来",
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
		strings.Contains(content, "@全体")
}

// roomGreetingTokens keeps longer phrases before their substrings (e.g.
// "有人在吗" before "在吗") because isRoomGreetingOnly strips them in order.
var roomGreetingTokens = []string{
	"大家好", "你们好", "各位好", "各位", "你们在吗", "有人在吗", "有人吗", "有人么", "有人不",
	"有没有人", "你在吗", "你在不在", "在吗", "在不在", "在么", "在嘛", "都出来",
	"出来打个招呼", "打个招呼", "自我介绍一下", "自我介绍", "rollcall", "roll call",
	"good morning", "good afternoon", "good evening", "morning", "hello", "hey", "hi",
	"everyone", "everybody", "all",
	"halo", "哈喽", "嗨", "你好", "早上好", "上午好", "中午好", "下午好", "晚上好",
	"早", "开工", "都来", "露个脸", "报个到", "报到", "我是大王", "我叫大王",
	"雷猴", "喂",
}

// isRoomGreetingOnly reports whether the whole message is just a greeting or
// roll call (mentions/punctuation/particles stripped). A message such as
// "大家好，帮我看看进度" deliberately does not match: that is a real request.
func isRoomGreetingOnly(content string) bool {
	text := chatRoomMentionLinkRe.ReplaceAllString(content, " ")
	text = regexp.MustCompile(`\[[^\]]*\]\(mention://[^)]*\)`).ReplaceAllString(text, " ")
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" {
		return false
	}
	// Strip plain @name tokens (any non-space token after @) and punctuation.
	var b strings.Builder
	skipToken := false
	for _, r := range text {
		switch {
		case r == '@':
			skipToken = true
			continue
		case skipToken:
			if r == ' ' || r == '\t' || r == '\n' || r == '，' || r == ',' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？' {
				skipToken = false
			}
			continue
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r >= 0x4e00 && r <= 0x9fff:
			b.WriteRune(r)
		}
	}
	rest := b.String()
	for _, token := range roomGreetingTokens {
		rest = strings.ReplaceAll(rest, token, "")
	}
	// Remove harmless particles left over from greetings ("呀啊呢吧哦嘛啦~").
	rest = strings.Map(func(r rune) rune {
		switch r {
		case '呀', '啊', '呢', '吧', '哦', '嘛', '啦', '的', '了', '么', '哈':
			return -1
		}
		return r
	}, rest)
	rest = strings.TrimSpace(rest)
	if len([]rune(rest)) > 12 {
		return false
	}
	return rest == "" || strings.HasPrefix(rest, "我是") || strings.HasPrefix(rest, "我叫")
}

// roomNoReplyPhrases is the deliberately tiny allow-list of messages that
// genuinely need no reply: explicit closing thanks/farewells. It is matched
// against the whole normalized message (not a substring), so "好的，帮我看下
// 这个" stays a real request. Bare acknowledgements such as "好的", "收到",
// "了解", "嗯" and "ok" are NOT listed: they may be answering a question an
// agent just asked, so dropping them silently would lose a real turn.
var roomNoReplyPhrases = map[string]bool{
	"谢谢": true, "谢谢你": true, "谢谢大家": true, "多谢": true, "感谢": true, "感谢大家": true,
	"辛苦了": true, "辛苦啦": true, "好的谢谢": true, "谢谢辛苦啦": true,
	"晚安": true, "拜拜": true, "再见": true, "回头见": true, "稍后见": true,
	"thanks": true, "thankyou": true, "thx": true,
	"bye": true, "goodbye": true, "goodnight": true,
}

var roomSystemEchoPrefixes = []string{
	"[系统]", "[system]", "系统消息：", "系统消息:", "系统提示：", "系统提示:", "系统:", "system:",
}

// roomHasTextRune reports whether content contains any letter or number in
// ANY script — not just ASCII/CJK. normalizeRoomCueText intentionally keeps
// only a-z, 0-9 and U+4E00-U+9FFF for cue matching, so using its empty result
// as "pure symbol" would silently drop Japanese, Korean, Cyrillic, fullwidth
// Latin and other legitimate messages.
func roomHasTextRune(content string) bool {
	for _, r := range content {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// isRoomNoReplyOnly is the deterministic gate for the only messages that may
// be dropped without a reply (DAWE-87): pure emoji/symbols, explicit closing
// remarks, or pure system echoes. Everything else — including greetings,
// casual pings, ambiguous chat and non-CJK/Latin text — must route to a
// member, never be silently swallowed by a model "idle" decision.
func isRoomNoReplyOnly(content string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range roomSystemEchoPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if !roomHasTextRune(trimmed) {
		// Truly no letters or digits in any script: pure emoji/symbols/
		// punctuation only.
		return true
	}
	normalized := normalizeRoomCueText(trimmed)
	if normalized == "" {
		// Has letters/digits outside the cue alphabet (e.g. fullwidth Latin,
		// kana, Hangul, Cyrillic): never classify as pure symbol.
		return false
	}
	return roomNoReplyPhrases[normalized]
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

// roomMemberProfile is the only text deterministic keyword routing may match:
// member Name + Description. Agent.Instructions is intentionally excluded so a
// long system prompt cannot accidentally attract unrelated messages.
func roomMemberProfile(info roomMemberInfo) string {
	return strings.ToLower(strings.TrimSpace(info.Agent.Name + " " + info.Agent.Description))
}

func roomMemberMatchedKeywords(info roomMemberInfo, message string) []string {
	profile := roomMemberProfile(info)
	lowerMsg := strings.ToLower(message)
	var hits []string
	for _, kw := range roomDomainKeywords {
		if strings.Contains(profile, kw) && strings.Contains(lowerMsg, kw) {
			hits = append(hits, kw)
		}
	}
	return hits
}

func roomHasRoleMetadata(infos []roomMemberInfo, room db.ChatRoom) bool {
	for _, info := range infos {
		if strings.EqualFold(uuidToString(info.Member.AgentID), uuidToString(room.LeadAgentID)) {
			continue
		}
		if strings.TrimSpace(info.Agent.Description) != "" || strings.TrimSpace(info.Agent.Instructions) != "" {
			return true
		}
		for _, kw := range roomDomainKeywords {
			if strings.Contains(strings.ToLower(info.Agent.Name), kw) {
				return true
			}
		}
	}
	return false
}

func deterministicRoomKeywordTargets(infos []roomMemberInfo, room db.ChatRoom, message string) []roomMemberInfo {
	var memberTargets, leaderTargets []roomMemberInfo
	for _, info := range infos {
		if len(roomMemberMatchedKeywords(info, message)) == 0 {
			continue
		}
		if strings.EqualFold(uuidToString(info.Member.AgentID), uuidToString(room.LeadAgentID)) {
			leaderTargets = append(leaderTargets, info)
			continue
		}
		memberTargets = append(memberTargets, info)
	}
	// The leader never competes with a matching member: only when no
	// non-leader member matches may the leader be the deterministic fallback.
	targets := memberTargets
	if len(targets) == 0 {
		targets = leaderTargets
	}
	if len(targets) > chatRoomRouteMaxTargets {
		targets = targets[:chatRoomRouteMaxTargets]
	}
	return targets
}

func (h *Handler) roomHasActiveRouteTask(ctx context.Context, roomID pgtype.UUID) bool {
	exists, err := h.Queries.HasActiveChatRoomTaskByKind(ctx, roomID, service.ChatRoomInternalKindRoute)
	if err != nil {
		slog.Warn("chat room route: active route lookup failed", "room_id", uuidToString(roomID), "error", err)
		return true // conservative: avoid stacking a second hidden route on lookup errors
	}
	return exists
}

// roomLeaderSupportsRouting reports whether the leader runtime can execute the
// hidden routing turn. Old runtimes (e.g. company 0.13.0) return false and
// fall back to a normal visible leader reply without any extra wait.
func (h *Handler) roomLeaderSupportsRouting(ctx context.Context, room db.ChatRoom) bool {
	leader, err := h.Queries.GetAgent(ctx, room.LeadAgentID)
	if err != nil || leader.ArchivedAt.Valid || !leader.RuntimeID.Valid {
		return false
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, leader.RuntimeID)
	if err != nil || runtime.Status != "online" {
		return false
	}
	return runtimeSupportsChatRoomInternal(runtime.Metadata)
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

// resolveRoomMessageRoute implements the deterministic routing order:
// @all -> explicit @members -> reply-to member -> continue owner -> single
// member -> greeting/opening -> role keyword match -> leader routing turn ->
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
	if isRoomNoReplyOnly(content) {
		return roomMessageRoute{Mode: "idle"}, nil
	}
	if isRoomGreetingOnly(content) {
		count, cerr := h.Queries.CountChatRoomAgentMessages(ctx, room.ID)
		priorVisible := false
		if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 50); terr == nil {
			for _, t := range tasks {
				if !service.IsInternalChatRoomKind(t.Kind) {
					priorVisible = true
					break
				}
			}
		}
		if cerr == nil && count == 0 && !priorVisible {
			return roomMessageRoute{Mode: "greeting", Targets: infos, Greeting: true}, nil
		}
		// Repeated greetings and casual pings ("雷猴", "在吗", "有人吗",
		// "嗨") after the room is active still deserve a natural reply:
		// route them to the leader instead of falling through to the model,
		// which used to classify them as idle and drop them silently.
		if info, ok := roomLeaderInfo(infos, room); ok {
			return roomMessageRoute{Mode: "greeting_reply", Targets: []roomMemberInfo{info}}, nil
		}
		return roomMessageRoute{Mode: "greeting_reply", Targets: infos[:1]}, nil
	}
	if len(infos) == 1 {
		return roomMessageRoute{Mode: "single", Targets: infos}, nil
	}
	if keywordTargets := deterministicRoomKeywordTargets(infos, room, content); len(keywordTargets) > 0 {
		mode := "deterministic"
		if len(keywordTargets) > 1 {
			mode = "deterministic_multi"
		}
		return roomMessageRoute{Mode: mode, Targets: keywordTargets}, nil
	}
	if info, ok := roomLeaderInfo(infos, room); ok {
		if roomHasRoleMetadata(infos, room) {
			// Duty-agent mode takes precedence when the workspace explicitly
			// enabled it. A configured but offline/unsupported duty runtime
			// falls straight back to the leader instead of silently using the
			// server-side LLM path.
			if duty, derr := h.resolveChatRoomDutyAgent(ctx, room.WorkspaceID); derr == nil && duty.Config.Enabled {
				if duty.Available {
					return roomMessageRoute{Mode: "duty_route"}, nil
				}
				return roomMessageRoute{Mode: "leader_fallback", Targets: []roomMemberInfo{info}}, nil
			}
			// Stage A rollback path: legacy server-side lightweight routing,
			// independent of the leader runtime version, so 0.13.0 rooms still
			// pick a member by topic/role.
			if h.roomBackendRoutingEnabled() {
				return roomMessageRoute{Mode: "backend_route"}, nil
			}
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

func (h *Handler) roomBackendRoutingEnabled() bool {
	return h != nil && h.LLM != nil && h.LLM.Enabled()
}

// resolveBackendRoomRoute performs the lightweight, server-side routing call
// for otherwise ambiguous unmentioned room messages. It never creates a
// visible task, route task, or system notice on failure: every invalid or
// failed outcome safely falls back to the leader.
func (h *Handler) resolveBackendRoomRoute(
	ctx context.Context,
	room db.ChatRoom,
	members []db.ChatRoomMember,
	triggerMsg db.ChatRoomMessage,
	content string,
) roomMessageRoute {
	infos := h.availableRoomMemberInfos(ctx, members)
	fallback := func(reason string, err error) roomMessageRoute {
		slog.Warn("chat room backend route: falling back to leader",
			"room_id", uuidToString(room.ID), "reason", reason, "error", err)
		if info, ok := roomLeaderInfo(infos, room); ok {
			return roomMessageRoute{Mode: "leader_fallback", Targets: []roomMemberInfo{info}}
		}
		if len(infos) > 0 {
			return roomMessageRoute{Mode: "leader_fallback", Targets: infos[:1]}
		}
		return roomMessageRoute{Mode: "leader_fallback"}
	}
	if !h.roomBackendRoutingEnabled() || len(infos) == 0 {
		return fallback("llm_disabled", nil)
	}
	triggerMsg.Content = strings.TrimSpace(content)
	prompt := h.buildRoomRoutingInstruction(ctx, room, infos, triggerMsg)
	callCtx, cancel := context.WithTimeout(ctx, chatRoomRouteLLMTimeout)
	defer cancel()
	raw, err := h.LLM.GenerateJSON(callCtx, "", chatRoomRoutingSystemPrompt, prompt, 0.1, 400)
	if err != nil {
		return fallback("llm_error", err)
	}
	decision, err := parseBackendRoomRouteDecision(raw, infos, content)
	if err != nil {
		return fallback("invalid_output", err)
	}
	switch decision.Mode {
	case "route_auto", "route_all":
		if len(decision.Targets) == 0 {
			return fallback("empty_targets", errors.New("route decision selected no members"))
		}
		return roomMessageRoute{Mode: decision.Mode, Targets: decision.Targets}
	case "route_leader":
		if info, ok := roomLeaderInfo(infos, room); ok {
			return roomMessageRoute{Mode: "route_leader", Targets: []roomMemberInfo{info}}
		}
		return fallback("leader_missing", errors.New("leader not found"))
	case "idle":
		// Clear no-reply cases are handled deterministically before the LLM
		// is called. If the model still says idle, never drop the message:
		// hand it to the leader as a fallback.
		return fallback("model_idle", errors.New("idle route decision fell back to leader"))
	case "continue":
		if owner, ok := roomLatestTaskOwner(ctx, h, room, infos); ok {
			return roomMessageRoute{Mode: "continue", Targets: []roomMemberInfo{owner}}
		}
		return fallback("no_continue_owner", errors.New("no active owner for continue"))
	default:
		return fallback("unknown_mode", fmt.Errorf("unexpected route mode %q", decision.Mode))
	}
}

type backendRoomRouteDecision struct {
	Action string   `json:"action"`
	Agents []string `json:"agents"`
}

type backendRoomRoute struct {
	Mode    string
	Targets []roomMemberInfo
}

// parseBackendRoomRouteDecision enforces a strict JSON object contract. Any
// unknown field, malformed JSON, unknown/ambiguous member, non-empty agents
// for a non-reply action, or an all broadcast without a group-address cue is
// rejected so the caller falls back to the leader instead of guessing.
func parseBackendRoomRouteDecision(raw string, infos []roomMemberInfo, content string) (backendRoomRoute, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return backendRoomRoute{}, errors.New("route output is not a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var d backendRoomRouteDecision
	if err := dec.Decode(&d); err != nil {
		return backendRoomRoute{}, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return backendRoomRoute{}, errors.New("route output contains trailing JSON")
		}
		return backendRoomRoute{}, err
	}
	action := strings.ToLower(strings.TrimSpace(d.Action))
	if action == "" || action != d.Action {
		return backendRoomRoute{}, errors.New("route action missing or not normalized")
	}
	switch action {
	case "reply":
		if len(d.Agents) == 0 {
			return backendRoomRoute{}, errors.New("reply action requires at least one member")
		}
		if len(d.Agents) > chatRoomRouteMaxTargets {
			return backendRoomRoute{}, fmt.Errorf("reply action lists too many members: %d", len(d.Agents))
		}
		seen := map[string]bool{}
		targets := make([]roomMemberInfo, 0, len(d.Agents))
		for _, token := range d.Agents {
			info, err := resolveRoomRouteAgentStrict(token, infos)
			if err != nil {
				return backendRoomRoute{}, err
			}
			id := uuidToString(info.Member.AgentID)
			if seen[id] {
				return backendRoomRoute{}, fmt.Errorf("duplicate member in route output: %s", token)
			}
			seen[id] = true
			targets = append(targets, info)
		}
		return backendRoomRoute{Mode: "route_auto", Targets: targets}, nil
	case "all":
		if len(d.Agents) != 0 {
			return backendRoomRoute{}, errors.New("all action must not list agents")
		}
		if !roomMessageAddressesGroup(content) {
			return backendRoomRoute{}, errors.New("all action rejected without explicit group address")
		}
		return backendRoomRoute{Mode: "route_all", Targets: append([]roomMemberInfo(nil), infos...)}, nil
	case "leader":
		if len(d.Agents) != 0 {
			return backendRoomRoute{}, errors.New("leader action must not list agents")
		}
		return backendRoomRoute{Mode: "route_leader"}, nil
	case "idle":
		// DAWE-87: greetings and casual chat must not be silently dropped.
		// Only deterministic no-reply messages skip a task, and those never
		// reach the model. An idle answer from the model is rejected so the
		// caller falls back to the leader instead of doing nothing.
		return backendRoomRoute{}, errors.New("idle action is not allowed; route greetings/casual chat to a member")
	case "continue":
		if len(d.Agents) != 0 {
			return backendRoomRoute{}, errors.New("continue action must not list agents")
		}
		return backendRoomRoute{Mode: "continue"}, nil
	default:
		return backendRoomRoute{}, fmt.Errorf("unknown route action %q", d.Action)
	}
}

func resolveRoomRouteAgentStrict(token string, infos []roomMemberInfo) (roomMemberInfo, error) {
	trimmed := strings.TrimSpace(token)
	trimmed = strings.TrimPrefix(trimmed, "@")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return roomMemberInfo{}, errors.New("empty member token in route output")
	}
	lower := strings.ToLower(trimmed)
	matches := map[string]roomMemberInfo{}
	for _, info := range infos {
		id := uuidToString(info.Member.AgentID)
		if strings.ToLower(id) == lower {
			matches[id] = info
			continue
		}
		for _, name := range roomMemberNameCandidates(info.Agent) {
			if strings.ToLower(strings.TrimSpace(name)) == lower {
				matches[id] = info
				break
			}
		}
	}
	if len(matches) == 0 {
		return roomMemberInfo{}, fmt.Errorf("unknown room member %q", token)
	}
	if len(matches) > 1 {
		return roomMemberInfo{}, fmt.Errorf("ambiguous room member %q", token)
	}
	for _, info := range matches {
		return info, nil
	}
	return roomMemberInfo{}, fmt.Errorf("unknown room member %q", token)
}

var roomEnglishGroupCueRe = regexp.MustCompile(`\b(?:all|everyone|everybody|each\s+of\s+you)\b`)

// roomMessageAddressesGroup is the server-side safety guard for model-chosen
// all broadcasts. It only allows explicit group-address cues: Chinese group
// words/phrases (never single-character "都"), and English whole words with
// word boundaries (so "call"/"small"/"install" cannot match "all").
func roomMessageAddressesGroup(content string) bool {
	normalized := normalizeRoomCueText(content)
	for _, cue := range []string{
		"你们", "大家", "各位", "全体", "全员", "所有人", "每个人", "大伙", "诸位", "咱们", "一起",
		"everyone", "everybody",
	} {
		if strings.Contains(normalized, cue) {
			return true
		}
	}
	return roomEnglishGroupCueRe.MatchString(strings.ToLower(content))
}

func roomTaskMetadata(autoRouted bool, routeMode string) []byte {
	if !autoRouted && routeMode == "" {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{
		"auto_routed": autoRouted,
		"route_mode":  routeMode,
	})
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
	if mode == "natural_all" || mode == "route_all" {
		return "大王在对大家说话/叫大家出来，请像群成员一样用 1–2 句自然、简短地回应；不要写长文，也不要汇报任务。"
	}
	if mode == "continue" {
		return "顺着之前的对话和未完成的事自然接着说，不要重新自我介绍，也不要重复已经说过的内容。"
	}
	if role == "leader" {
		return "像群里的队长一样自然回复大王；简单问题 1–2 句，复杂问题再分点，需要时在回复里自然 @ 合适的成员。"
	}
	return "像群成员一样自然回复大王，直接把结果说清楚；这是你的回答，不用等其他人，也不要复述别人的回复。"
}

func roomInstructionForRoute(triggerContent, mode string) string {
	if mode == "continue" {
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
	for _, target := range targets {
		instruction := roomInstructionForRoute(triggerMsg.Content, mode)
		if strings.TrimSpace(instruction) == "" {
			instruction = "大王发来了附件，请查看并回应。"
		}
		expected := roomExpectedReply(target.Member.Role, greeting, mode)
		roomTask, terr := h.createAndEnqueueRoomRootTask(
			ctx, room, target.Member.AgentID, target.Member.Role,
			instruction, expected, triggerMsg.ID, requestedBy, false,
			roomTaskMetadata(true, mode),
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

func (h *Handler) postRoomRouteHint(ctx context.Context, room db.ChatRoom, targets []roomMemberInfo, mode string) {
	if len(targets) == 0 {
		return
	}
	if len(targets) == 1 && strings.EqualFold(uuidToString(targets[0].Member.AgentID), uuidToString(room.LeadAgentID)) {
		return
	}
	names := make([]string, 0, len(targets))
	ids := make([]string, 0, len(targets))
	for _, t := range targets {
		name := strings.TrimSpace(t.Agent.Name)
		if name == "" {
			name = uuidToString(t.Member.AgentID)
		}
		names = append(names, name)
		ids = append(ids, uuidToString(t.Member.AgentID))
	}
	seq, err := h.Queries.NextChatRoomSequence(ctx, room.ID)
	if err != nil {
		return
	}
	meta, _ := json.Marshal(map[string]any{
		"kind":      "route",
		"mode":      mode,
		"agent_ids": ids,
	})
	msg, err := h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID:          dbid.NewV7(),
		RoomID:      room.ID,
		Sequence:    seq,
		SenderType:  "system",
		Content:     "这题交给 " + strings.Join(names, "、"),
		MessageKind: "system",
		Metadata:    meta,
	})
	if err != nil {
		return
	}
	h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
		"message": chatRoomMessageToResponse(msg),
	})
}

// ---- Hidden leader routing turn ----

func (h *Handler) buildRoomRoutingInstruction(ctx context.Context, room db.ChatRoom, infos []roomMemberInfo, triggerMsg db.ChatRoomMessage) string {
	var b strings.Builder
	b.WriteString("你是群聊的消息路由器，现在需要做一次很轻量的消息路由判断：只决定这条群消息应该由谁来回应，不要自己回答问题，不要调用任何工具或房间命令。\n\n")
	b.WriteString("返回严格 JSON 对象，只能包含 action 和 agents 两个字段（不要 markdown 代码块、不要额外字段）：\n")
	b.WriteString(`{"action":"reply","agents":["成员名字"]}` + "\n")
	b.WriteString("可用 action：reply（回复，agents 填 1–4 个相关成员的名字或 id）、all（明显对全体说时使用，agents 填 []）、leader（只用队长回应）、continue（延续之前未完成的事，agents 填 []）。\n\n")
	b.WriteString("路由规则（对齐 OpenBot）：\n")
	b.WriteString("- 只选角色或职责真正相关的成员，而且只选这些人；不确定就不要多选。\n")
	b.WriteString("- 一个成员的领域能覆盖的，只给该成员，不要什么都让队长自己答。\n")
	b.WriteString("- 如果大王要求某人找其他人协作再汇总，只给该成员，由它自己分派。\n")
	b.WriteString("- 问候、寒暄、口语搭话（如「雷猴」「在吗」「有人吗」「嗨」）、问群/频道本身、说不清、没人对口 → 只用队长回应（action=leader），让队长自然接一句。\n")
	b.WriteString("- 征求意见/反馈 → 给观点或职责不同的相关成员。\n")
	b.WriteString("- 明显对全体/每个人说（如「都出来嗨」「大家都说说」「你们给我唱个歌」这类明确面向全体的闲聊）→ action=all；普通任务消息不要轻易 all。\n")
	b.WriteString("- 日常闲聊、客套也要有人接话：不要因为像寒暄/感谢就判定无需回复。只有系统在调用你之前已过滤的纯表情或明确结束语才不回；不要输出 idle。\n")
	b.WriteString("- 延续之前未完成的事 → action=continue 或选之前负责的成员。\n")
	b.WriteString("- 输出不合法/超时/失败/返回 idle 时系统会回退给队长，所以宁可保守，不要误群发，也不要让消息无人回应。\n\n")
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

type roomRouteDecision struct {
	Action   string   `json:"action"`
	Agents   []string `json:"agents"`
	Idle     *bool    `json:"idle"`
	Continue *bool    `json:"continue"`
}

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
	if err := json.Unmarshal([]byte(trimmed[start:end+1]), &d); err != nil {
		return d, err
	}
	d.Action = strings.ToLower(strings.TrimSpace(d.Action))
	if d.Action == "" {
		if d.Idle != nil && *d.Idle {
			d.Action = "idle"
		} else if d.Continue != nil && *d.Continue {
			d.Action = "continue"
		} else if len(d.Agents) > 0 {
			d.Action = "reply"
		}
	}
	return d, nil
}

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
	for _, info := range infos {
		if strings.Contains(strings.ToLower(info.Agent.Name), lower) {
			return info, true
		}
	}
	return roomMemberInfo{}, false
}

// chatRoomRouteTaskTerminal applies a hidden routing task result. It is
// single-shot via ClaimChatRoomTaskTerminal and always falls back to the leader
// on any failure, invalid output or empty target list.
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
	if status == "failed" {
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	}
	if status != "completed" {
		return
	}
	agentTask, err := h.Queries.GetAgentTask(ctx, agentTaskID)
	if err != nil {
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	}
	var payload protocol.TaskCompletedPayload
	if err := json.Unmarshal(agentTask.Result, &payload); err != nil {
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	}
	output := strings.TrimSpace(utilDecodeEscapedAgentOutput(payload.Output))
	decision, err := parseRoomRouteDecision(output)
	if err != nil {
		slog.Warn("chat room route: invalid output, falling back to leader",
			"room_id", uuidToString(room.ID), "room_task_id", uuidToString(rt.ID), "error", err)
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	}
	triggerMsg, err := h.roomRouteTriggerMessage(ctx, room, rt)
	if err != nil {
		return
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		h.applyRoomRouteFallback(ctx, room, rt)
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
	case "idle":
		// Never silently drop a message: legacy/hidden route tasks that still
		// answer idle fall back to the leader so someone replies.
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	case "all", "everyone":
		created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, infos, "route_all", false)
		if len(created) == 0 {
			h.applyRoomRouteFallback(ctx, room, rt)
			return
		}
		h.postRoomRouteHint(ctx, room, infos, "route_all")
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
		return
	case "continue":
		if owner, ok := roomLatestTaskOwner(ctx, h, room, infos); ok {
			created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{owner}, "continue", false)
			if len(created) > 0 {
				h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
				return
			}
		}
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	case "leader":
		if info, ok := roomLeaderInfo(infos, room); ok {
			created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{info}, "route_leader", false)
			if len(created) > 0 {
				return
			}
		}
		h.applyRoomRouteFallback(ctx, room, rt)
		return
	case "reply", "":
		var targets []roomMemberInfo
		seen := map[string]bool{}
		for _, token := range decision.Agents {
			info, ok := resolveRoomRouteAgent(token, infos)
			if !ok || seen[uuidToString(info.Member.AgentID)] {
				continue
			}
			seen[uuidToString(info.Member.AgentID)] = true
			targets = append(targets, info)
			if len(targets) >= chatRoomRouteMaxTargets {
				break
			}
		}
		if len(targets) == 0 {
			h.applyRoomRouteFallback(ctx, room, rt)
			return
		}
		created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, targets, "route_auto", false)
		if len(created) == 0 {
			h.applyRoomRouteFallback(ctx, room, rt)
			return
		}
		h.postRoomRouteHint(ctx, room, targets, "route_auto")
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{"room_id": uuidToString(room.ID)})
		return
	default:
		h.applyRoomRouteFallback(ctx, room, rt)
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
	for _, target := range mentioned {
		if strings.EqualFold(uuidToString(target.Member.AgentID), uuidToString(room.LeadAgentID)) {
			continue
		}
		// Same-root / same-trigger dedupe: a member is only pulled in once per
		// user turn, whether via CLI assign or natural @mention.
		duplicate := false
		for _, t := range existingTasks {
			if service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if uuidToString(t.RootTaskID) != uuidToString(root.ID) || uuidToString(t.OwnerAgentID) != uuidToString(target.Member.AgentID) {
				continue
			}
			if t.State == "failed" || t.State == "cancelled" {
				continue
			}
			if t.Kind == "root" || t.Kind == "assignment" || t.Kind == "reply" || t.Kind == "reassign" {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		root.AssignmentCount = assignmentCount
		if reason, blocked := h.checkAssignGuardrails(ctx, room, root, target.Member.AgentID); blocked {
			slog.Info("chat room leader mention skipped by guardrail",
				"room_id", uuidToString(room.ID),
				"target_agent_id", uuidToString(target.Member.AgentID),
				"reason", reason)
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
		triggerMsgID := leaderTask.TriggerMessageID
		if !triggerMsgID.Valid {
			triggerMsgID = resultMsg.ID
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
