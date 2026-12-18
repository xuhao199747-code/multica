package handler

import (
	"strings"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestIsRoomGreetingOnly(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"大家好", true},
		{"你们好呀！", true},
		{"@all 大家好", true},
		{"@everyone hello", true},
		{"hello everyone", true},
		{"各位好，我是大王", true},
		{"雷猴", true},
		{"雷猴啊！", true},
		{"在吗", true},
		{"在吗？", true},
		{"有人在吗", true},
		{"有人吗", true},
		{"有人吗？", true},
		{"大家好，帮我看看进度", false},
		{"帮我写代码", false},
		{"继续", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isRoomGreetingOnly(tc.input); got != tc.want {
			t.Errorf("isRoomGreetingOnly(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestIsRoomNoReplyOnly(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"谢谢", true},
		{"谢谢大家！", true},
		{"晚安", true},
		{"👍", true},
		{"👍👍👍", true},
		{"[系统] 大王加入了群聊", true},
		{"系统消息：大王加入了群聊", true},
		{"系统: 大王加入了群聊", true},
		// Non-ASCII/Latin letters are real messages, never "pure symbols".
		{"こんにちは", false},
		{"おはよう", false},
		{"안녕하세요", false},
		{"Привет", false},
		{"ＨＥＬＬＯ", false},
		{"ＯＫ", false},
		// Bare acknowledgements may answer an agent's question: route them.
		{"好的", false},
		{"收到", false},
		{"了解", false},
		{"嗯", false},
		{"哦", false},
		{"ok", false},
		{"雷猴", false},
		{"在吗", false},
		{"有人吗", false},
		{"嗨", false},
		{"谢谢，帮我看下这个报错", false},
		{"好的帮我看看进度", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isRoomNoReplyOnly(tc.input); got != tc.want {
			t.Errorf("isRoomNoReplyOnly(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestParseRoomRouteDecision(t *testing.T) {
	d, err := parseRoomRouteDecision("```json\n{\"action\":\"reply\",\"agents\":[\"研发\"]}\n```")
	if err != nil || d.Action != "reply" || len(d.Agents) != 1 || d.Agents[0] != "研发" {
		t.Fatalf("reply decision = %+v, err=%v", d, err)
	}
	d, err = parseRoomRouteDecision(`{"action":"idle"}`)
	if err != nil || d.Action != "idle" {
		t.Fatalf("idle decision = %+v, err=%v", d, err)
	}
	d, err = parseRoomRouteDecision(`{"continue":true}`)
	if err != nil || d.Action != "continue" {
		t.Fatalf("continue decision = %+v, err=%v", d, err)
	}
	if _, err := parseRoomRouteDecision("not json"); err == nil {
		t.Fatal("invalid route output must fail parsing")
	}
}

func TestRoomMemberKeywordMatch(t *testing.T) {
	dev := roomMemberInfo{Agent: testRoomAgent("研发", "负责代码开发和线上报错排查", "")}
	design := roomMemberInfo{Agent: testRoomAgent("设计", "负责视觉设计、海报和界面配色", "")}
	if hits := roomMemberMatchedKeywords(dev, "帮我看看这段代码的报错"); len(hits) == 0 {
		t.Fatal("dev agent should match code/bug keywords")
	}
	if hits := roomMemberMatchedKeywords(design, "帮我看看这段代码的报错"); len(hits) != 0 {
		t.Fatalf("design agent should not match dev message, got %v", hits)
	}
	if hits := roomMemberMatchedKeywords(design, "帮我做一张海报"); len(hits) == 0 {
		t.Fatal("design agent should match poster keyword")
	}
	if !strings.Contains(roomMemberProfile(dev), "代码") {
		t.Fatal("profile helper lost description")
	}
	// Agent.Instructions is deliberately outside deterministic keyword matching.
	instructionsOnly := roomMemberInfo{Agent: testRoomAgent("普通成员", "", "负责代码开发、报错排查和系统架构")}
	if hits := roomMemberMatchedKeywords(instructionsOnly, "帮我看看这段代码的报错"); len(hits) != 0 {
		t.Fatalf("instructions-only agent must not match deterministic keywords, got %v", hits)
	}
	if strings.Contains(roomMemberProfile(instructionsOnly), "代码") {
		t.Fatalf("profile must not include Agent.Instructions: %q", roomMemberProfile(instructionsOnly))
	}

	// A reviewer's description often names the domains it checks ("代码、功能
	// 和交付验收"). That must not steal a hands-on coding request from R&D;
	// it only matches when the message actually asks for review/acceptance.
	reviewer := roomMemberInfo{Agent: testRoomAgent("京乐-验收", "护廷十三队的代码、功能和交付验收 Agent。", "")}
	devByRole := roomMemberInfo{Agent: testRoomAgent("涅茧利-研发", "护廷十三队的研发执行 Agent，负责实现已确认的任务并完成针对性验证。", "")}
	if hits := roomMemberMatchedKeywords(reviewer, "改一下代码吧"); len(hits) != 0 {
		t.Fatalf("reviewer must not claim hands-on code request, got %v", hits)
	}
	if hits := roomMemberMatchedKeywords(devByRole, "改一下代码吧"); len(hits) == 0 {
		t.Fatal("R&D member described as 研发/实现 should match 代码 request")
	}
	if hits := roomMemberMatchedKeywords(reviewer, "帮我验收一下这次代码改动"); len(hits) == 0 {
		t.Fatal("reviewer should match explicit acceptance request")
	}
	room := db.ChatRoom{LeadAgentID: parseUUID("00000000-0000-0000-0000-000000000009")}
	targets := deterministicRoomKeywordTargets(
		[]roomMemberInfo{reviewer, devByRole},
		room,
		"改一下代码吧",
	)
	if len(targets) != 1 || targets[0].Agent.Name != "涅茧利-研发" {
		t.Fatalf("deterministic targets for 改一下代码吧 = %+v, want only 涅茧利-研发", targets)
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

func TestParseBackendRoomRouteDecisionStrict(t *testing.T) {
	infos := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "赫丽贝尔-设计", "负责视觉设计", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "市丸银-接单", "负责接单", ""),
	}
	good := []struct {
		name    string
		raw     string
		content string
		mode    string
		targets int
	}{
		{"reply_full_name", `{"action":"reply","agents":["赫丽贝尔-设计"]}`, "帮我设计海报", "route_auto", 1},
		{"reply_short_alias", `{"action":"reply","agents":["@赫丽贝尔"]}`, "帮我设计海报", "route_auto", 1},
		{"reply_agent_id", `{"action":"reply","agents":["22222222-2222-2222-2222-222222222222"]}`, "帮我接单", "route_auto", 1},
		{"all_with_group_cue", `{"action":"all","agents":[]}`, "你们给我唱个歌", "route_all", 2},
		{"all_omitted_agents", `{"action":"all"}`, "大家都说说", "route_all", 2},
		{"all_english_word", `{"action":"all","agents":[]}`, "all of you sing a song", "route_all", 2},
		{"leader", `{"action":"leader","agents":[]}`, "群里现在什么情况", "route_leader", 0},
		{"continue", `{"action":"continue","agents":[]}`, "接着把刚才的事说完", "continue", 0},
	}
	for _, tc := range good {
		t.Run("good_"+tc.name, func(t *testing.T) {
			got, err := parseBackendRoomRouteDecision(tc.raw, infos, tc.content)
			if err != nil {
				t.Fatalf("parseBackendRoomRouteDecision(%s): %v", tc.raw, err)
			}
			if got.Mode != tc.mode || len(got.Targets) != tc.targets {
				t.Fatalf("decision(%s) = mode %q targets %d, want %q/%d", tc.raw, got.Mode, len(got.Targets), tc.mode, tc.targets)
			}
		})
	}
	bad := []struct {
		name    string
		raw     string
		content string
	}{
		{"markdown_fence", "```json\n{\"action\":\"leader\",\"agents\":[]}\n```", "问问看"},
		{"plain_text", "leader", "问问看"},
		{"empty", "", "问问看"},
		{"unknown_field", `{"action":"leader","agents":[],"reason":"x"}`, "问问看"},
		{"trailing_json", `{"action":"leader","agents":[]}{"action":"all"}`, "问问看"},
		{"unknown_action", `{"action":"broadcast","agents":[]}`, "问问看"},
		{"non_normalized_action", `{"action":"Leader","agents":[]}`, "问问看"},
		{"reply_empty_agents", `{"action":"reply","agents":[]}`, "帮我看看"},
		{"reply_unknown_member", `{"action":"reply","agents":["不存在"]}`, "帮我看看"},
		{"reply_duplicate_member", `{"action":"reply","agents":["赫丽贝尔-设计","赫丽贝尔-设计"]}`, "帮我看看"},
		{"reply_too_many", `{"action":"reply","agents":["a","b","c","d","e"]}`, "帮我看看"},
		{"leader_with_agents", `{"action":"leader","agents":["赫丽贝尔-设计"]}`, "问问看"},
		{"all_with_agents", `{"action":"all","agents":["赫丽贝尔-设计"]}`, "大家都说说"},
		{"all_without_group_cue", `{"action":"all","agents":[]}`, "帮我看看这个代码"},
		{"all_english_call_substring", `{"action":"all","agents":[]}`, "please call me"},
		{"all_english_install_substring", `{"action":"all","agents":[]}`, "install the package"},
		{"all_english_small_substring", `{"action":"all","agents":[]}`, "make it small"},
		{"all_chinese_single_dou", `{"action":"all","agents":[]}`, "我都知道了"},
		{"idle_with_agents", `{"action":"idle","agents":["市丸银-接单"]}`, "谢谢"},
		{"idle_no_agents", `{"action":"idle","agents":[]}`, "雷猴"},
	}
	for _, tc := range bad {
		t.Run("bad_"+tc.name, func(t *testing.T) {
			if got, err := parseBackendRoomRouteDecision(tc.raw, infos, tc.content); err == nil {
				t.Fatalf("parseBackendRoomRouteDecision(%s) unexpectedly succeeded: %+v", tc.raw, got)
			}
		})
	}
	// Ambiguous short alias shared by two members must be rejected.
	ambiguous := []roomMemberInfo{
		testRoomMemberInfo("11111111-1111-1111-1111-111111111111", "研发-前端", "", ""),
		testRoomMemberInfo("22222222-2222-2222-2222-222222222222", "研发-后端", "", ""),
	}
	if _, err := parseBackendRoomRouteDecision(`{"action":"reply","agents":["研发"]}`, ambiguous, "帮我看看"); err == nil {
		t.Fatal("ambiguous short alias must be rejected")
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
