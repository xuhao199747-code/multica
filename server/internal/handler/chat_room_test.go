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
