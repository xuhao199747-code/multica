package handler

import (
	"context"
	"strings"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRoomMentionRouteResolutionDawe113EnglishWordsAreNotParallel(t *testing.T) {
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
	linkPrefix := "[@冬狮郎-接单](mention://agent/11111111-1111-1111-1111-111111111111) " +
		"[@涅茧利-研发](mention://agent/22222222-2222-2222-2222-222222222222) "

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
			name:         "install is not all",
			input:        "@冬狮郎-接单 @涅茧利-研发 请先 install 依赖再看",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "ambiguous",
		},
		{
			name:         "call is not all",
			input:        "@冬狮郎-接单 @涅茧利-研发 call 这个接口有问题",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "ambiguous",
		},
		{
			name:         "fallback is not all",
			input:        "@冬狮郎-接单 @涅茧利-研发 走 fallback 逻辑处理一下",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "ambiguous",
		},
		{
			name:         "canonical mention links with install are not parallel",
			input:        linkPrefix + "请先 install 依赖再看",
			wantTargets:  "冬狮郎-接单",
			wantFallback: "涅茧利-研发",
			wantMode:     "mention_fallback",
			wantReason:   "ambiguous",
		},
		{
			name:        "explicit parallel still works for duchen",
			input:       "@冬狮郎-接单 @涅茧利-研发 都出来",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:        "explicit parallel with nimen yiqi",
			input:       "@冬狮郎-接单 @涅茧利-研发 你们一起看一下",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:        "explicit parallel with fenbie",
			input:       "@冬狮郎-接单 @涅茧利-研发 分别看一下",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:        "explicit parallel with gezi",
			input:       "@冬狮郎-接单 @涅茧利-研发 各自负责一块",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:        "explicit parallel with tongshi",
			input:       "@冬狮郎-接单 @涅茧利-研发 同时处理",
			wantTargets: "冬狮郎-接单,涅茧利-研发",
			wantMode:    "mention_parallel",
		},
		{
			name:        "at all still dispatches everyone",
			input:       "@all 都出来",
			wantTargets: "冬狮郎-接单,涅茧利-研发,白哉-设计",
			wantAll:     true,
			wantMode:    "mention_all",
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

func TestRoomReplyRequestsHelpDawe113ExplicitSignalsOnly(t *testing.T) {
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
			name:    "normal completion mentioning taking over and frozen cache",
			content: "已经改好了：这个任务我接手后定位到缓存卡住了，现已修复并恢复正常。",
			want:    false,
		},
		{
			name:    "normal completion with negated unsolvable phrase",
			content: "没有解决不了的问题，已经全部修复并验证通过。",
			want:    false,
		},
		{
			name:    "normal completion with plain-text standby name",
			content: "已完成修改并验证通过，结果已同步给 " + standbyName + " 知悉。",
			want:    false,
		},
		{
			name:    "negated help request",
			content: "不需要帮忙，已经处理完成。",
			want:    false,
		},
		{
			name:    "past declarative handoff",
			content: "我已经让" + standbyName + "接手了。",
			want:    false,
		},
		{
			name:    "explicit request with plain @ name",
			content: "@" + standbyName + " 我这边卡住了，你来接手",
			want:    true,
		},
		{
			name:    "canonical mention link to standby",
			content: "[@" + standbyName + "](mention://agent/" + standbyID + ") 你来看一下",
			want:    true,
		},
		{
			name:    "explicit request for help",
			content: "我这边需要帮忙，请接手处理",
			want:    true,
		},
		{
			name:    "explicit request for support",
			content: "这个我搞不定，麻烦你支援一下",
			want:    true,
		},
		{
			// DAWE-118 口径调整：泛化弱动作（帮我看下）不再自动提升。
			name:    "generic look request no longer promotes",
			content: "帮我看下这个报错",
			want:    false,
		},
		{
			// DAWE-118 口径调整：无明确指向的泛化求助（谁来帮一下）不再自动提升。
			name:    "asking who can help no longer promotes",
			content: "谁来帮一下",
			want:    false,
		},
		{
			name:    "explicit request needing standby to take over",
			content: "这边需要 @" + standbyName + " 接手处理",
			want:    true,
		},
		{
			// DAWE-118 口径调整：面向验收的弱动作（帮忙看一下）不再自动提升。
			name:    "polite generic look request no longer promotes",
			content: "麻烦你帮忙看一下这个结果",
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
