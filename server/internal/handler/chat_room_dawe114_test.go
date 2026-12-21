package handler

import (
	"context"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRoomReplyRequestsHelpDawe114NormalCompletionStatements(t *testing.T) {
	const standbyID = "22222222-2222-2222-2222-222222222222"
	const standbyName = "涅茧利-研发"
	standbys := []db.ChatRoomTaskFallback{{FallbackAgentID: parseUUID(standbyID)}}
	h := &Handler{}

	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{
			name:    "resolved issue with negated need for help",
			content: "卡住的问题已经解决，不需要你帮忙。",
			want:    false,
		},
		{
			name:    "relative clause describing fixed cache issue",
			content: "帮我改的那个缓存问题已经修复并验证通过。",
			want:    false,
		},
		{
			name:    "declarative mid-sentence handoff to backend",
			content: "我让后端接手后定位到问题，已修复并验证通过。",
			want:    false,
		},
		{
			name:    "declarative statement about problems before takeover",
			content: "你接手前留下的问题都已修复，验证通过。",
			want:    false,
		},
		{
			name:    "gratitude for help already given",
			content: "这次是你帮忙排查的，谢谢。",
			want:    false,
		},
		// Real requests must keep promoting the standby.
		{
			name:    "explicit imperative takeover",
			content: "@" + standbyName + " 我这边卡住了，你来接手",
			want:    true,
		},
		{
			// DAWE-118 口径调整：泛化弱动作（帮忙看一下）不再自动提升。
			name:    "polite request to look",
			content: "麻烦你帮忙看一下这个结果",
			want:    false,
		},
		{
			name:    "need help with handoff request",
			content: "我这边需要帮忙，请接手处理",
			want:    true,
		},
		{
			// DAWE-118 口径调整：无明确指向的泛化求助不再自动提升。
			name:    "asking who can help",
			content: "谁来帮一下",
			want:    false,
		},
		{
			name:    "question form takeover request",
			content: "这个问题你能接手吗？",
			want:    true,
		},
		{
			name:    "request with trailing ba",
			content: "你来接手吧",
			want:    true,
		},
		{
			name:    "canonical mention link to standby",
			content: "[@" + standbyName + "](mention://agent/" + standbyID + ") 你来看一下",
			want:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := h.roomReplyRequestsHelp(context.Background(), db.ChatRoom{}, tc.content, standbys); got != tc.want {
				t.Fatalf("roomReplyRequestsHelp(%q) = %v, want %v", tc.content, got, tc.want)
			}
		})
	}
}
