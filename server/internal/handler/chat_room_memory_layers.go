package handler

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	chatRoomMemoryLayerEssential  = "essential"
	chatRoomMemoryLayerSearchable = "searchable"

	// chatRoomEssentialMemoryBudgetBytes caps the serialized line budget of
	// always-injected (essential) room memories. It mirrors OpenBot's ~8KB
	// essential budget; each line is serialized as "- <text>\n" in UTF-8, so
	// Chinese text costs ~3 bytes per character. Manual/protected memories are
	// always essential even if they alone exceed this budget.
	chatRoomEssentialMemoryBudgetBytes = 8000

	// Searchable memories are injected only when deterministically relevant to
	// the current topic, bounded by both item count and serialized bytes.
	chatRoomSearchableMemoryMaxItems = 3
	chatRoomSearchableMemoryMaxBytes = 2000
)

func normalizeChatRoomMemoryLayer(layer string) string {
	if strings.EqualFold(strings.TrimSpace(layer), chatRoomMemoryLayerSearchable) {
		return chatRoomMemoryLayerSearchable
	}
	return chatRoomMemoryLayerEssential
}

func chatRoomMemoryRowLayer(m db.ChatRoomMemory) string {
	if m.Origin == "manual" || m.Protected {
		return chatRoomMemoryLayerEssential
	}
	return normalizeChatRoomMemoryLayer(m.Layer)
}

func chatRoomMemoryLineBytes(text string) int {
	return len([]byte("- " + strings.TrimSpace(text) + "\n"))
}

// computeChatRoomMemoryLayerTargets deterministically assigns layers without
// any extra model call:
//   - manual/protected memories are always essential and consume budget first;
//   - automatic memories fill the remaining essential byte budget newest-first
//     (updated_at, then created_at, then id), and the rest become searchable.
func computeChatRoomMemoryLayerTargets(memories []db.ChatRoomMemory) map[string]string {
	targets := make(map[string]string, len(memories))
	used := 0
	type autoCandidate struct {
		memory db.ChatRoomMemory
		bytes  int
	}
	automatic := make([]autoCandidate, 0, len(memories))
	for _, m := range memories {
		id := uuidToString(m.ID)
		if m.Origin == "manual" || m.Protected {
			targets[id] = chatRoomMemoryLayerEssential
			used += chatRoomMemoryLineBytes(m.Text)
			continue
		}
		automatic = append(automatic, autoCandidate{memory: m, bytes: chatRoomMemoryLineBytes(m.Text)})
	}
	sort.SliceStable(automatic, func(i, j int) bool {
		a, b := automatic[i].memory, automatic[j].memory
		at, bt := memorySortTime(a.UpdatedAt, a.CreatedAt), memorySortTime(b.UpdatedAt, b.CreatedAt)
		if !at.Equal(bt) {
			return at.After(bt)
		}
		ac, bc := memorySortTime(a.CreatedAt, a.UpdatedAt), memorySortTime(b.CreatedAt, b.UpdatedAt)
		if !ac.Equal(bc) {
			return ac.After(bc)
		}
		return uuidToString(a.ID) > uuidToString(b.ID)
	})
	for _, cand := range automatic {
		id := uuidToString(cand.memory.ID)
		if used+cand.bytes <= chatRoomEssentialMemoryBudgetBytes {
			targets[id] = chatRoomMemoryLayerEssential
			used += cand.bytes
		} else {
			targets[id] = chatRoomMemoryLayerSearchable
		}
	}
	return targets
}

func memorySortTime(primary, fallback pgtype.Timestamptz) time.Time {
	if primary.Valid {
		return primary.Time
	}
	if fallback.Valid {
		return fallback.Time
	}
	return time.Time{}
}

func chatRoomEssentialMemoryUsageBytes(memories []db.ChatRoomMemory) int {
	used := 0
	for _, m := range memories {
		if chatRoomMemoryRowLayer(m) == chatRoomMemoryLayerEssential {
			used += chatRoomMemoryLineBytes(m.Text)
		}
	}
	return used
}

// reclassifyChatRoomMemoryLayers enforces the deterministic layer rule on the
// stored rows. It only changes layer metadata on automatic memories (and
// repairs any non-essential manual/protected row), never memory content.
func (h *Handler) reclassifyChatRoomMemoryLayers(ctx context.Context, roomID pgtype.UUID) (map[string]string, int, error) {
	memories, err := h.Queries.ListChatRoomMemories(ctx, roomID)
	if err != nil {
		return nil, 0, err
	}
	targets := computeChatRoomMemoryLayerTargets(memories)
	changed := 0
	if repaired, err := h.Queries.EnsureChatRoomMemoryManualEssential(ctx, roomID); err != nil {
		return nil, 0, err
	} else if repaired > 0 {
		changed += int(repaired)
	}
	for _, m := range memories {
		if m.Origin == "manual" || m.Protected {
			continue
		}
		target := targets[uuidToString(m.ID)]
		if target == "" || normalizeChatRoomMemoryLayer(m.Layer) == target {
			continue
		}
		ok, uerr := h.Queries.UpdateChatRoomMemoryLayerAutomatic(ctx, m.ID, roomID, target)
		if uerr != nil {
			return nil, changed, uerr
		}
		if ok {
			changed++
		}
	}
	return targets, changed, nil
}

// ---- Deterministic relevance selection for searchable memories ----

var chatRoomMemoryStopTokens = map[string]bool{
	"我们": true, "你们": true, "他们": true, "大家": true, "咱们": true,
	"这个": true, "那个": true, "这些": true, "那些": true, "一个": true, "一些": true, "一下": true,
	"可以": true, "需要": true, "没有": true, "什么": true, "怎么": true, "如果": true, "然后": true,
	"就是": true, "还是": true, "不是": true, "已经": true, "因为": true, "所以": true, "但是": true,
	"或者": true, "以及": true, "进行": true, "通过": true, "关于": true, "对于": true, "帮我": true,
	"请帮": true, "帮忙": true, "现在": true, "时候": true, "今天": true, "明天": true, "昨天": true,
	"这里": true, "那里": true, "这样": true, "那样": true, "多少": true, "哪些": true, "哪个": true,
	"如何": true, "是否": true, "能否": true, "一点": true, "有点": true, "非常": true, "比较": true,
	"真的": true, "好的": true, "收到": true, "谢谢": true, "问题": true, "事情": true, "东西": true,
	"the": true, "and": true, "for": true, "you": true, "are": true, "with": true, "this": true, "that": true,
	"from": true, "have": true, "please": true, "can": true, "will": true, "about": true, "into": true,
}

// roomMemoryRelevanceTokens extracts deterministic overlap tokens: ASCII
// alphanumeric words (>=2) and CJK bigrams/short runs (>=2 runes), dropping
// common function words. No model call is involved.
func roomMemoryRelevanceTokens(text string) map[string]struct{} {
	lower := strings.ToLower(text)
	tokens := map[string]struct{}{}
	add := func(tok string) {
		if tok == "" || chatRoomMemoryStopTokens[tok] {
			return
		}
		tokens[tok] = struct{}{}
	}
	var ascii strings.Builder
	var han []rune
	flushASCII := func() {
		if ascii.Len() >= 2 {
			add(ascii.String())
		}
		ascii.Reset()
	}
	flushHan := func() {
		if len(han) >= 2 {
			for i := 0; i+1 < len(han); i++ {
				add(string(han[i : i+2]))
			}
			if len(han) <= 8 {
				add(string(han))
			}
		}
		han = han[:0]
	}
	for _, r := range lower {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			flushHan()
			ascii.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			han = append(han, r)
		default:
			flushASCII()
			flushHan()
		}
	}
	flushASCII()
	flushHan()
	return tokens
}

func chatRoomMemoryRelevanceScore(memoryText string, contextTokens map[string]struct{}) int {
	if len(contextTokens) == 0 {
		return 0
	}
	memoryTokens := roomMemoryRelevanceTokens(memoryText)
	score := 0
	for tok := range memoryTokens {
		if _, ok := contextTokens[tok]; ok {
			score++
		}
	}
	return score
}

// selectChatRoomMemoriesForPrompt returns all essential memories plus at most
// a small deterministic relevance-ranked slice of searchable memories.
func selectChatRoomMemoriesForPrompt(memories []db.ChatRoomMemory, contextText string) []db.ChatRoomMemory {
	if len(memories) == 0 {
		return nil
	}
	contextTokens := roomMemoryRelevanceTokens(contextText)
	type scored struct {
		memory db.ChatRoomMemory
		score  int
		bytes  int
	}
	essential := make([]db.ChatRoomMemory, 0, len(memories))
	var candidates []scored
	for _, m := range memories {
		if chatRoomMemoryRowLayer(m) == chatRoomMemoryLayerEssential {
			essential = append(essential, m)
			continue
		}
		if len(contextTokens) == 0 {
			continue
		}
		score := chatRoomMemoryRelevanceScore(m.Text, contextTokens)
		if score > 0 {
			candidates = append(candidates, scored{memory: m, score: score, bytes: chatRoomMemoryLineBytes(m.Text)})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		at, bt := memorySortTime(candidates[i].memory.UpdatedAt, candidates[i].memory.CreatedAt), memorySortTime(candidates[j].memory.UpdatedAt, candidates[j].memory.CreatedAt)
		if !at.Equal(bt) {
			return at.After(bt)
		}
		return uuidToString(candidates[i].memory.ID) > uuidToString(candidates[j].memory.ID)
	})
	selected := make(map[string]bool, chatRoomSearchableMemoryMaxItems)
	usedBytes, count := 0, 0
	for _, cand := range candidates {
		if count >= chatRoomSearchableMemoryMaxItems {
			break
		}
		if count > 0 && usedBytes+cand.bytes > chatRoomSearchableMemoryMaxBytes {
			continue
		}
		selected[uuidToString(cand.memory.ID)] = true
		usedBytes += cand.bytes
		count++
	}
	out := make([]db.ChatRoomMemory, 0, len(essential)+len(selected))
	for _, m := range memories {
		if chatRoomMemoryRowLayer(m) == chatRoomMemoryLayerEssential || selected[uuidToString(m.ID)] {
			out = append(out, m)
		}
	}
	return out
}
