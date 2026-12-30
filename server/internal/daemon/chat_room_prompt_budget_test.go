package daemon

import (
	"fmt"
	"strings"
	"testing"
)

func TestBuildChatRoomPromptAppliesContextBudget(t *testing.T) {
	t.Parallel()

	memories := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		memories = append(memories, strings.Repeat("m", 500))
	}
	summary := strings.Repeat("s", 20000)
	messages := make([]ChatRoomMessageData, 0, 80)
	for i := 1; i <= 80; i++ {
		messages = append(messages, ChatRoomMessageData{
			ID: fmt.Sprintf("m%d", i), Sequence: int64(i), SenderType: "agent",
			SenderName: "Eve", MessageKind: "chat",
			Content: fmt.Sprintf("MSG-%03d-", i) + strings.Repeat("x", 1000),
		})
	}

	out := buildChatRoomPrompt(Task{ChatRoom: &ChatRoomRunContextData{
		RoomID: "room-1", Title: "T", AgentID: "a-1", AgentName: "Eve", Role: "member",
		Members:     []ChatRoomMemberData{{AgentID: "a-1", Name: "Eve", Role: "member"}},
		Memories:    memories,
		MemoryCount: 20, MemoryLimit: 32,
		Summary:  summary,
		Messages: messages,
	}}, promptOpts{})

	if !strings.Contains(out, "MSG-080-") {
		t.Fatal("newest room message missing from budgeted prompt")
	}
	if strings.Contains(out, "MSG-001-") {
		t.Errorf("oldest room message should have been dropped under the 30K budget")
	}
	if !strings.Contains(out, "older messages omitted") {
		t.Errorf("omitted-history hint missing after the budget trim")
	}
	idx := strings.Index(out, "## Recent room messages")
	if idx < 0 {
		t.Fatal("recent messages section missing")
	}
	if got := len(out[idx:]); got > 35000 {
		t.Errorf("recent messages section is %d bytes, want <= 35000 after budget trim", got)
	}
}
