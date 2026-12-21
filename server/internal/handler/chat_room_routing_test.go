package handler

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestParseRoomRouteDecision(t *testing.T) {
	d, err := parseRoomRouteDecision("```json\n{\"action\":\"reply\",\"agents\":[\"研发\"]}\n```")
	if err != nil || d.Action != "reply" || len(d.Agents) != 1 || d.Agents[0] != "研发" {
		t.Fatalf("reply decision = %+v, err=%v", d, err)
	}
	d, err = parseRoomRouteDecision(`{"action":"leader"}`)
	if err != nil || d.Action != "leader" || len(d.Agents) != 0 {
		t.Fatalf("leader decision = %+v, err=%v", d, err)
	}
	d, err = parseRoomRouteDecision(`{"action":"continue"}`)
	if err != nil || d.Action != "continue" {
		t.Fatalf("continue decision = %+v, err=%v", d, err)
	}
	four := `{"action":"reply","agents":["一","二","三","四"]}`
	if d, err = parseRoomRouteDecision(four); err != nil || len(d.Agents) != 4 {
		t.Fatalf("four-agent decision = %+v, err=%v", d, err)
	}
	for _, raw := range []string{
		"not json",
		`{"action":"idle"}`,
		`{"action":"all","agents":[]}`,
		`{"action":"everyone"}`,
		`{"action":"continue","continue":true}`,
		`{"action":"reply","agents":[]}`,
		`{"action":"reply","agents":["一","二","三","四","五"]}`,
		`{"action":"leader","agents":["研发"]}`,
		`{"action":"reply","agents":["研发"],"extra":true}`,
		`{"action":"unknown"}`,
		`{}`,
	} {
		if _, err := parseRoomRouteDecision(raw); err == nil {
			t.Errorf("parseRoomRouteDecision(%s) succeeded, want error", raw)
		}
	}
}

func TestRoomRouteAgentResolutionIsExactOrUnambiguous(t *testing.T) {
	lead := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000001"), Role: "leader"}, Agent: db.Agent{Name: "产品队长"}}
	dev := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000002"), Role: "member"}, Agent: db.Agent{Name: "研发-前端"}}
	dev2 := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000003"), Role: "member"}, Agent: db.Agent{Name: "研发-后端"}}
	design := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000004"), Role: "member"}, Agent: db.Agent{Name: "设计-视觉"}}
	infos := []roomMemberInfo{lead, dev, dev2, design}
	for _, tc := range []struct {
		token string
		want  string
	}{
		{"研发-前端", "00000000-0000-0000-0000-000000000002"},
		{"@设计-视觉", "00000000-0000-0000-0000-000000000004"},
		{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000001"},
	} {
		info, ok := resolveRoomRouteAgent(tc.token, infos)
		if !ok || uuidToString(info.Member.AgentID) != tc.want {
			t.Fatalf("resolveRoomRouteAgent(%q) = %+v ok=%v, want %s", tc.token, info, ok, tc.want)
		}
	}
	// Ambiguous short alias and unknown names must not guess a member.
	for _, token := range []string{"研发", "错的人", ""} {
		if info, ok := resolveRoomRouteAgent(token, infos); ok {
			t.Fatalf("resolveRoomRouteAgent(%q) = %+v, want unresolved", token, info)
		}
	}
}

func testRoomAgent(name, description, instructions string) db.Agent {
	return db.Agent{Name: name, Description: description, Instructions: instructions}
}

func TestManualRoomMentionsWithoutPicker(t *testing.T) {
	lead := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000001"), Role: "leader"}, Agent: db.Agent{Name: "产品队长"}}
	dev := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000002"), Role: "member"}, Agent: db.Agent{Name: "研发同学"}}
	design := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000003"), Role: "member"}, Agent: db.Agent{Name: "设计同学"}}
	infos := []roomMemberInfo{lead, dev, design}

	// Hand-typed plain-text mentions must route as well as picker-selected
	// canonical markdown mention links.
	if targets, all := matchRoomMentions("@研发同学 看下接口报错", infos); all || len(targets) != 1 || targets[0].Agent.Name != "研发同学" {
		t.Fatalf("plain @member match = %+v all=%v", targets, all)
	}
	for _, content := range []string{
		"@all 都出来",
		"@全体 都出来",
		"@everyone roll call",
		"@所有人 都出来",
		"[@所有人](mention://all/all) 都出来",
	} {
		if targets, all := matchRoomMentions(content, infos); !all || len(targets) != len(infos) {
			t.Fatalf("%q match = %+v all=%v, want all members", content, targets, all)
		}
	}
}

func TestPickerMentionLinkRoutesAgent(t *testing.T) {
	lead := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000001"), Role: "leader"}, Agent: db.Agent{Name: "产品队长"}}
	dev := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000002"), Role: "member"}, Agent: db.Agent{Name: "研发同学"}}
	design := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000003"), Role: "member"}, Agent: db.Agent{Name: "设计同学"}}
	infos := []roomMemberInfo{lead, dev, design}

	// The group mention picker inserts `[@Name](mention://agent/<uuid>)`.
	content := "[@研发同学](mention://agent/00000000-0000-0000-0000-000000000002) 看下接口报错"
	targets, all := matchRoomMentions(content, infos)
	if all || len(targets) != 1 || targets[0].Agent.Name != "研发同学" {
		t.Fatalf("picker mention link match = %+v all=%v, want only 研发同学", targets, all)
	}

	// Picking Everyone in the room picker inserts the canonical all mention;
	// a human member mention (Me) must not be mistaken for a room agent.
	selfLink := "[@我](mention://member/00000000-0000-0000-0000-000000000099) 看下"
	if targets, all := matchRoomMentions(selfLink, infos); all || len(targets) != 0 {
		t.Fatalf("member mention match = %+v all=%v, want no agent targets", targets, all)
	}
}

func TestIsRoomNaturalAllCall(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"都出来嗨", true},
		{"都出来嗨！", true},
		{"出来嗨", true},
		{"出来嗨呀", true},
		{"大家都说说", true},
		{"全员", true},
		{"出来报到", true},
		{"你们都在吗", true},
		{"全体出来报到", true},
		{"都别潜水了，都出来说说", true},
		{"都来报个数", true},
		{"报个数", false},
		{"@all 都出来", true},
		{"帮我看下全员大会的通知", false},
		{"帮我写代码", false},
		{"这个方案全员讨论过了吗", false},
		{"让冬狮郎处理一下", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isRoomNaturalAllCall(tc.input); got != tc.want {
			t.Errorf("isRoomNaturalAllCall(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func testRoomMemberInfo(agentID, name, description, instructions string) roomMemberInfo {
	return roomMemberInfo{
		Member: db.ChatRoomMember{AgentID: parseUUID(agentID)},
		Agent:  testRoomAgent(name, description, instructions),
	}
}

func TestMatchRoomMentionsSupportsFullNameAndShortAlias(t *testing.T) {
	infos := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "冬狮郎-研发", "", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "白哉-设计", "", ""),
		testRoomMemberInfo("44444444-4444-4444-4444-444444444444", "市丸银-接单", "", ""),
	}
	for _, content := range []string{"@冬狮郎 你来看下", "@冬狮郎-研发 你来看下"} {
		targets, all := matchRoomMentions(content, infos)
		if all || len(targets) != 1 || uuidToString(targets[0].Member.AgentID) != "11111111-1111-1111-1111-111111111111" {
			t.Fatalf("matchRoomMentions(%q) = %+v all=%v, want only 冬狮郎", content, targets, all)
		}
	}
	if targets, all := matchRoomMentions("冬狮郎你来看下", infos); all || len(targets) != 0 {
		t.Fatalf("plain name without @ must not match @mention path: %+v", targets)
	}
}

func TestMatchRoomPlainNameCalloutsConservative(t *testing.T) {
	infos := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "冬狮郎-研发", "", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "白哉-设计", "", ""),
	}
	names := func(in []roomMemberInfo) string {
		var out []string
		for _, info := range in {
			out = append(out, info.Agent.Name)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		input string
		want  string
	}{
		{"冬狮郎、白哉出来报到", "冬狮郎-研发,白哉-设计"},
		{"冬狮郎，你来看下这个问题", "冬狮郎-研发"},
		{"让冬狮郎来看看", "冬狮郎-研发"},
		{"这件事冬狮郎已经做过了", ""},
		{"团队里白哉做得很好", ""},
		{"市丸银负责接单和跟进，白哉负责设计", ""},
		{"@冬狮郎 你来看下", ""},
	}
	for _, tc := range cases {
		if got := names(matchRoomPlainNameCallouts(tc.input, infos)); got != tc.want {
			t.Errorf("matchRoomPlainNameCallouts(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestAmbiguousShortAliasesAreNotSelected(t *testing.T) {
	infos := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "研发-前端", "", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "研发-后端", "", ""),
		testRoomMemberInfo("33333333-3333-3333-3333-333333333333", "设计-视觉", "", ""),
	}
	// Duplicate short alias "研发" must not select both members or guess one.
	if targets, _ := matchRoomMentions("@研发 你来看下", infos); len(targets) != 0 {
		t.Fatalf("@研发 ambiguous alias selected %+v, want none", targets)
	}
	if targets := matchRoomPlainNameCallouts("研发，你来看下", infos); len(targets) != 0 {
		t.Fatalf("plain 研发 ambiguous alias selected %+v, want none", targets)
	}
	// Unique full names still resolve exactly one member.
	targets, _ := matchRoomMentions("@研发-前端 你来看下", infos)
	if len(targets) != 1 || uuidToString(targets[0].Member.AgentID) != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("@研发-前端 targets = %+v, want only 研发-前端", targets)
	}
	plain := matchRoomPlainNameCallouts("研发-后端，你来看下", infos)
	if len(plain) != 1 || uuidToString(plain[0].Member.AgentID) != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("plain 研发-后端 targets = %+v, want only 研发-后端", plain)
	}
	// Unique alias stays usable.
	targets, _ = matchRoomMentions("@设计 你来看下", infos)
	if len(targets) != 1 || uuidToString(targets[0].Member.AgentID) != "33333333-3333-3333-3333-333333333333" {
		t.Fatalf("@设计 targets = %+v, want only 设计-视觉", targets)
	}
}

func TestParseRoomRememberForgetCommands(t *testing.T) {
	rememberCases := map[string]string{
		"记住：大王喜欢简洁回答":              "大王喜欢简洁回答",
		"请记住: 回复要短":                "回复要短",
		"帮我记一下，项目使用 Go":            "项目使用 Go",
		"记住 以后先给结论":                "以后先给结论",
		"remember: answer briefly": "answer briefly",
	}
	for input, want := range rememberCases {
		got, ok := parseRoomRememberCommand(input)
		if !ok || got != want {
			t.Errorf("parseRoomRememberCommand(%q) = %q,%v want %q,true", input, got, ok, want)
		}
	}
	if got, ok := parseRoomRememberCommand("记住我喜欢简洁回答"); !ok || got != "我喜欢简洁回答" {
		t.Errorf("parseRoomRememberCommand remembered=%q ok=%v, want 我喜欢简洁回答", got, ok)
	}
	for _, input := range []string{"我还记得吗", "我记住了", "普通聊天"} {
		if _, ok := parseRoomRememberCommand(input); ok {
			t.Errorf("parseRoomRememberCommand(%q) should not match normal prose", input)
		}
	}
	forgetCases := map[string]string{
		"忘掉：旧规则":           "旧规则",
		"忘记 过期事实":          "过期事实",
		"删除群记忆：旧规则":        "旧规则",
		"forget: old fact": "old fact",
	}
	for input, want := range forgetCases {
		got, ok := parseRoomForgetCommand(input)
		if !ok || got != want {
			t.Errorf("parseRoomForgetCommand(%q) = %q,%v want %q,true", input, got, ok, want)
		}
	}
	for _, input := range []string{"忘掉", "删掉这个文件", "普通聊天"} {
		if _, ok := parseRoomForgetCommand(input); ok {
			t.Errorf("parseRoomForgetCommand(%q) should not match normal prose", input)
		}
	}
}

func TestRoomRoutingPendingUsesTransientRoomField(t *testing.T) {
	now := time.Now()
	pending := db.ChatRoom{RoutingStartedAt: pgtype.Timestamptz{Time: now, Valid: true}}
	if !roomRoutingPending(pending) {
		t.Fatal("fresh routing_started_at should report routing pending")
	}
	empty := db.ChatRoom{}
	if roomRoutingPending(empty) {
		t.Fatal("room without routing_started_at must not report routing pending")
	}
	stale := db.ChatRoom{RoutingStartedAt: pgtype.Timestamptz{Time: now.Add(-chatRoomRoutingPendingStaleAfter - time.Second), Valid: true}}
	if roomRoutingPending(stale) {
		t.Fatal("stale routing_started_at must expire instead of sticking forever")
	}
}

func TestRoomRoutingEnvOverrides(t *testing.T) {
	t.Setenv(chatRoomRouteBudgetEnv, "")
	t.Setenv(chatRoomRouteCoalesceEnv, "")
	t.Setenv(chatRoomContinuationWindowEnv, "")
	if got := chatRoomRouteWaitBudget(); got != defaultChatRoomRouteWaitBudget {
		t.Fatalf("default route budget = %s", got)
	}
	if got := chatRoomContinuationWindow(); got != 10*time.Minute {
		t.Fatalf("default continuation window = %s, want 10m", got)
	}
	t.Setenv(chatRoomRouteBudgetEnv, "2500")
	t.Setenv(chatRoomRouteCoalesceEnv, "0")
	t.Setenv(chatRoomContinuationWindowEnv, "60000")
	if got := chatRoomRouteWaitBudget(); got != 2500*time.Millisecond {
		t.Fatalf("override route budget = %s, want 2.5s", got)
	}
	if got := chatRoomRouteCoalesceWindow(); got != 0 {
		t.Fatalf("override coalesce window = %s, want 0", got)
	}
	if got := chatRoomContinuationWindow(); got != time.Minute {
		t.Fatalf("override continuation window = %s, want 1m", got)
	}
}

func TestRoomTaskRouteMetadataClassification(t *testing.T) {
	fallback := db.ChatRoomTask{Metadata: []byte(`{"route_mode":"leader_fallback","route_source":"fallback"}`)}
	if !roomTaskUsesFallbackRoute(fallback) {
		t.Fatal("leader_fallback metadata not detected")
	}
	reminder := db.ChatRoomTask{Metadata: []byte(`{"route_mode":"reminder","route_source":"reminder"}`)}
	if roomTaskUsesFallbackRoute(reminder) || !roomTaskUsesReminderRoute(reminder) {
		t.Fatal("reminder metadata misclassified")
	}
	normal := db.ChatRoomTask{Metadata: []byte(`{"route_mode":"continue","route_source":"explicit_rule"}`)}
	if roomTaskUsesFallbackRoute(normal) || roomTaskUsesReminderRoute(normal) {
		t.Fatal("explicit rule task misclassified")
	}
}

func TestRoomMentionRouteResolutionSemantics(t *testing.T) {
	infos := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "冬狮郎-接单", "", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "涅茧利-研发", "", ""),
		testRoomMemberInfo("33333333-3333-3333-3333-333333333333", "白哉-设计", "", ""),
	}
	names := func(in []roomMemberInfo) string {
		var out []string
		for _, info := range in {
			out = append(out, info.Agent.Name)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		name         string
		input        string
		wantTargets  string
		wantFallback string
		wantAll      bool
		wantMode     string
		wantReason   string
	}{
		{
			name:        "single mention",
			input:       "@冬狮郎-接单 按这个改",
			wantTargets: "冬狮郎-接单",
			wantMode:    "mention",
		},
		{
			name:        "at all",
			input:       "@all 都出来",
			wantTargets: "冬狮郎-接单,涅茧利-研发,白哉-设计",
			wantAll:     true,
			wantMode:    "mention_all",
		},
		{
			name:         "conditional fallback",
			input:        "@冬狮郎-接单 按这个改；如果还是卡着，@涅茧利-研发 直接接手。",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "conditional",
		},
		{
			name:         "conditional fallback with mention links",
			input:        "[@冬狮郎-接单](mention://agent/11111111-1111-1111-1111-111111111111) 先做；不行再 [@涅茧利-研发](mention://agent/22222222-2222-2222-2222-222222222222) 接手",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "conditional",
		},
		{
			name:        "explicit parallel together",
			input:       "@冬狮郎-接单 @涅茧利-研发 你们一起看一下",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:        "explicit parallel separately",
			input:       "@冬狮郎-接单，@涅茧利-研发 你们分别看一下",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:         "unknown multi mention only first runs",
			input:        "@冬狮郎-接单 @涅茧利-研发 处理一下",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "ambiguous",
		},
		{
			name:         "order follows text not roster",
			input:        "@涅茧利-研发 先看；@冬狮郎-接单 也看看",
			wantTargets:  "涅茧利-研发",
			wantFallback: "冬狮郎-接单",
			wantMode:     "mention_fallback",
			wantReason:   "ambiguous",
		},
		{
			name:         "duplicate mention deduped",
			input:        "@冬狮郎-接单 先改；如果卡住，@涅茧利-研发 接手，再 @涅茧利-研发 兜底",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "conditional",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			targets, fallbacks, all, mode, reason := roomMentionRouteResolution(tc.input, infos)
			if names(targets) != tc.wantTargets || names(fallbacks) != tc.wantFallback ||
				all != tc.wantAll || mode != tc.wantMode || reason != tc.wantReason {
				t.Fatalf("roomMentionRouteResolution(%q) = targets[%s] fallbacks[%s] all=%v mode=%s reason=%s; want targets[%s] fallbacks[%s] all=%v mode=%s reason=%s",
					tc.input, names(targets), names(fallbacks), all, mode, reason,
					tc.wantTargets, tc.wantFallback, tc.wantAll, tc.wantMode, tc.wantReason)
			}
		})
	}
}

func TestMatchRoomMentionsOrderedPreservesTextOrder(t *testing.T) {
	infos := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "冬狮郎-接单", "", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "涅茧利-研发", "", ""),
	}
	ordered := matchRoomMentionsOrdered("@涅茧利 先看，然后 @冬狮郎 接手", infos)
	if len(ordered) != 2 || ordered[0].Agent.Name != "涅茧利-研发" || ordered[1].Agent.Name != "冬狮郎-接单" {
		t.Fatalf("ordered mentions = %+v, want 涅茧利-研发 then 冬狮郎-接单", ordered)
	}
}
