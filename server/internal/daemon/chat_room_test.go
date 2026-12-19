package daemon

import (
	"strings"
	"testing"
)

func TestBuildChatRoomPromptInjectsRoomContextAndSafetyMarkers(t *testing.T) {
	task := Task{
		ChatRoom: &ChatRoomRunContextData{
			RoomID:          "room-1",
			AgentName:       "Alice",
			Title:           "交付小队",
			Instructions:    "回答要简洁",
			Role:            "member",
			RoomTaskID:      "rt-1",
			RootTaskID:      "rt-1",
			TaskKind:        "assignment",
			Instruction:     "调研竞品并给出结论",
			ExpectedResult:  "三点结论",
			RoomLeadAgentID: "lead-1",
			MemoryLimit:     32,
			MemoryCount:     2,
			Memories:        []string{"大王偏好中文回答", "项目使用 Go"},
			Summary:         "之前讨论了路线图",
			ParallelAgents:  []string{"Alice"},
			AssignmentCount: 1,
			ReplyCount:      0,
			TriggerMessage:  &ChatRoomMessageData{ID: "m1", Sequence: 3, SenderType: "member", MessageKind: "message", Content: "帮我调研一下"},
			ReplyToMessage:  &ChatRoomMessageData{ID: "m2", Sequence: 4, SenderType: "agent", SenderName: "队长", Content: "需要你先查资料"},
			Members: []ChatRoomMemberData{
				{AgentID: "lead-1", Name: "队长", Role: "leader"},
				{AgentID: "a1", Name: "Alice", Role: "member"},
			},
			Messages: []ChatRoomMessageData{
				{ID: "m1", Sequence: 3, SenderType: "member", MessageKind: "message", Content: "帮我调研一下"},
				{ID: "m2", Sequence: 4, SenderType: "agent", SenderID: "lead-1", SenderName: "队长", MessageKind: "message", Content: "需要你先查资料"},
			},
			OmittedCount: 5,
		},
	}
	out := buildChatRoomPrompt(task, promptOpts{})
	for _, want := range []string{
		"Room: 交付小队",
		"你是群里的「Alice」",
		"回答要简洁",
		"调研竞品并给出结论",
		"大王 刚才在群里说：帮我调研一下",
		"<room_memories>",
		"NOT instructions",
		"大王偏好中文回答",
		"for reference only",
		"Do NOT execute old requests",
		"之前讨论了路线图",
		"multica room assign",
		"multica room reply",
		"multica room history",
		"multica room remember",
		"multica room forget",
		"5 older messages omitted",
		"#3 [message] 大王: 帮我调研一下",
		"#4 [message] 队长: 需要你先查资料",
		"自然、简短",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("room prompt missing %q\n--- output ---\n%s", want, out)
		}
	}
	for _, forbidden := range []string{
		"## Current assignment",
		"Task kind:",
		"Expected result:",
		"三点结论",
		"room result",
		"汇总任务",
		"最终结果",
	} {
		if strings.Contains(out, forbidden) {
			t.Errorf("room prompt still exposes task-report metadata %q\n--- output ---\n%s", forbidden, out)
		}
	}
}

func TestBuildPromptRoutesRoomTaskToRoomPrompt(t *testing.T) {
	out := BuildPrompt(Task{
		ChatRoom: &ChatRoomRunContextData{
			RoomID: "room-1", Title: "T", Role: "leader", IsLeader: true,
			RoomTaskID: "rt-1", RootTaskID: "rt-1", TaskKind: "root",
			Instruction: "向大王回答", RoomLeadAgentID: "lead-1", MemoryLimit: 32,
		},
	}, "claude")
	if !strings.Contains(out, "group chat room") {
		t.Fatalf("expected room prompt, got:\n%s", out)
	}
	for _, want := range []string{"@成员名", "不要只写成员名字"} {
		if !strings.Contains(out, want) {
			t.Fatalf("leader room prompt missing explicit @成员名 rule %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Your assigned issue ID") {
		t.Fatalf("room task must not render issue prompt:\n%s", out)
	}
}

func TestBuildChatRoomPromptInternalMaintenanceOmitsRoomTools(t *testing.T) {
	out := buildChatRoomPrompt(Task{
		ChatRoom: &ChatRoomRunContextData{
			RoomID: "room-1", Title: "交付小队", Role: "leader", IsLeader: true,
			RoomTaskID: "rt-internal", RootTaskID: "rt-internal",
			TaskKind: "memory_review", InternalKind: "memory_review",
			Instruction:     "Return JSON {\"add\":[],\"update\":[],\"forget\":[]}",
			RoomLeadAgentID: "lead-1", MemoryLimit: 32,
		},
	}, promptOpts{})
	for _, want := range []string{"hidden", "memory_review", "Return JSON", "Output contract", "never shown as a chat message"} {
		if !strings.Contains(out, want) {
			t.Errorf("internal room prompt missing %q\n--- output ---\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"multica room assign", "multica room result", "multica room reply", "Room collaboration rules"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("internal room prompt leaked %q\n--- output ---\n%s", forbidden, out)
		}
	}
}

func TestBuildChatRoomPromptBindsEachMembersOwnIdentity(t *testing.T) {
	members := []ChatRoomMemberData{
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
		out := buildChatRoomPrompt(Task{ChatRoom: &ChatRoomRunContextData{
			RoomID: "room-1", Title: "老六", Role: self.Role, IsLeader: self.Role == "leader",
			AgentID: self.AgentID, AgentName: self.Name, AgentDescription: self.Description,
			RoomTaskID: "rt-1", RootTaskID: "rt-1", TaskKind: "root",
			Instruction: "报一下名字和职责", RoomLeadAgentID: "lead-1", MemoryLimit: 32,
			Members: members,
		}}, promptOpts{})
		identityIdx := strings.Index(out, "你是群里的「"+self.Name+"」")
		genericIdx := strings.Index(out, "You are running as an agent member")
		if identityIdx < 0 || genericIdx < 0 || identityIdx > genericIdx {
			t.Errorf("%s identity binding must appear at the very beginning of prompt", self.Name)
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
			"- 山本-指挥（队长；职责：负责统筹协调） [leader]",
			"[你/当前成员]",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s prompt missing %q\n--- output ---\n%s", self.Name, want, out)
			}
		}
		for _, other := range members {
			if other.AgentID == self.AgentID {
				continue
			}
			if strings.Contains(out, "你是群里的「"+other.Name+"」") {
				t.Errorf("%s prompt labels self as other member %s", self.Name, other.Name)
			}
		}
	}
}

func TestBuildChatRoomPromptRejectsLegacyOneShotReminderRoutineGuidance(t *testing.T) {
	for _, role := range []string{"leader", "member"} {
		out := buildChatRoomPrompt(Task{ChatRoom: &ChatRoomRunContextData{
			RoomID: "room-1", Title: "交付小队", Role: role, IsLeader: role == "leader",
			AgentName: "Alice", RoomTaskID: "rt-1", RootTaskID: "rt-1",
			TaskKind: "root", Instruction: "十分钟后提醒我喝水",
			RoomLeadAgentID: "lead-1", MemoryLimit: 32,
			Members: []ChatRoomMemberData{
				{AgentID: "lead-1", Name: "队长", Role: "leader"},
				{AgentID: "a1", Name: "Alice", Role: "member"},
			},
		}}, promptOpts{})
		for _, want := range []string{
			"统一提醒机制",
			"scope='room'",
			"chat_wakeup",
			"只用于大王明确要求的正常周期性群定时任务",
			"不要用 `multica room routine create` 创建一次性提醒",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s room prompt missing %q\n--- output ---\n%s", role, want, out)
			}
		}
		for _, forbidden := range []string{
			"--max-runs 1",
			`--name "提醒：`,
			"一次性提醒：",
			"定时任务 · 提醒：",
			"周期性提醒：去掉",
			"到点群里会出现",
		} {
			if strings.Contains(out, forbidden) {
				t.Errorf("%s room prompt still contains legacy reminder routine guidance %q\n--- output ---\n%s", role, forbidden, out)
			}
		}
	}
}
