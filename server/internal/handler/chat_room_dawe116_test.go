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
		{
			name:    "completion asking user to check effect after done",
			content: "可以了，你帮忙看看效果。",
			want:    false,
		},
		{
			name:    "completion no-problem asking user to check effect",
			content: "没问题了，你帮忙看看效果。",
			want:    false,
		},
		{
			name:    "narrative about checking logs without completion marker",
			content: "帮忙看下日志发现是超时。",
			want:    false,
		},
		// A completed-result clause before the request is still a completion
		// report asking the user to review, not a request to a standby.
		{
			name:    "fixed then ask to look",
			content: "改好了，你看一下。",
			want:    false,
		},
		{
			name:    "repaired then ask for help to look",
			content: "修好了，你帮忙看一下。",
			want:    false,
		},
		{
			name:    "already handled then ask for help to look",
			content: "已处理完，你帮忙看一下。",
			want:    false,
		},
		{
			name:    "already fixed then ask to look",
			content: "已经改好了，你看一下。",
			want:    false,
		},
		{
			name:    "all fixed then ask to look at the issue",
			content: "都改好了，你看一下这个问题。",
			want:    false,
		},
		{
			name:    "finished then ask to look",
			content: "弄完了，你看一下。",
			want:    false,
		},
		{
			name:    "ready then ask to look",
			content: "可以了，你看一下。",
			want:    false,
		},
		{
			name:    "recovered then ask to look",
			content: "已经恢复了，你看一下。",
			want:    false,
		},
		{
			name:    "issue resolved then ask for help to look",
			content: "问题解决了，你帮忙看一下。",
			want:    false,
		},
		{
			name:    "fixed then politely ask to look",
			content: "改好了，请你看一下。",
			want:    false,
		},
		{
			name:    "fixed then politely ask for help to look",
			content: "改好了，请帮忙看一下。",
			want:    false,
		},
		{
			name:    "fixed then ask with trouble for help to look",
			content: "改好了，麻烦你帮忙看一下。",
			want:    false,
		},
		// DAWE-118 口径调整：症状上下文 + 泛化弱动作（你帮忙看一下）不再自动提升。
		{
			name:    "dawe118 weak look request followed by stuck symptom",
			content: "你帮忙看一下，已经卡住了",
			want:    false,
		},
		{
			name:    "dawe118 weak look request followed by reproduced symptom",
			content: "你帮忙看一下，这个问题已经复现了",
			want:    false,
		},
		{
			name:    "dawe118 weak look request after stuck context",
			content: "已经卡住了，你帮忙看一下",
			want:    false,
		},
		{
			name:    "already tried context before handoff",
			content: "已经试过了还是不行，让后端来接手",
			want:    true,
		},
		{
			name:    "already reproduced context before handoff",
			content: "这个报错已经复现了，让后端处理一下",
			want:    true,
		},
		{
			name:    "dawe118 weak look request after previous error",
			content: "之前那个报错，你帮忙看一下",
			want:    false,
		},
		// DAWE-118 口径调整：DAWE-115 的泛化直接请求正例改为不提升。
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
		// DAWE-118 口径调整：第三方强移交指令保留提升；弱动作改为不提升。
		{
			name:    "let backend take over the issue",
			content: "让后端来接手这个问题",
			want:    true,
		},
		{
			name:    "dawe118 let backend check this error no longer promotes",
			content: "让后端帮忙查一下这个报错",
			want:    false,
		},
		{
			name:    "dawe118 ask rd to confirm this error no longer promotes",
			content: "叫研发帮忙确认一下这个报错",
			want:    false,
		},
		{
			name:    "let backend handle this issue",
			content: "让后端处理一下这个问题",
			want:    true,
		},
		{
			name:    "dawe118 leading this before weak direct request",
			content: "这个你帮忙看一下",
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
