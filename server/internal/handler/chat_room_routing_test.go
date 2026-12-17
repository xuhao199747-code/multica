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
	// Agent.Instructions is deliberately outside deterministic keyword matching.
	instructionsOnly := roomMemberInfo{Agent: testRoomAgent("普通成员", "", "负责代码开发、报错排查和系统架构")}
	if hits := roomMemberMatchedKeywords(instructionsOnly, "帮我看看这段代码的报错"); len(hits) != 0 {
		t.Fatalf("instructions-only agent must not match deterministic keywords, got %v", hits)
	}
	if strings.Contains(roomMemberProfile(instructionsOnly), "代码") {
		t.Fatalf("profile must not include Agent.Instructions: %q", roomMemberProfile(instructionsOnly))
	}
}

func testRoomAgent(name, description, instructions string) db.Agent {
	return db.Agent{Name: name, Description: description, Instructions: instructions}
}
