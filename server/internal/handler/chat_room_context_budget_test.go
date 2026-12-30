package handler

import (
	"strings"
	"testing"
)

func TestChatRoomContextBudgetHelpers(t *testing.T) {
	t.Parallel()

	memories := []string{
		strings.Repeat("a", 500),
		strings.Repeat("b", 500),
		strings.Repeat("c", 500),
	}
	if kept := capChatRoomMemories(memories, 1100); len(kept) != 2 {
		t.Fatalf("capChatRoomMemories kept %d memories, want 2", len(kept))
	}
	if kept := capChatRoomMemories(memories, 0); len(kept) != 0 {
		t.Fatalf("capChatRoomMemories(0) kept %d memories, want 0", len(kept))
	}

	summary := capChatRoomSummary(strings.Repeat("s", 100), 10)
	if chatRoomChars(summary) > 10 {
		t.Errorf("capChatRoomSummary returned %d chars, want <= 10", chatRoomChars(summary))
	}
	if !strings.HasPrefix(summary, "…") {
		t.Errorf("truncated summary should be marked with an ellipsis: %q", summary)
	}

	msgs := make([]ChatRoomMessageView, 0, 5)
	for i := 1; i <= 5; i++ {
		msgs = append(msgs, ChatRoomMessageView{Sequence: int64(i), Content: strings.Repeat("x", 100)})
	}
	kept, dropped := fitChatRoomMessagesToBudget(msgs, 250)
	if dropped != 3 || len(kept) != 2 {
		t.Fatalf("fitChatRoomMessagesToBudget dropped=%d kept=%d, want 3 and 2", dropped, len(kept))
	}
	if kept[len(kept)-1].Sequence != 5 || kept[0].Sequence != 4 {
		t.Errorf("kept sequence range = [%d,%d], want [4,5]", kept[0].Sequence, kept[len(kept)-1].Sequence)
	}

	// Even with a zero budget the newest message is kept so the agent still
	// sees the latest turn.
	kept, dropped = fitChatRoomMessagesToBudget(msgs, 0)
	if dropped != 4 || len(kept) != 1 || kept[0].Sequence != 5 {
		t.Errorf("zero budget: dropped=%d kept=%d, want 4 and newest seq 5", dropped, len(kept))
	}
}
