package daemon

import (
	"strings"
	"testing"
)

func TestBuildPromptInternalDutyIgnoresOrdinaryProfileAndPerTurnBlocks(t *testing.T) {
	task := Task{
		ID:             "task-1",
		IssueID:        "issue-1",
		InitiatorType:  "member",
		InitiatorID:    "u1",
		InitiatorName:  "大王",
		InitiatorEmail: "boss@example.com",
		Agent: &AgentData{
			ID:           "agent-1",
			Name:         "普通研发",
			Instructions: "普通人设：写代码改文件",
			Skills:       []SkillData{{ID: "s1", Name: "normal-skill", Content: "普通技能"}},
			CustomEnv:    map[string]string{"OPENAI_API_KEY": "secret"},
			CustomArgs:   []string{"--yolo"},
			McpConfig:    []byte(`{"mcpServers":{"write_tool":{}}}`),
		},
		ChatRoom: &ChatRoomRunContextData{
			RoomID:          "room-1",
			Title:           "交付小队",
			Role:            "leader",
			IsLeader:        true,
			InternalKind:    "memory_review",
			Instruction:     `Return ONLY JSON {"add":[],"update":[],"forget":[]}`,
			RoomLeadAgentID: "agent-1",
			MemoryLimit:     32,
		},
	}
	task = sanitizeInternalDutyTask(task)
	if task.Agent.Instructions != "" || len(task.Agent.Skills) != 0 || len(task.Agent.CustomEnv) != 0 || len(task.Agent.CustomArgs) != 0 || len(task.Agent.McpConfig) != 0 {
		t.Fatalf("sanitizeInternalDutyTask kept ordinary profile: %+v", task.Agent)
	}
	if task.InitiatorName != "" || task.WorkspaceContext != "" || len(task.RemoteMCPConnections) != 0 {
		t.Fatalf("sanitizeInternalDutyTask kept per-run context")
	}

	out := BuildPrompt(task, "claude")
	for _, want := range []string{"hidden, single-turn group-chat duty agent", "memory_review", "Return ONLY JSON", "Output contract"} {
		if !strings.Contains(out, want) {
			t.Fatalf("duty prompt missing %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"普通人设", "ordinary role", "On Behalf Of", "大王", "Managed Git Identity", "multica room assign", "multica room reply", "multica room result"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("duty prompt leaked %q:\n%s", forbidden, out)
		}
	}
}

func TestInternalDutyProviderAllowlist(t *testing.T) {
	for _, provider := range []string{"opencode", "claude", "codex"} {
		if !supportsInternalDutyProvider(provider) {
			t.Fatalf("expected provider %s to support isolated duty", provider)
		}
	}
	for _, provider := range []string{"kimi", "cursor", "openclaw", "handler_test_runtime"} {
		if supportsInternalDutyProvider(provider) {
			t.Fatalf("provider %s must not support isolated duty", provider)
		}
	}
}
