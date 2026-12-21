package handler

import (
	"context"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRoomReplyRequestsHelpDawe116AcceptanceRequestsAndObjects(t *testing.T) {
	const standbyID = "22222222-2222-2222-2222-222222222222"
	standbys := []db.ChatRoomTaskFallback{{FallbackAgentID: parseUUID(standbyID)}}
	h := &Handler{}

	cases := []struct {
		name    string
		content string
		want    bool
	}{
		// Normal completion replies that ask the user to review/accept the
		// result must not promote the standby.
		{
			name:    "completion asking user to check result",
			content: "改好了，你看一下效果。",
			want:    false,
		},
		{
			name:    "completion asking user to confirm",
			content: "已处理完，你帮忙确认一下。",
			want:    false,
		},
		{
			name:    "completion report about looking at logs",
			content: "帮忙看下日志发现是超时，已经修复。",
			want:    false,
		},
		{
			name:    "statement about fast handling",
			content: "你处理这个问题很快，已经好了。",
			want:    false,
		},
		{
			name:    "statement about recovery after handling",
			content: "你处理完这个问题后已恢复正常。",
			want:    false,
		},
		{
			name:    "appreciation for help",
			content: "你帮忙不少，辛苦。",
			want:    false,
		},
		// DAWE-115 direct requests stay true.
		{
			name:    "direct request ni bangmang kan yixia",
			content: "你帮忙看一下",
			want:    true,
		},
		{
			name:    "direct request ni bang wo kan yixia",
			content: "你帮我看一下",
			want:    true,
		},
		{
			name:    "direct request ni bangmang chuli yixia",
			content: "你帮忙处理一下这个报错",
			want:    true,
		},
		{
			name:    "direct request ni kan yixia",
			content: "你看一下这个问题",
			want:    true,
		},
		{
			name:    "direct request after context clause",
			content: "这个我搞不定，你帮忙看一下",
			want:    true,
		},
		// DAWE-116 missed help requests with objects or leading context.
		{
			name:    "let backend take over the issue",
			content: "让后端来接手这个问题",
			want:    true,
		},
		{
			name:    "let backend check this error",
			content: "让后端帮忙查一下这个报错",
			want:    true,
		},
		{
			name:    "ask rd to confirm this error",
			content: "叫研发帮忙确认一下这个报错",
			want:    true,
		},
		{
			name:    "let backend handle this issue",
			content: "让后端处理一下这个问题",
			want:    true,
		},
		{
			name:    "leading this before direct request",
			content: "这个你帮忙看一下",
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
