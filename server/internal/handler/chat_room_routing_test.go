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
}

func testRoomAgent(name, description, instructions string) db.Agent {
	return db.Agent{Name: name, Description: description, Instructions: instructions}
}
func TestManualRoomMentionsWithoutPicker(t *testing.T) {
	lead := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000001"), Role: "leader"}, Agent: db.Agent{Name: "产品队长"}}
	dev := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000002"), Role: "member"}, Agent: db.Agent{Name: "研发同学"}}
	design := roomMemberInfo{Member: db.ChatRoomMember{AgentID: parseUUID("00000000-0000-0000-0000-000000000003"), Role: "member"}, Agent: db.Agent{Name: "设计同学"}}
	infos := []roomMemberInfo{lead, dev, design}

	// Hand-typed plain-text mentions must route even though the composer has no
	// mention picker or auto-completion.
	if targets, all := matchRoomMentions("@研发同学 看下接口报错", infos); all || len(targets) != 1 || targets[0].Agent.Name != "研发同学" {
		t.Fatalf("plain @member match = %+v all=%v", targets, all)
	}
	for _, content := range []string{"@all 都出来", "@全体 都出来", "@everyone roll call"} {
		if targets, all := matchRoomMentions(content, infos); !all || len(targets) != len(infos) {
			t.Fatalf("%q match = %+v all=%v, want all members", content, targets, all)
		}
	}
}
