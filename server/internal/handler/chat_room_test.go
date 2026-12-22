package handler

import (
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestContainsRoomAllMention(t *testing.T) {
	cases := map[string]bool{
		"@all 大家好":    true,
		"@ALL please": true,
		"@全体 开工":      true,
		"@Alice 你好":   false,
		"普通消息":        false,
	}
	for input, want := range cases {
		if got := containsRoomAllMention(input); got != want {
			t.Errorf("containsRoomAllMention(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestValidateRoomMemoryText(t *testing.T) {
	if err := validateRoomMemoryText(""); err == nil {
		t.Fatal("empty memory must be rejected")
	}
	if err := validateRoomMemoryText(strings.Repeat("a", 501)); err == nil {
		t.Fatal("overlong memory must be rejected")
	}
	if err := validateRoomMemoryText(strings.Repeat("字", 500)); err != nil {
		t.Fatalf("500 chars must be accepted: %v", err)
	}
}

func TestParseChatRoomMemoryOpsStripsFences(t *testing.T) {
	raw := "```json\n{\"add\":[{\"text\":\"大王喜欢简洁回答\"}],\"update\":[{\"id\":\"m1\",\"text\":\"new\"}],\"forget\":[{\"id\":\"m2\"}]}\n```"
	ops, err := parseChatRoomMemoryOps(raw)
	if err != nil {
		t.Fatalf("parse ops: %v", err)
	}
	if len(ops.Add) != 1 || ops.Add[0].Text != "大王喜欢简洁回答" {
		t.Fatalf("unexpected add ops: %+v", ops.Add)
	}
	if len(ops.Update) != 1 || ops.Update[0].ID != "m1" {
		t.Fatalf("unexpected update ops: %+v", ops.Update)
	}
	if len(ops.Forget) != 1 || ops.Forget[0].ID != "m2" {
		t.Fatalf("unexpected forget ops: %+v", ops.Forget)
	}
}

func TestChatRoomGuardrailDefaultsMatchApprovedSpec(t *testing.T) {
	if chatRoomMaxConcurrentTasks != 2 || chatRoomMaxPerAgentTasks != 1 ||
		chatRoomMaxAssignments != 8 || chatRoomMaxReplies != 2 ||
		chatRoomMaxMemories != 32 || chatRoomMaxMemoryChars != 500 {
		t.Fatalf("guardrail defaults drifted from DAWE-69: %d %d %d %d %d %d",
			chatRoomMaxConcurrentTasks, chatRoomMaxPerAgentTasks, chatRoomMaxAssignments,
			chatRoomMaxReplies, chatRoomMaxMemories, chatRoomMaxMemoryChars)
	}
}

func TestLegacyChatRoomPromptUsesNaturalChatToneWithoutTaskMetadata(t *testing.T) {
	room := db.ChatRoom{Title: "交付小队", Instructions: "回答简洁", CreatorID: parseUUID(testUserID), LeadAgentID: parseUUID(testUserID)}
	ctxRoom := &ChatRoomRunContext{
		RoomID:    "room-1",
		AgentName: "山本",
		Title:     "交付小队",
		Role:      "leader",
		IsLeader:  true,
		Members: []ChatRoomMemberView{
			{AgentID: "lead-1", Name: "山本", Role: "leader"},
			{AgentID: "a1", Name: "成员甲", Role: "member"},
		},
		Memories: []string{"大王偏好中文"},
		Messages: []ChatRoomMessageView{
			{Sequence: 1, SenderType: "member", Content: "你们好"},
		},
	}
	rt := db.ChatRoomTask{Instruction: "你们好", ExpectedResult: "简短回应"}
	out := buildLegacyChatRoomPrompt(room, ctxRoom, rt)
	for _, want := range []string{"群聊", "自动发送到群里", "自然、简短", "你是群里的「山本」", "你们好", "大王偏好中文"} {
		if !strings.Contains(out, want) {
			t.Errorf("legacy room prompt missing %q\n--- output ---\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"当前任务：", "期望结果：", "简短回应", "Current assignment", "Expected result", "multica room assign", "room result", "汇总任务", "最终结果"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("legacy room prompt leaked %q\n--- output ---\n%s", forbidden, out)
		}
	}
}

func TestChatRoomMessageResponseCarriesMetadata(t *testing.T) {
	msg := chatRoomMessageToResponse(db.ChatRoomMessage{
		Sequence:    3,
		SenderType:  "system",
		Content:     "need approval",
		MessageKind: "approval",
		Metadata:    []byte(`{"approval_id":"a1","status":"pending"}`),
	})
	if msg.MessageKind != "approval" || len(msg.Metadata) == 0 {
		t.Fatalf("expected approval metadata to survive response conversion: %+v", msg)
	}
}

func TestLegacyChatRoomPromptBansLocalHistoryScanOnContinuityNotice(t *testing.T) {
	room := db.ChatRoom{Title: "交付小队", Instructions: "回答简洁", CreatorID: parseUUID(testUserID), LeadAgentID: parseUUID(testUserID)}
	ctxRoom := &ChatRoomRunContext{
		RoomID:    "room-1",
		AgentName: "山本",
		Title:     "交付小队",
		Role:      "leader",
		IsLeader:  true,
		Members: []ChatRoomMemberView{
			{AgentID: "lead-1", Name: "山本", Role: "leader"},
			{AgentID: "a1", Name: "成员甲", Role: "member"},
		},
		Summary: "较早的群聊摘要",
		Messages: []ChatRoomMessageView{
			{Sequence: 1, SenderType: "member", Content: "你们好"},
		},
	}
	rt := db.ChatRoomTask{Instruction: "你们好"}
	out := buildLegacyChatRoomPrompt(room, ctxRoom, rt)
	for _, want := range []string{
		"滚动摘要",
		"最近群消息",
		"附件",
		"当前代码",
		"multica chat history",
		"Session Continuity Notice",
		"不要扫描本地 session",
		"~/.codex",
		"~/.multica",
		"sqlite",
		"不要停下恢复历史",
		"直接按当前消息和当前代码推进",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("legacy room prompt missing continuity rule %q\n--- output ---\n%s", want, out)
		}
	}
}

func TestLegacyChatRoomPromptBindsEachMembersOwnIdentity(t *testing.T) {
	room := db.ChatRoom{Title: "老六", Instructions: "回答简洁", CreatorID: parseUUID(testUserID), LeadAgentID: parseUUID(testUserID)}
	members := []ChatRoomMemberView{
		{AgentID: "lead-1", Name: "山本-指挥", Role: "leader", Description: "负责统筹协调"},
		{AgentID: "a-kyo", Name: "京乐-验收", Role: "member", Description: "负责验收和回归检查"},
		{AgentID: "a-byakuya", Name: "白哉-设计", Role: "member", Description: "负责界面视觉设计"},
		{AgentID: "a-toshiro", Name: "冬狮郎-接单", Role: "member", Description: "负责接单和需求整理"},
	}
	for _, self := range members {
		roleLabel := "成员"
		if self.Role == "leader" {
			roleLabel = "队长"
		}
		ctxRoom := &ChatRoomRunContext{
			RoomID: "room-1", AgentID: self.AgentID, AgentName: self.Name,
			AgentDescription: self.Description, Title: "老六",
			Role: self.Role, IsLeader: self.Role == "leader",
			RoomLeadAgentID: "lead-1", Members: members,
		}
		rt := db.ChatRoomTask{Instruction: "报一下名字和职责"}
		out := buildLegacyChatRoomPrompt(room, ctxRoom, rt)
		identityIdx := strings.Index(out, "你是群里的「"+self.Name+"」")
		genericIdx := strings.Index(out, "你正在 Multica 的群聊房间里")
		if identityIdx < 0 || genericIdx < 0 || identityIdx > genericIdx {
			t.Errorf("%s legacy identity binding must appear at the very beginning of prompt", self.Name)
		}
		for _, want := range []string{
			"你是群里的「" + self.Name + "」",
			"Agent ID: " + self.AgentID,
			"本群身份：" + roleLabel,
			"职责：" + self.Description,
			"成员名单（roster）里只有你自己是你「" + self.Name + "」",
			"禁止自称、扮演或冒充其他成员",
			"禁止替其他成员报到或作答",
			"回复落款/自我介绍必须用你自己的名字与角色",
			"回应群内点名时只用自己的身份",
			"- 山本-指挥（队长；职责：负责统筹协调） [leader/队长]",
			"[你/当前成员]",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s legacy prompt missing %q\n--- output ---\n%s", self.Name, want, out)
			}
		}
		for _, other := range members {
			if other.AgentID == self.AgentID {
				continue
			}
			if strings.Contains(out, "你是群里的「"+other.Name+"」") {
				t.Errorf("%s legacy prompt labels self as other member %s", self.Name, other.Name)
			}
		}
	}
}
