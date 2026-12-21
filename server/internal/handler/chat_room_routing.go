package handler

import (
	"context"
	"encoding/json"
	"errors"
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

// DAWE-91 / DAWE-99 room routing. Deterministic rules resolve explicit
// instructions synchronously; every remaining message goes through the online
// workspace duty runtime as a lightweight server→daemon request/response
// (never a hidden task row) and falls back to the room leader on any failure.
// There is no server-side LLM path and no keyword-based member selection.
//
// Decision order:
//   1. @all / natural all-call
//   2. explicit @member / direct plain-name callout
//   3. reply to a message -> the replied agent
//   4. single-member room -> that member
//   5. "继续/接着做" -> effective original owner (never hidden maintenance or
//      leader-fallback tasks); if no valid owner, continue to the route layer
//   6. continuation: within the window (default 10m) the last visible member
//      reply is online and available -> the same member (mode continue)
//   7. lightweight model routing via the duty runtime (duty_route)
//   8. leader fallback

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
	Mode           string // mention, mention_all, mention_parallel, mention_fallback, natural_all, plain_callout, reply, continue, single, duty_route, leader_fallback
	Targets        []roomMemberInfo
	Fallbacks      []roomMemberInfo
	FallbackReason string
	Greeting       bool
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

// matchRoomMentionsOrdered returns explicit @mentions in the order they appear
// in the message text. Canonical mention links and plain @name tokens share
// one deduplicated order so the first @ is stable regardless of roster order.
func matchRoomMentionsOrdered(content string, infos []roomMemberInfo) []roomMemberInfo {
	byID := make(map[string]roomMemberInfo, len(infos))
	for _, info := range infos {
		byID[strings.ToLower(uuidToString(info.Member.AgentID))] = info
	}
	type hit struct {
		pos  int
		info roomMemberInfo
	}
	var hits []hit
	lower := strings.ToLower(content)
	masked := []byte(lower)
	for _, idx := range chatRoomMentionLinkRe.FindAllStringSubmatchIndex(content, -1) {
		if len(idx) < 4 {
			continue
		}
		id := strings.ToLower(content[idx[2]:idx[3]])
		if info, ok := byID[id]; ok {
			hits = append(hits, hit{pos: idx[0], info: info})
		}
		// Mask the whole markdown link so the plain "@名字" inside its label
		// is not counted a second time.
		for i := idx[0]; i < idx[1] && i < len(masked); i++ {
			masked[i] = ' '
		}
	}
	candidates := roomNameCandidates(infos)
	sort.SliceStable(candidates, func(i, j int) bool {
		return len([]rune(candidates[i].name)) > len([]rune(candidates[j].name))
	})
	for _, cand := range candidates {
		needle := []byte("@" + strings.ToLower(cand.name))
		if len(needle) == 0 {
			continue
		}
		for {
			from := 0
			found := -1
			// Release spans already consumed by longer names are masked with
			// spaces, so scan the remaining visible bytes linearly.
			for from+len(needle) <= len(masked) {
				idx := -1
				for i := from; i+len(needle) <= len(masked); i++ {
					match := true
					for j := range needle {
						if masked[i+j] != needle[j] {
							match = false
							break
						}
					}
					if match {
						idx = i
						break
					}
				}
				if idx < 0 {
					break
				}
				found = idx
				break
			}
			if found < 0 {
				break
			}
			hits = append(hits, hit{pos: found, info: cand.info})
			for i := found; i < found+len(needle) && i < len(masked); i++ {
				masked[i] = ' '
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].pos < hits[j].pos })
	seen := map[string]bool{}
	out := make([]roomMemberInfo, 0, len(hits))
	for _, h := range hits {
		key := strings.ToLower(uuidToString(h.info.Member.AgentID))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, h.info)
	}
	return out
}

// roomParallelMentionCues are explicit "everyone/multiple people work in
// parallel" expressions. When a multi-@ message matches one of these, all
// mentioned members are dispatched at once as before.
var roomParallelMentionCues = []string{
	"你们都", "你们俩", "你俩", "两位都", "两个都", "都出来", "都来", "都上",
	"一起看", "一起做", "一起改", "一起处理", "一起聊", "一起讨论", "一起搞",
	"一起完成", "一起上", "一起", "同时", "并行", "分别", "各自", "分头", "分工",
	"全员", "全体", "所有人", "大家",
}

// roomConditionalFallbackCues describe a primary + conditional standby
// instruction such as "如果还是卡着，@B 直接接手" or "不行找 @B".
var roomConditionalFallbackCues = []string{
	"如果", "要是", "万一", "实在不行", "真不行", "不行", "卡住", "卡着", "卡了", "卡顿",
	"搞不定", "没搞定", "处理不了", "解决不了", "失败", "超时", "无响应", "没响应",
	"接手", "兜底", "备选", "备用", "再找", "再让", "再叫", "需要帮忙", "求助",
	"支援", "顶一下", "忙不过来", "如果还是",
}

func isRoomParallelMentionCue(content string) bool {
	normalized := normalizeRoomCueText(content)
	if normalized == "" {
		return false
	}
	for _, cue := range roomParallelMentionCues {
		if strings.Contains(normalized, cue) {
			return true
		}
	}
	return false
}

func isRoomConditionalFallbackCue(content string) bool {
	normalized := normalizeRoomCueText(content)
	if normalized == "" {
		return false
	}
	for _, cue := range roomConditionalFallbackCues {
		if strings.Contains(normalized, cue) {
			return true
		}
	}
	return false
}

func roomMentionRouteResolution(content string, infos []roomMemberInfo) (targets, fallbacks []roomMemberInfo, all bool, mode, fallbackReason string) {
	if containsRoomAllMention(content) {
		return append([]roomMemberInfo(nil), infos...), nil, true, "mention_all", ""
	}
	ordered := matchRoomMentionsOrdered(content, infos)
	switch len(ordered) {
	case 0:
		return nil, nil, false, "", ""
	case 1:
		return ordered, nil, false, "mention", ""
	}
	if isRoomParallelMentionCue(content) {
		return ordered, nil, false, "mention_parallel", ""
	}
	reason := "ambiguous"
	if isRoomConditionalFallbackCue(content) {
		reason = "conditional"
	}
	return ordered[:1], ordered[1:], false, "mention_fallback", reason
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

// roomTaskUsesFallbackRoute reports whether a visible task was created as a
// leader fallback rather than by an explicit rule or model decision. Leader
// fallback replies never establish either a continue-owner or continuation
// target.
func roomTaskUsesFallbackRoute(t db.ChatRoomTask) bool {
	if len(t.Metadata) == 0 {
		return false
	}
	var meta struct {
		RouteMode   string `json:"route_mode"`
		RouteSource string `json:"route_source"`
	}
	if err := json.Unmarshal(t.Metadata, &meta); err != nil {
		return false
	}
	return meta.RouteMode == "leader_fallback" || meta.RouteSource == "fallback"
}

func roomTaskUsesReminderRoute(t db.ChatRoomTask) bool {
	if len(t.Metadata) == 0 {
		return false
	}
	var meta struct {
		RouteMode   string `json:"route_mode"`
		RouteSource string `json:"route_source"`
	}
	if err := json.Unmarshal(t.Metadata, &meta); err != nil {
		return false
	}
	return meta.RouteMode == "reminder" || meta.RouteSource == "reminder"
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
		if roomTaskUsesFallbackRoute(t) || roomTaskUsesReminderRoute(t) {
			continue
		}
		if info, ok := roomMemberInfoByID(infos, t.OwnerAgentID); ok {
			// An offline/unavailable original owner is not a valid continue
			// target: return to the route layer instead of queueing blindly.
			if !h.roomMemberOnlineAvailable(ctx, info) {
				return roomMemberInfo{}, false
			}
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

// resolveRoomMessageRoute implements the deterministic-first routing order
// documented at the top of this file. It never writes a route task.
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
	mentions, fallbacks, all, mentionMode, fallbackReason := roomMentionRouteResolution(content, infos)
	if all {
		return roomMessageRoute{Mode: "mention_all", Targets: mentions}, nil
	}
	if len(mentions) > 0 {
		return roomMessageRoute{
			Mode:           mentionMode,
			Targets:        mentions,
			Fallbacks:      fallbacks,
			FallbackReason: fallbackReason,
		}, nil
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
	if len(infos) == 1 {
		return roomMessageRoute{Mode: "single", Targets: infos}, nil
	}
	if isRoomContinueIntent(content) {
		if info, ok := roomLatestTaskOwner(ctx, h, room, infos); ok {
			return roomMessageRoute{Mode: "continue", Targets: []roomMemberInfo{info}}, nil
		}
		// No valid original owner: an explicit "继续" returns to the route
		// layer rather than continuing an unrelated recent replier.
		return h.roomModelRouteOrLeader(ctx, room, infos), nil
	}
	if info, ok := h.roomContinuationTarget(ctx, room, infos); ok {
		return roomMessageRoute{Mode: "continue", Targets: []roomMemberInfo{info}}, nil
	}
	return h.roomModelRouteOrLeader(ctx, room, infos), nil
}

// roomModelRouteOrLeader selects the lightweight model route only when the
// workspace duty agent is enabled, online, available, and its runtime
// advertises the lightweight route capability. Otherwise the leader answers
// immediately (old 0.13.0 runtimes never wait for an unsupported request).
func (h *Handler) roomModelRouteOrLeader(ctx context.Context, room db.ChatRoom, infos []roomMemberInfo) roomMessageRoute {
	if duty, derr := h.resolveChatRoomDutyAgent(ctx, room.WorkspaceID); derr == nil &&
		duty.Config.Enabled && duty.Available && dutyRouteRPCSupported(duty) && h.ChatRoomRouteCaller != nil {
		return roomMessageRoute{Mode: "duty_route"}
	}
	if info, ok := roomLeaderInfo(infos, room); ok {
		return roomMessageRoute{Mode: "leader_fallback", Targets: []roomMemberInfo{info}}
	}
	return roomMessageRoute{Mode: "leader_fallback", Targets: infos[:1]}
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

// roomRouteAllowsParallel reports whether a route mode intentionally wakes
// multiple members at the same time. Exclusive routes claim the whole message
// so only one agent can execute it; parallel routes claim per (message, agent)
// so an explicit @all or "你们一起/分别" broadcast still wakes everyone.
func roomRouteAllowsParallel(mode string, targetCount int) bool {
	switch mode {
	case "mention_all", "mention_parallel", "natural_all", "plain_callout", "route_auto":
		return true
	}
	return mode == "mention" && targetCount > 1
}

func roomMessageClaimKey(roomID, messageID, agentID pgtype.UUID, parallel bool) string {
	base := "room:" + uuidToString(roomID) + ":msg:" + uuidToString(messageID)
	if parallel {
		return base + ":agent:" + uuidToString(agentID)
	}
	return base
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
	return h.dispatchRoomMessageTargetsWithFallbacks(ctx, room, triggerMsg, requestedBy, targets, mode, greeting, nil, "")
}

// roomDispatchHandover describes the primary target that never received a
// task when a standby takes over during dispatch (for example because the
// primary runtime is offline).
type roomDispatchHandover struct {
	FromAgentID   string
	FromAgentName string
	FromTaskID    string
	Reason        string
}

// dispatchRoomMessageTargetsWithFallbacks adds DAWE-108 message claims and
// standby fallbacks on top of ordinary dispatch. The first target owns the
// exclusive claim for the trigger message; any extra mention is only recorded
// as standby. Parallel routes keep claiming per target so @all is unchanged.
func (h *Handler) dispatchRoomMessageTargetsWithFallbacks(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requestedBy pgtype.UUID,
	targets []roomMemberInfo,
	mode string,
	greeting bool,
	fallbacks []roomMemberInfo,
	fallbackReason string,
) []db.ChatRoomTask {
	created, failedTargets := h.dispatchRoomMessageTargetsWithFallbacksInternal(
		ctx, room, triggerMsg, requestedBy, targets, mode, greeting, fallbacks, fallbackReason, nil)
	if len(failedTargets) > 0 {
		h.postRoomSystemMessage(ctx, room, fmt.Sprintf("这条消息暂时没能交给：%s。请稍后再试或 @ 其他成员。", strings.Join(failedTargets, "、")))
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	return created
}

func (h *Handler) dispatchRoomMessageTargetsWithFallbacksInternal(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requestedBy pgtype.UUID,
	targets []roomMemberInfo,
	mode string,
	greeting bool,
	fallbacks []roomMemberInfo,
	fallbackReason string,
	handover *roomDispatchHandover,
) ([]db.ChatRoomTask, []string) {
	created := make([]db.ChatRoomTask, 0, len(targets))
	targetIDs := make([]string, 0, len(targets))
	targetNames := make([]string, 0, len(targets))
	for _, target := range targets {
		targetIDs = append(targetIDs, uuidToString(target.Member.AgentID))
		targetNames = append(targetNames, target.Agent.Name)
	}
	fallbackIDs := make([]string, 0, len(fallbacks))
	fallbackNames := make([]string, 0, len(fallbacks))
	for _, fb := range fallbacks {
		fallbackIDs = append(fallbackIDs, uuidToString(fb.Member.AgentID))
		fallbackNames = append(fallbackNames, fb.Agent.Name)
	}
	source := "duty_route"
	switch mode {
	case "mention", "mention_all", "mention_parallel", "mention_fallback", "natural_all", "plain_callout", "reply", "single":
		source = "explicit_rule"
	case "continue", "fallback_standby":
		source = "explicit_rule"
	case "leader_fallback":
		source = "fallback"
	case "route_leader", "route_continue", "route_auto":
		source = "duty_route"
	}
	parallel := roomRouteAllowsParallel(mode, len(targets))
	var failedTargets []string
	var primaryTaskID pgtype.UUID
	for _, target := range targets {
		// DAWE-100: an online runtime that advertises the reserved room_reply
		// lane gets a real-time reply lane. If that runtime is offline, fail
		// visibly instead of leaving a queued "typing" row that never starts.
		// Legacy runtimes (no lane capability) keep the old queue + wait-reason
		// UI path unchanged.
		if runtime, rerr := h.roomMemberRuntime(ctx, target.Member.AgentID); rerr == nil &&
			service.RuntimeSupportsChatRoomReplyLane(runtime.Metadata) && runtime.Status != "online" {
			failedTargets = append(failedTargets, fmt.Sprintf("%s（离线）", target.Agent.Name))
			continue
		}
		var claim db.ChatRoomMessageClaim
		hasClaim := false
		claimKey := roomMessageClaimKey(room.ID, triggerMsg.ID, target.Member.AgentID, parallel)
		if triggerMsg.ID.Valid {
			c, won, cerr := h.Queries.ClaimChatRoomMessage(ctx, dbid.NewV7(), room.ID, triggerMsg.ID, target.Member.AgentID, claimKey)
			if cerr != nil {
				slog.Warn("chat room: claim message failed",
					"room_id", uuidToString(room.ID),
					"agent_id", uuidToString(target.Member.AgentID),
					"mode", mode, "error", cerr)
				failedTargets = append(failedTargets, target.Agent.Name)
				continue
			}
			if !won {
				// Atomic rejection: another agent already owns this message.
				// Record the late/second target as a standby instead of
				// creating a second task.
				if !parallel {
					if existing, gerr := h.Queries.GetChatRoomMessageClaimByKey(ctx, claimKey); gerr == nil &&
						uuidToString(existing.OwnerAgentID) != uuidToString(target.Member.AgentID) {
						_, _, _ = h.Queries.CreateChatRoomTaskFallback(ctx, db.CreateChatRoomTaskFallbackParams{
							ID:                dbid.NewV7(),
							RoomID:            room.ID,
							TriggerMessageID:  triggerMsg.ID,
							PrimaryRoomTaskID: existing.RoomTaskID,
							PrimaryAgentID:    existing.OwnerAgentID,
							FallbackAgentID:   target.Member.AgentID,
							Reason:            "claim_conflict",
						})
					}
				}
				slog.Info("chat room: duplicate dispatch claim rejected",
					"room_id", uuidToString(room.ID),
					"message_id", uuidToString(triggerMsg.ID),
					"agent_id", uuidToString(target.Member.AgentID),
					"mode", mode)
				continue
			}
			claim = c
			hasClaim = true
		}
		instruction := roomInstructionForRoute(triggerMsg.Content, mode)
		if strings.TrimSpace(instruction) == "" {
			instruction = "大王发来了附件，请查看并回应。"
		}
		expected := roomExpectedReply(target.Member.Role, greeting, mode)
		meta := map[string]any{
			"route_source":       source,
			"route_target_ids":   targetIDs,
			"route_target_names": targetNames,
		}
		if len(fallbacks) > 0 {
			meta["fallback_agent_ids"] = fallbackIDs
			meta["fallback_agent_names"] = fallbackNames
			meta["fallback_reason"] = fallbackReason
		}
		if handover != nil {
			meta["fallback_from_task_id"] = handover.FromTaskID
			meta["fallback_from_agent_id"] = handover.FromAgentID
			meta["fallback_from_agent_name"] = handover.FromAgentName
			meta["fallback_trigger_reason"] = handover.Reason
			meta["fallback_standby_reason"] = handover.Reason
		}
		roomTask, terr := h.createAndEnqueueRoomRootTask(
			ctx, room, target.Member.AgentID, target.Member.Role,
			instruction, expected, triggerMsg.ID, requestedBy, false,
			roomTaskMetadata(true, mode, meta),
		)
		if terr != nil {
			if hasClaim {
				_ = h.Queries.ReleaseChatRoomMessageClaim(ctx, claim.ID)
			}
			slog.Warn("chat room: enqueue routed root task failed",
				"room_id", uuidToString(room.ID),
				"agent_id", uuidToString(target.Member.AgentID),
				"mode", mode, "error", terr)
			failedTargets = append(failedTargets, target.Agent.Name)
			continue
		}
		if hasClaim {
			if aerr := h.Queries.AttachChatRoomMessageClaimTask(ctx, claim.ID, roomTask.ID); aerr != nil {
				slog.Warn("chat room: attach claim task failed",
					"room_id", uuidToString(room.ID),
					"room_task_id", uuidToString(roomTask.ID), "error", aerr)
			}
		}
		if !primaryTaskID.Valid {
			primaryTaskID = roomTask.ID
		}
		created = append(created, roomTask)
	}
	if len(created) > 0 && len(fallbacks) > 0 && triggerMsg.ID.Valid && len(targets) == 1 {
		for _, fb := range fallbacks {
			if _, _, ferr := h.Queries.CreateChatRoomTaskFallback(ctx, db.CreateChatRoomTaskFallbackParams{
				ID:                dbid.NewV7(),
				RoomID:            room.ID,
				TriggerMessageID:  triggerMsg.ID,
				PrimaryRoomTaskID: primaryTaskID,
				PrimaryAgentID:    targets[0].Member.AgentID,
				FallbackAgentID:   fb.Member.AgentID,
				Reason:            fallbackReason,
			}); ferr != nil {
				slog.Warn("chat room: record fallback standby failed",
					"room_id", uuidToString(room.ID),
					"fallback_agent_id", uuidToString(fb.Member.AgentID), "error", ferr)
			}
		}
	}
	// If the primary could not be dispatched at all (offline/no runtime) and a
	// standby exists, hand the user's message to the standby immediately while
	// keeping audit metadata and a visible handover notice. If the standby
	// fails too, return the primary failure together with the standby failure
	// so the caller's notice preserves both targets.
	if len(created) == 0 && len(fallbacks) > 0 && triggerMsg.ID.Valid && len(targets) == 1 && handover == nil {
		primary := targets[0]
		handed, handoverFailed := h.dispatchRoomMessageTargetsWithFallbacksInternal(
			ctx, room, triggerMsg, requestedBy,
			fallbacks[:1], "mention_fallback", greeting, fallbacks[1:], "primary_dispatch_failed",
			&roomDispatchHandover{
				FromAgentID:   uuidToString(primary.Member.AgentID),
				FromAgentName: primary.Agent.Name,
				FromTaskID:    "",
				Reason:        "primary_dispatch_failed",
			})
		if len(handed) > 0 {
			notice := fmt.Sprintf("%s 暂时未能完成，已由备选 %s 接手。", primary.Agent.Name, fallbacks[0].Agent.Name)
			if len(failedTargets) > 0 && strings.Contains(failedTargets[0], "离线") {
				notice = fmt.Sprintf("主对象 %s 当前离线，已由备选 %s 接手。", primary.Agent.Name, fallbacks[0].Agent.Name)
			}
			h.postRoomSystemMessage(ctx, room, notice)
			h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID),
			})
			return handed, nil
		}
		return nil, append(failedTargets, handoverFailed...)
	}
	return created, failedTargets
}

// roomMemberRuntime loads the runtime currently bound to a room member's
// agent. Used by dispatch to decide whether a new-lane reply can start now.
func (h *Handler) roomMemberRuntime(ctx context.Context, agentID pgtype.UUID) (db.AgentRuntime, error) {
	agent, err := h.Queries.GetAgent(ctx, agentID)
	if err != nil {
		return db.AgentRuntime{}, err
	}
	if !agent.RuntimeID.Valid {
		return db.AgentRuntime{}, errors.New("agent has no runtime")
	}
	return h.Queries.GetAgentRuntime(ctx, agent.RuntimeID)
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
