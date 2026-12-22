package handler

import (
	"context"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRoomReplyRequestsHelpDawe117DeliveryRepliesAndMixedRequests(t *testing.T) {
	const standbyID = "22222222-2222-2222-2222-222222222222"
	standbys := []db.ChatRoomTaskFallback{{FallbackAgentID: parseUUID(standbyID)}}
	h := &Handler{}

	cases := []struct {
		name    string
		content string
		want    bool
	}{
		// Normal delivery replies whose result wording is outside the old
		// completion vocabulary: asking the user to review is not a help request.
		{
			name:    "deployed and ask user to look",
			content: "已重启，你看一下。",
			want:    false,
		},
		{
			name:    "restarted and ask user to look",
			content: "重启了一下，你看一下。",
			want:    false,
		},
		{
			name:    "rerun and ask user to look",
			content: "重新跑了一遍，你看一下。",
			want:    false,
		},
		{
			name:    "adjusted and ask user for help to look",
			content: "调了一下，你帮忙看一下。",
			want:    false,
		},
		{
			name:    "log checked and ask user for help to look",
			content: "日志看过了，你帮忙看一下。",
			want:    false,
		},
		{
			name:    "tried without problem and ask user to look",
			content: "试了一下没问题，你看一下。",
			want:    false,
		},
		{
			name:    "all checked and ask user to look",
			content: "都检查过了，你看一下。",
			want:    false,
		},
		{
			name:    "deployed and ask user to look",
			content: "已部署，你看一下。",
			want:    false,
		},
		{
			name:    "build passed and ask user for help to look",
			content: "构建通过了，你帮忙看一下。",
			want:    false,
		},
		// Mixed replies: completed part reported first, then a real help request.
		{
			name:    "fixed this error but another appeared take over",
			content: "这个报错我已经修复了但另一个又出来了，你来接手吧",
			want:    true,
		},
		{
			name:    "tried three times still broken take over",
			content: "我改了三次还是不行，你来接手",
			want:    true,
		},
		{
			// DAWE-118 口径调整：弱动作「你帮忙看一下」不再触发自动提升。
			name:    "dawe118 nominalized fixed part weak look request",
			content: "改好了的部分你帮忙看一下",
			want:    false,
		},
		{
			name:    "dawe118 nominalized already-fixed part weak look request",
			content: "已经改好的部分你帮忙看一下",
			want:    false,
		},
		{
			name:    "everything normal ask user to look",
			content: "一切正常，你看一下。",
			want:    false,
		},
		{
			// DAWE-118 口径调整：弱动作「你帮忙看一下」不再触发自动提升。
			name:    "dawe118 tests passed but worried before release weak look request",
			content: "测试已经通过了，但上线前还是有点担心，你帮忙看一下",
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
