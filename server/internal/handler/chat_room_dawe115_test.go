package handler

import (
	"context"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRoomReplyRequestsHelpDawe115CompletedStatementsDoNotPromote(t *testing.T) {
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
			name:    "declarative report with let-help-checked-completed",
			content: "让后端帮忙查了一下，已经修复。",
			want:    false,
		},
		{
			name:    "declarative report with let-help-looked-completed",
			content: "让后端帮忙看了一下，已经修复。",
			want:    false,
		},
		{
			name:    "declarative report with ask-rd-confirm-completed",
			content: "叫研发帮忙确认了一下，已经解决。",
			want:    false,
		},
		{
			name:    "declarative report with find-colleague-look-completed",
			content: "找同事帮忙看了一下，已解决。",
			want:    false,
		},
		{
			name:    "declarative report with help-handled-completed",
			content: "帮忙处理好了这个问题。",
			want:    false,
		},
		{
			name:    "declarative report with help-me-handled-completed",
			content: "帮我处理好了这个报错。",
			want:    false,
		},
		// DAWE-114 normal completion statements stay false.
		{
			name:    "dawe114 negated need for help",
			content: "卡住的问题已经解决，不需要你帮忙。",
			want:    false,
		},
		{
			name:    "dawe114 relative clause describing fixed cache issue",
			content: "帮我改的那个缓存问题已经修复并验证通过。",
			want:    false,
		},
		{
			name:    "dawe114 declarative mid-sentence handoff",
			content: "我让后端接手后定位到问题，已修复并验证通过。",
			want:    false,
		},
		{
			name:    "dawe114 declarative statement before takeover",
			content: "你接手前留下的问题都已修复，验证通过。",
			want:    false,
		},
		{
			name:    "dawe114 gratitude for help already given",
			content: "这次是你帮忙排查的，谢谢。",
			want:    false,
		},
		// DAWE-118 口径调整：泛化「直接请求」弱动作（你帮忙看一下 /
		// 你帮忙处理一下 / 你看一下）不再触发自动提升，必须使用规范
		// mention 或明确强移交指令（如「你来接手」）。
		{
			name:    "dawe118 generic direct request ni bangmang kan yixia",
			content: "你帮忙看一下",
			want:    false,
		},
		{
			name:    "dawe118 generic direct request ni bang wo kan yixia",
			content: "你帮我看一下",
			want:    false,
		},
		{
			name:    "dawe118 generic direct request ni bangmang chuli yixia",
			content: "你帮忙处理一下这个报错",
			want:    false,
		},
		{
			name:    "dawe118 generic direct request ni kan yixia",
			content: "你看一下这个问题",
			want:    false,
		},
		{
			name:    "dawe118 generic direct request after context clause",
			content: "这个我搞不定，你帮忙看一下",
			want:    false,
		},
		// Existing real help requests stay true.
		{
			name:    "imperative takeover with name",
			content: "@" + standbyName + " 我这边卡住了，你来接手",
			want:    true,
		},
		{
			name:    "polite ask to look",
			content: "麻烦你帮忙看一下这个结果",
			want:    false,
		},
		{
			name:    "need help with handoff",
			content: "我这边需要帮忙，请接手处理",
			want:    true,
		},
		{
			name:    "asking who can help",
			content: "谁来帮一下",
			want:    false,
		},
		{
			name:    "question-form takeover",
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
		{
			name:    "direct imperative at sentence start",
			content: "帮我看下这个报错",
			want:    false,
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
