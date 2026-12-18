package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestChatRoomMemoryEphemeralGuardAndNearDuplicate(t *testing.T) {
	ephemeral := []string{
		"大王否决了三态合并重构方案",
		"大王退回原实现",
		"退回原版",
		"大家只是在讨论中",
		"还在商量方案",
		"typecheck 通过",
		"type check failed",
		"测试通过",
		"已开工",
		"开工",
		"开始吧",
		"任务进度：完成 3/5",
		"已上线",
		"会议过程记录了讨论",
	}
	for _, text := range ephemeral {
		if !chatRoomMemoryTextLooksEphemeral(text) {
			t.Errorf("ephemeral text not intercepted: %q", text)
		}
	}
	durable := []string{
		"大王偏好简洁回答",
		"项目使用 Go 语言开发",
		"发布前必须先做冒烟验证",
		"大王是产品负责人",
		"客服群每周五下午同步项目进展",
		"生产环境运行时版本要求为 0.16",
	}
	for _, text := range durable {
		if chatRoomMemoryTextLooksEphemeral(text) {
			t.Errorf("durable fact wrongly intercepted: %q", text)
		}
	}

	near := [][2]string{
		{"群事实：发布前必须先做冒烟验证", "发布前必须先做冒烟验证"},
		{"项目使用 Go 语言开发", "项目使用Go语言"},
		{"The project uses Go", "project uses go"},
		{"大王偏好简洁回答。", "大王偏好简洁回答"},
	}
	for _, pair := range near {
		if !chatRoomMemoryTextsNear(pair[0], pair[1]) {
			t.Errorf("expected near duplicate: %q ~ %q", pair[0], pair[1])
		}
	}
	distinct := [][2]string{
		{"大王偏好简洁回答", "大王偏好深色主题"},
		{"大王偏好简洁回答", "大王偏好中文回答"},
		{"大王偏好简洁回答", "大王喜欢简洁回答"},
		{"品牌海报配色以蓝白为主", "财务报表每月五号汇总"},
		{"项目使用 Go 语言开发", "项目部署在测试环境"},
	}
	for _, pair := range distinct {
		if chatRoomMemoryTextsNear(pair[0], pair[1]) {
			t.Errorf("distinct facts wrongly merged: %q ~ %q", pair[0], pair[1])
		}
	}
}

func TestChatRoomMemoryOps_GuardMergeAndManualProtection(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)

	mk := func(text, origin string, protected bool, layer string) db.ChatRoomMemory {
		t.Helper()
		m, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
			ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: text, Origin: origin, Protected: protected, Layer: layer,
		})
		if err != nil {
			t.Fatalf("seed memory %q: %v", text, err)
		}
		return m
	}
	manual := mk("大王偏好简洁回答", "manual", true, chatRoomMemoryLayerEssential)
	manualUnprotected := mk("大王是产品负责人", "manual", false, chatRoomMemoryLayerEssential)
	autoDupA := mk("发布前必须先做冒烟验证", "automatic", false, chatRoomMemoryLayerSearchable)
	autoDupB := mk("群事实：发布前必须先做冒烟验证", "automatic", false, chatRoomMemoryLayerEssential)
	autoManualDup := mk("大王偏好简洁回答", "automatic", false, chatRoomMemoryLayerEssential)
	autoTopic := mk("客服首次响应时间要求在 30 秒内", "automatic", false, chatRoomMemoryLayerSearchable)

	raw := fmt.Sprintf(`{
		"add":[
			{"text":"大王否决了三态合并重构方案"},
			{"text":"大王退回原实现"},
			{"text":"只是在讨论中"},
			{"text":"typecheck 通过"},
			{"text":"开工"},
			{"text":"开始吧"},
			{"text":"大王偏好简洁回答"},
			{"text":"项目使用 Go 语言开发"},
			{"text":"项目使用Go语言"},
			{"text":"客服群每周五下午同步项目进展"}
		],
		"update":[
			{"id":"%s","text":"篡改人工记忆"},
			{"id":"%s","text":"大王否决方案"},
			{"id":"%s","text":"客服首次响应时间要求在 60 秒内统一执行"}
		],
		"forget":[
			{"id":"%s"},
			{"id":"%s"}
		]
	}`, uuidToString(manual.ID), uuidToString(autoTopic.ID), uuidToString(autoTopic.ID), uuidToString(manualUnprotected.ID), uuidToString(autoDupA.ID))
	ops, err := parseChatRoomMemoryOps(raw)
	if err != nil {
		t.Fatalf("parse ops: %v", err)
	}
	added, updated, forgotten, err := testHandler.applyChatRoomMemoryOps(ctx, roomUUID, ops)
	if err != nil {
		t.Fatalf("apply ops: %v", err)
	}
	if added != 2 {
		t.Fatalf("added = %d, want 2 stable facts (event adds intercepted, near duplicates merged)", added)
	}
	if updated == 0 || forgotten == 0 {
		t.Fatalf("updated=%d forgotten=%d, want dedupe/update/forget changes", updated, forgotten)
	}

	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	byID := map[string]db.ChatRoomMemory{}
	texts := make([]string, 0, len(memories))
	for _, m := range memories {
		byID[uuidToString(m.ID)] = m
		texts = append(texts, m.Text)
		if chatRoomMemoryTextLooksEphemeral(m.Text) {
			t.Errorf("ephemeral/log text persisted in memory: %q", m.Text)
		}
		if m.Origin != "manual" && !m.Protected && m.Layer != chatRoomMemoryLayerSearchable {
			t.Errorf("automatic memory not searchable: %+v", m)
		}
	}
	if got := byID[uuidToString(manual.ID)]; got.Text != "大王偏好简洁回答" || !got.Protected || got.Origin != "manual" || got.Layer != chatRoomMemoryLayerEssential {
		t.Fatalf("manual protected memory changed: %+v", got)
	}
	if got := byID[uuidToString(manualUnprotected.ID)]; got.Text != "大王是产品负责人" || got.Origin != "manual" || got.Layer != chatRoomMemoryLayerEssential {
		t.Fatalf("manual memory changed: %+v", got)
	}
	if _, ok := byID[uuidToString(autoDupA.ID)]; ok {
		t.Fatalf("forgotten automatic duplicate still present: %+v", byID[uuidToString(autoDupA.ID)])
	}
	if _, ok := byID[uuidToString(autoManualDup.ID)]; ok {
		t.Fatal("automatic memory duplicating a manual memory was not removed")
	}
	// autoDupB survives as the single near-duplicate row, autoManualDup removed.
	dupCount, projectCount, freshCount := 0, 0, 0
	updatedTopic := ""
	for _, m := range memories {
		switch {
		case strings.Contains(m.Text, "冒烟验证"):
			dupCount++
			if uuidToString(m.ID) != uuidToString(autoDupB.ID) && uuidToString(m.ID) != uuidToString(autoDupA.ID) {
				t.Fatalf("unexpected duplicate row: %+v", m)
			}
		case strings.Contains(m.Text, "项目使用"):
			projectCount++
		case strings.Contains(m.Text, "同步项目进展"):
			freshCount++
		case uuidToString(m.ID) == uuidToString(autoTopic.ID):
			updatedTopic = m.Text
		}
	}
	if dupCount != 1 {
		t.Fatalf("near-duplicate automatic memories remaining = %d, want 1: %v", dupCount, texts)
	}
	if projectCount != 1 {
		t.Fatalf("same-batch near-duplicate adds remaining = %d, want 1: %v", projectCount, texts)
	}
	if freshCount != 1 {
		t.Fatalf("new stable fact missing: %v", texts)
	}
	// Same-topic update changed the automatic memory in place.
	if updatedTopic == "" || !strings.Contains(updatedTopic, "60 秒") {
		t.Fatalf("same-topic automatic memory update lost: %q", updatedTopic)
	}
	// Ephemeral update must not overwrite an automatic memory.
	if strings.Contains(updatedTopic, "否决") {
		t.Fatalf("ephemeral update was persisted: %q", updatedTopic)
	}
}

func backdateRoomActivity(t *testing.T, roomID string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if _, err := testPool.Exec(context.Background(), `UPDATE chat_room SET updated_at = $2 WHERE id = $1`, roomID, at); err != nil {
		t.Fatalf("backdate room: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE chat_room_message SET created_at = $2 WHERE room_id = $1`, roomID, at); err != nil {
		t.Fatalf("backdate room messages: %v", err)
	}
}

func TestChatRoomMemoryReview_CadenceAndWindow(t *testing.T) {
	requireDB(t)
	ctx := context.Background()

	// 1) Quiet < 3 minutes: even 8+ messages and a >15min-old oldest message
	// must not schedule memory review.
	fx1, _, _ := setupDutyRouteRoom(t)
	for i := 1; i <= 10; i++ {
		seedRoomMessage(t, fx1.RoomID, fmt.Sprintf("短停测试消息 %d", i))
	}
	backdateRoomActivity(t, fx1.RoomID, 30*time.Second)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx1.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("memory review scheduled after only 30s quiet")
	}
	if got := roomTaskCountByKind(t, fx1.RoomID, service.ChatRoomInternalKindMemoryReview); got != 0 {
		t.Fatalf("memory review tasks after 30s quiet = %d, want 0", got)
	}

	// 2) Quiet >= 3 minutes but 3 messages aged 4 minutes (<8 messages and
	// <15min fallback): still not due.
	fx2, _, _ := setupDutyRouteRoom(t)
	for i := 1; i <= 3; i++ {
		seedRoomMessage(t, fx2.RoomID, fmt.Sprintf("低频消息 %d", i))
	}
	backdateRoomActivity(t, fx2.RoomID, 4*time.Minute)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx2.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("memory review scheduled below batch size and fallback age")
	}
	if got := roomTaskCountByKind(t, fx2.RoomID, service.ChatRoomInternalKindMemoryReview); got != 0 {
		t.Fatalf("memory review tasks below batch = %d, want 0", got)
	}

	// 3) Low-traffic fallback: 3 quiet messages, oldest waiting >= 15 minutes.
	fx3, _, _ := setupDutyRouteRoom(t)
	for i := 1; i <= 3; i++ {
		seedRoomMessage(t, fx3.RoomID, fmt.Sprintf("兜底消息 %d", i))
	}
	backdateRoomActivity(t, fx3.RoomID, 4*time.Minute)
	oldest := time.Now().Add(-16 * time.Minute)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_message SET created_at = $2 WHERE room_id = $1 AND sequence = (SELECT min(sequence) FROM chat_room_message WHERE room_id = $1)`, fx3.RoomID, oldest); err != nil {
		t.Fatalf("age oldest message: %v", err)
	}
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx3.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("memory review not scheduled after 15min fallback")
	}
	task3 := roomTaskByKind(t, fx3.RoomID, service.ChatRoomInternalKindMemoryReview)
	var meta3 map[string]any
	if err := json.Unmarshal(task3.Metadata, &meta3); err != nil {
		t.Fatalf("decode memory task metadata: %v", err)
	}
	if got := int64(meta3["snapshot_through"].(float64)); got != 3 {
		t.Fatalf("snapshot_through = %d, want 3", got)
	}

	// 4) Batch trigger: 8 quiet messages aged 4 minutes schedule once.
	fx4, _, _ := setupDutyRouteRoom(t)
	for i := 1; i <= 8; i++ {
		seedRoomMessage(t, fx4.RoomID, fmt.Sprintf("批量消息 %d", i))
	}
	backdateRoomActivity(t, fx4.RoomID, 4*time.Minute)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx4.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("memory review not scheduled at 8 unreviewed messages")
	}
	task4 := roomTaskByKind(t, fx4.RoomID, service.ChatRoomInternalKindMemoryReview)
	if !strings.Contains(task4.Instruction, "批量消息 1") || !strings.Contains(task4.Instruction, "批量消息 8") {
		t.Fatalf("memory review instruction missing window messages: %s", task4.Instruction)
	}

	// 5) Input window only includes unreviewed visible messages after cursor
	// and snapshot_through stops at the batch boundary (never skips ahead).
	fx5, _, _ := setupDutyRouteRoom(t)
	for i := 1; i <= 5; i++ {
		seedRoomMessage(t, fx5.RoomID, fmt.Sprintf("游标消息 %d", i))
	}
	room5, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx5.RoomID))
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	if err := testHandler.Queries.UpdateChatRoomMemoryReviewedThrough(ctx, room5.ID, 2); err != nil {
		t.Fatalf("set memory cursor: %v", err)
	}
	room5.MemoryReviewedThrough = 2
	_, userPrompt, snapshot, hasVisible, err := testHandler.buildChatRoomMemoryReviewPrompt(ctx, room5, 2)
	if err != nil || !hasVisible {
		t.Fatalf("build prompt: visible=%v err=%v", hasVisible, err)
	}
	if snapshot != 5 {
		t.Fatalf("snapshot_through = %d, want 5", snapshot)
	}
	for _, hidden := range []string{"游标消息 1", "游标消息 2"} {
		if strings.Contains(userPrompt, hidden) {
			t.Fatalf("already-reviewed message %q re-fed into memory prompt: %s", hidden, userPrompt)
		}
	}
	for _, shown := range []string{"游标消息 3", "游标消息 4", "游标消息 5"} {
		if !strings.Contains(userPrompt, shown) {
			t.Fatalf("unreviewed message %q missing from prompt: %s", shown, userPrompt)
		}
	}
	// System messages are excluded from the review window.
	seq, err := testHandler.Queries.NextChatRoomSequence(ctx, parseUUID(fx5.RoomID))
	if err != nil {
		t.Fatalf("next seq: %v", err)
	}
	if _, err := testHandler.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
		ID: parseUUID(uuid.NewString()), RoomID: parseUUID(fx5.RoomID), Sequence: seq,
		SenderType: "system", Content: "系统消息不应进入复盘", MessageKind: "system",
	}); err != nil {
		t.Fatalf("seed system message: %v", err)
	}
	room5.NextSequence = seq
	_, userPrompt, snapshot, hasVisible, err = testHandler.buildChatRoomMemoryReviewPrompt(ctx, room5, 2)
	if err != nil || !hasVisible {
		t.Fatalf("rebuild prompt: visible=%v err=%v", hasVisible, err)
	}
	if snapshot != 5 {
		t.Fatalf("snapshot_through after system message = %d, want 5 (visible-only)", snapshot)
	}
	if strings.Contains(userPrompt, "系统消息不应进入复盘") {
		t.Fatalf("system message entered memory review prompt: %s", userPrompt)
	}

	// 6) Summary scheduling is decoupled: 30 messages quiet only 30s still get
	// a rolling summary task, but no memory review task.
	fx6, _, _ := setupDutyRouteRoom(t)
	for i := 1; i <= 30; i++ {
		seedRoomMessage(t, fx6.RoomID, fmt.Sprintf("摘要消息 %d", i))
	}
	backdateRoomActivity(t, fx6.RoomID, 30*time.Second)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx6.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("summary maintenance did not schedule after normal quiet window")
	}
	if got := roomTaskCountByKind(t, fx6.RoomID, service.ChatRoomInternalKindMemoryReview); got != 0 {
		t.Fatalf("memory review tasks alongside summary = %d, want 0", got)
	}
	if got := roomTaskCountByKind(t, fx6.RoomID, service.ChatRoomInternalKindRoomSummary); got != 1 {
		t.Fatalf("room_summary tasks = %d, want 1", got)
	}
}

func TestChatRoomMemoryReview_FailureKeepsWindowAndCursor(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	for i := 1; i <= 8; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("失败窗口消息 %d", i))
	}
	backdateRoomActivity(t, fx.RoomID, 4*time.Minute)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("memory review not scheduled")
	}
	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("claim = %+v, want memory_review", claim)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "not-json", "")
	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	if room.MemoryReviewedThrough != 0 {
		t.Fatalf("failed review advanced cursor to %d, want 0", room.MemoryReviewedThrough)
	}
	// After backoff elapses, rescheduling must still carry the full window.
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET completed_at = now() - interval '10 minutes', updated_at = now() - interval '10 minutes' WHERE room_id = $1 AND kind = 'memory_review' AND state = 'failed'`, parseUUID(fx.RoomID)); err != nil {
		t.Fatalf("age failed review: %v", err)
	}
	backdateRoomActivity(t, fx.RoomID, 4*time.Minute)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, parseUUID(fx.RoomID), time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("memory review did not retry after backoff")
	}
	var active int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM chat_room_task WHERE room_id = $1 AND kind = 'memory_review' AND state IN ('queued','running')`, parseUUID(fx.RoomID)).Scan(&active); err != nil {
		t.Fatalf("count active: %v", err)
	}
	if active != 1 {
		t.Fatalf("active retried review tasks = %d, want 1", active)
	}
	latest := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	if !strings.Contains(latest.Instruction, "失败窗口消息 1") || !strings.Contains(latest.Instruction, "失败窗口消息 8") {
		t.Fatalf("retry lost unreviewed window: %s", latest.Instruction)
	}
}
