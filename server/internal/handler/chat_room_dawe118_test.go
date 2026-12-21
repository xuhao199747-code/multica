package handler

import (
	"context"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// DAWE-118 口径变更清单（旧期望 → 新期望）
// 自动求助提升从开放式正则词表收敛为「默认不提升 + 显式信号白名单」：
//  1. 规范 mention 链接指向备选 → true（保持不变）。
//  2. 显式强移交指令（接手/兜底/支援/顶一下/来处理/来解决/帮忙处理/帮忙解决）
//     → true，要求祈使/请求语气且匹配分句无完成态/否定。
//  3. 以下原 true 用例按新口径改为 false：
//     - 「你帮忙看一下」→ false（DAWE-115 泛化直接请求）
//     - 「你帮我看一下」→ false（DAWE-115 泛化直接请求）
//     - 「你帮忙处理一下这个报错」→ false（DAWE-115 泛化直接请求，无请求框架/明确移交对象；「请/麻烦/需要…帮忙处理」仍为 true）
//     - 「你看一下这个问题」→ false（DAWE-115 泛化直接请求）
//     - 「这个我搞不定，你帮忙看一下」→ false（DAWE-115 泛化直接请求）
//     - 「帮我看下这个报错」→ false（泛化弱动作）
//     - 「谁来帮一下」→ false（无明确指向的泛化求助）
//     - 「麻烦你帮忙看一下这个结果」→ false（面向验收的弱动作）
//     - 「你帮忙看一下，已经卡住了」「你帮忙看一下，这个问题已经复现了」「已经卡住了，你帮忙看一下」「之前那个报错，你帮忙看一下」→ false（DAWE-116 症状上下文 + 弱动作）
//     - 「这个你帮忙看一下」→ false（DAWE-116 弱动作）
//     - 「让后端帮忙查一下这个报错」「叫研发帮忙确认一下这个报错」→ false（DAWE-116 第三方弱动作）
//     - 「改好了的部分你帮忙看一下」「已经改好的部分你帮忙看一下」「测试已经通过了，但上线前还是有点担心，你帮忙看一下」→ false（DAWE-117 混合回复中依赖弱动作的用例）
//  4. 第三方强移交指令保留 true：「让后端来接手这个问题」「让后端处理一下这个问题」「叫研发接手处理一下」。
//  5. DAWE-117 混合回复中的强指令保留 true：「……你来接手吧」「……你来接手」。
//  6. DAWE-113/114/115/116/117 全部正常完成反例保持 false。
func TestRoomReplyRequestsHelpDawe118ExplicitSignalsOnly(t *testing.T) {
	const standbyID = "22222222-2222-2222-2222-222222222222"
	const standbyName = "涅茧利-研发"
	standbys := []db.ChatRoomTaskFallback{{FallbackAgentID: parseUUID(standbyID)}}
	h := &Handler{}

	cases := []struct {
		name    string
		content string
		want    bool
	}{
		// 本轮 9 条正常完成交付回复反例。
		{
			name:    "error already fixed and ask user to look",
			content: "报错已经修复了，你看一下。",
			want:    false,
		},
		{
			name:    "timeout issue already fixed and ask user to look",
			content: "超时问题已经修复了，你看一下。",
			want:    false,
		},
		{
			name:    "exception already handled and ask user for help to look",
			content: "这个异常已经处理了，你帮忙看一下。",
			want:    false,
		},
		{
			name:    "failure recovered and ask user to look",
			content: "失败已恢复，你看一下。",
			want:    false,
		},
		{
			name:    "just ran and ask user to look",
			content: "刚跑完，你看一下。",
			want:    false,
		},
		{
			name:    "just released and ask user to look",
			content: "刚发布完，你看一下。",
			want:    false,
		},
		{
			name:    "just ran unit tests and ask user to look",
			content: "刚跑完单测，你看一下。",
			want:    false,
		},
		{
			name:    "just tested and ask user to look",
			content: "刚测完，你看一下。",
			want:    false,
		},
		{
			name:    "just verified and ask user to look",
			content: "刚验证完，你看一下。",
			want:    false,
		},
		// 强求助正例。
		{
			name:    "canonical mention link to standby",
			content: "[@" + standbyName + "](mention://agent/" + standbyID + ") 你来看一下",
			want:    true,
		},
		{
			name:    "explicit takeover second person",
			content: "你来接手",
			want:    true,
		},
		{
			name:    "explicit takeover with trailing ba",
			content: "你来接手吧",
			want:    true,
		},
		{
			name:    "polite takeover request",
			content: "麻烦你接手一下",
			want:    true,
		},
		{
			name:    "polite takeover and handle",
			content: "请接手处理",
			want:    true,
		},
		{
			name:    "need you to take over and handle",
			content: "需要你帮忙接手处理",
			want:    true,
		},
		{
			name:    "explicit support request",
			content: "这个我搞不定，麻烦你支援一下",
			want:    true,
		},
		{
			name:    "question form takeover",
			content: "这个问题你能接手吗？",
			want:    true,
		},
		{
			name:    "third party strong takeover",
			content: "让后端来接手这个问题",
			want:    true,
		},
		{
			name:    "third party strong handle",
			content: "让后端处理一下这个问题",
			want:    true,
		},
		{
			name:    "third party rd takeover",
			content: "叫研发接手处理一下",
			want:    true,
		},
		{
			name:    "problem context before third party takeover",
			content: "已经试过了还是不行，让后端来接手",
			want:    true,
		},
		{
			name:    "problem context before third party handle",
			content: "这个报错已经复现了，让后端处理一下",
			want:    true,
		},
		{
			name:    "mixed reply completed then strong takeover",
			content: "这个报错我已经修复了但另一个又出来了，你来接手吧",
			want:    true,
		},
		{
			name:    "mixed reply failed then strong takeover",
			content: "我改了三次还是不行，你来接手",
			want:    true,
		},
		// 泛化弱动作与新口径下不自动提升的用例。
		{
			name:    "generic ni bangmang kan yixia",
			content: "你帮忙看一下",
			want:    false,
		},
		{
			name:    "generic ni bang wo kan yixia",
			content: "你帮我看一下",
			want:    false,
		},
		{
			name:    "generic ni bangmang chuli yixia",
			content: "你帮忙处理一下这个报错",
			want:    false,
		},
		{
			name:    "generic ni kan yixia wenti",
			content: "你看一下这个问题",
			want:    false,
		},
		{
			name:    "generic request after problem context",
			content: "这个我搞不定，你帮忙看一下",
			want:    false,
		},
		{
			name:    "generic imperative help look",
			content: "帮我看下这个报错",
			want:    false,
		},
		{
			name:    "generic who can help",
			content: "谁来帮一下",
			want:    false,
		},
		{
			name:    "polite generic look at result",
			content: "麻烦你帮忙看一下这个结果",
			want:    false,
		},
		{
			name:    "generic leading this look",
			content: "这个你帮忙看一下",
			want:    false,
		},
		{
			name:    "third party weak check error",
			content: "让后端帮忙查一下这个报错",
			want:    false,
		},
		{
			name:    "third party weak confirm error",
			content: "叫研发帮忙确认一下这个报错",
			want:    false,
		},
		{
			name:    "weak look with stuck symptom after",
			content: "你帮忙看一下，已经卡住了",
			want:    false,
		},
		{
			name:    "weak look with reproduced symptom after",
			content: "你帮忙看一下，这个问题已经复现了",
			want:    false,
		},
		{
			name:    "weak look after stuck context",
			content: "已经卡住了，你帮忙看一下",
			want:    false,
		},
		{
			name:    "weak look after previous error context",
			content: "之前那个报错，你帮忙看一下",
			want:    false,
		},
		{
			name:    "nominalized fixed part weak look",
			content: "改好了的部分你帮忙看一下",
			want:    false,
		},
		{
			name:    "nominalized already fixed part weak look",
			content: "已经改好的部分你帮忙看一下",
			want:    false,
		},
		{
			name:    "tests passed but worried weak look",
			content: "测试已经通过了，但上线前还是有点担心，你帮忙看一下",
			want:    false,
		},
		// 完成态词表不得拦截强移交动词本身（解决/修复/恢复）。
		{
			name:    "please help solve this issue",
			content: "请帮忙解决一下这个问题",
			want:    true,
		},
		{
			name:    "polite help solve this issue",
			content: "麻烦你帮忙解决一下这个问题",
			want:    true,
		},
		{
			name:    "you come solve this issue",
			content: "你来解决一下这个问题",
			want:    true,
		},
		{
			name:    "let backend solve this issue",
			content: "让后端来解决这个问题",
			want:    true,
		},
		{
			name:    "this issue needs you to solve",
			content: "这个问题需要你解决一下",
			want:    true,
		},
		{
			name:    "polite takeover to fix this error",
			content: "麻烦你接手修复这个报错",
			want:    true,
		},
		// 第三方指令排除第一人称：正常完成回复不得误提升。
		{
			name:    "let me handle it",
			content: "让我来处理吧",
			want:    false,
		},
		{
			name:    "let me take over",
			content: "让我来接手吧",
			want:    false,
		},
		{
			name:    "let us handle this issue",
			content: "让我们来处理这个问题",
			want:    false,
		},
		{
			name:    "ask me to take over",
			content: "叫我来接手",
			want:    false,
		},
		{
			name:    "find us to handle",
			content: "找我们来处理",
			want:    false,
		},
		// 第二人称裸「你 + 接手/解决」陈述句与「…后」时间从句不得误提升。
		{
			name:    "statement you solve this issue quickly",
			content: "你解决这个问题很快，已经好了。",
			want:    false,
		},
		{
			name:    "statement you solved this error timely",
			content: "你解决这个报错很及时。",
			want:    false,
		},
		{
			name:    "statement you solved it timely and done",
			content: "你解决得很及时，已经好了。",
			want:    false,
		},
		{
			name:    "temporal clause let backend solve then recovered",
			content: "让后端解决这个问题后，系统恢复了。",
			want:    false,
		},
		{
			name:    "temporal clause let backend solve a bit then recovered",
			content: "让后端解决一下这个问题后，系统恢复了。",
			want:    false,
		},
		{
			name:    "statement you took over this issue smoothly",
			content: "你接手这个问题很顺利",
			want:    false,
		},
		// 带请求特征的第二人称强移交仍为 true。
		{
			name:    "this you take over with trailing ba",
			content: "这个你接手吧",
			want:    true,
		},
		{
			name:    "you solve with trailing yixia",
			content: "你解决一下这个问题",
			want:    true,
		},
		// 否定/声明式强动词仍不得提升。
		{
			name:    "negated takeover request",
			content: "不需要你帮忙接手",
			want:    false,
		},
		{
			name:    "declarative takeover before problems",
			content: "你接手前留下的问题都已修复，验证通过。",
			want:    false,
		},
		{
			name:    "declarative past handoff",
			content: "我已经让后端接手了。",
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
