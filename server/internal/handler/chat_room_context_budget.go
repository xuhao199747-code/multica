package handler

import (
	"strings"
	"unicode/utf8"
)

// chatRoomContextCharBudget caps the total characters of the group-chat
// context injected into a claim: selected memories + rolling summary + recent
// unsummarized messages. It keeps a room prompt bounded regardless of how long
// the room has been running.
const chatRoomContextCharBudget = 30000

// Fixed shares for memories and the rolling summary. Whatever they do not use
// flows to recent messages, so a quiet room's messages get more room.
const (
	chatRoomMemoryCharBudget  = 8000
	chatRoomSummaryCharBudget = 8000
)

func chatRoomChars(s string) int { return utf8.RuneCountInString(s) }

// chatRoomMemoriesChars sums the prompt characters the memory list occupies
// (each entry carries a small list-prefix/index overhead).
func chatRoomMemoriesChars(memories []string) int {
	used := 0
	for _, m := range memories {
		used += chatRoomChars(m) + 4
	}
	return used
}

// chatRoomPromptMessageChars estimates the prompt characters a single room
// message row contributes (content + sender + sequence/kind/sender overhead).
func chatRoomPromptMessageChars(m ChatRoomMessageView) int {
	n := chatRoomChars(m.Content) + chatRoomChars(m.SenderName) + 24
	for _, a := range m.Attachments {
		n += chatRoomChars(a.Filename) + chatRoomChars(a.ContentType) + 32
	}
	return n
}

// capChatRoomMemories keeps the leading memories that fit within budget.
func capChatRoomMemories(memories []string, budget int) []string {
	if budget <= 0 || len(memories) == 0 {
		return nil
	}
	out := make([]string, 0, len(memories))
	used := 0
	for _, m := range memories {
		n := chatRoomChars(m) + 4
		if used+n > budget {
			break
		}
		out = append(out, m)
		used += n
	}
	return out
}

// capChatRoomSummary keeps the tail of a rolling summary within budget (the
// newest part of a rolling summary is the most relevant).
func capChatRoomSummary(summary string, budget int) string {
	trimmed := strings.TrimSpace(summary)
	if budget <= 0 {
		return ""
	}
	r := []rune(trimmed)
	if len(r) <= budget {
		return trimmed
	}
	keep := budget - 1
	if keep <= 0 {
		return "…"
	}
	return "…" + string(r[len(r)-keep:])
}

// fitChatRoomMessagesToBudget keeps the newest messages that fit in budget,
// always keeping at least the newest message. It returns the kept slice and
// the number of leading messages dropped.
func fitChatRoomMessagesToBudget(msgs []ChatRoomMessageView, budget int) (kept []ChatRoomMessageView, dropped int) {
	if len(msgs) == 0 {
		return msgs, 0
	}
	if budget < 0 {
		budget = 0
	}
	used := 0
	i := len(msgs)
	for i > 0 {
		n := chatRoomPromptMessageChars(msgs[i-1])
		if i < len(msgs) && used+n > budget {
			break
		}
		used += n
		i--
	}
	return msgs[i:], i
}
