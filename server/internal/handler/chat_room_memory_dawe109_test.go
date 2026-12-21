package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func TestChatRoomMemoryReviewPrompt_DAWE109(t *testing.T) {
	prompt := chatRoomMemoryReviewPrompt
	lower := strings.ToLower(prompt)
	for _, banned := range []string{
		"most conversations must return",
		"if unsure, return an empty",
	} {
		if strings.Contains(lower, banned) {
			t.Fatalf("memory review prompt still discourages extraction with %q:\n%s", banned, prompt)
		}
	}
	for _, want := range []string{
		"project background",
		"roles and responsibilities",
		"confirmed",
		"do not return empty",
		"task progress",
		"rejected or superseded",
		"discussion process",
		"protected",
	} {
		if !strings.Contains(lower, want) {
			t.Fatalf("memory review prompt missing durable/quality guidance %q:\n%s", want, prompt)
		}
	}
}

func createActiveVisibleRoomTaskForTest(t *testing.T, roomID, agentID string) db.ChatRoomTask {
	t.Helper()
	rt, err := testHandler.Queries.CreateChatRoomTask(context.Background(), db.CreateChatRoomTaskParams{
		ID:             dbid.NewV7(),
		RoomID:         parseUUID(roomID),
		OwnerAgentID:   parseUUID(agentID),
		Kind:           "root",
		State:          "queued",
		Instruction:    "正在处理用户消息",
		ExpectedResult: "reply",
	})
	if err != nil {
		t.Fatalf("create active visible room task: %v", err)
	}
	return rt
}

func TestChatRoomMemoryDAWE109_BusyRoomEventuallyReviewsAndRetriesAfterDeferral(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("繁忙群聊天消息 %d", i))
	}
	// The room never becomes quiet: an active visible task, pending routing,
	// and a recent message keep last visible activity at now. Only the oldest
	// unreviewed message is old enough to trigger the overdue busy fallback.
	createActiveVisibleRoomTaskForTest(t, fx.RoomID, fx.LeadID)
	if _, err := testPool.Exec(ctx, `
		UPDATE chat_room_message SET created_at = $2
		WHERE room_id = $1 AND sequence = (SELECT min(sequence) FROM chat_room_message WHERE room_id = $1)`,
		fx.RoomID, time.Now().Add(-20*time.Minute)); err != nil {
		t.Fatalf("age oldest message: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET routing_started_at = now(), updated_at = now() WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("mark room busy: %v", err)
	}

	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("busy room with overdue memory backlog did not schedule memory_review")
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindRoomSummary); got != 0 {
		t.Fatalf("busy room scheduled %d rolling summaries, want 0", got)
	}
	first := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	var meta map[string]any
	if err := json.Unmarshal(first.Metadata, &meta); err != nil {
		t.Fatalf("decode memory task metadata: %v", err)
	}
	if meta["busy_fallback"] != true {
		t.Fatalf("busy_fallback = %v, want true; metadata=%s", meta["busy_fallback"], first.Metadata)
	}
	if got := int64(meta["snapshot_through"].(float64)); got != ChatRoomMemoryReviewMinMessages {
		t.Fatalf("snapshot_through = %d, want %d", got, ChatRoomMemoryReviewMinMessages)
	}

	// A new user message defers the unstarted maintenance task: it is not a
	// failure and must not advance the memory cursor.
	room, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room: %v", err)
	}
	if deferred := testHandler.deferChatRoomInternalTasksForUserActivity(ctx, room); deferred != 1 {
		t.Fatalf("deferred internal tasks = %d, want 1", deferred)
	}
	afterDefer := roomTaskByID(t, uuidToString(first.ID))
	if afterDefer.State != "cancelled" || !chatRoomInternalTaskDeferred(afterDefer.Metadata) {
		t.Fatalf("memory_review after user activity = state=%s metadata=%s, want deferred cancelled", afterDefer.State, afterDefer.Metadata)
	}
	roomAfterDefer, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room after deferral: %v", err)
	}
	if roomAfterDefer.MemoryReviewedThrough != 0 {
		t.Fatalf("deferral advanced memory cursor to %d", roomAfterDefer.MemoryReviewedThrough)
	}

	// Still busy and still overdue: the next tick rebuilds a fresh review.
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("busy room did not rebuild memory_review after deferral")
	}
	rebuilt := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	if rebuilt.ID == first.ID {
		t.Fatal("rebuilt memory_review reused the deferred row")
	}

	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("duty claim = %+v, want memory_review", claim)
	}
	startRoomAgentTask(t, claim.ID)
	ops := `{
		"add":[
			{"text":"群目标：团队负责评审并修改展会智能客服的私域中心数字员工功能。"},
			{"text":"角色分工：京乐春水-纪要负责梳理会议纪要，冬狮郎-接单负责开发修改。"},
			{"text":"项目约定：私域中心数字员工详情默认直接可编辑，不需要先点编辑按钮。"},
			{"text":"大王否决了三态合并重构方案"},
			{"text":"typecheck 通过"},
			{"text":"只是在讨论中，先这样"}
		]
	}`
	completeRoomAgentTask(t, claim.ID, ops, "")

	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	if len(memories) != 3 {
		t.Fatalf("memories = %d (%+v), want 3 durable facts only", len(memories), memories)
	}
	for _, m := range memories {
		if m.Origin != "automatic" || m.Protected || m.Layer != chatRoomMemoryLayerSearchable {
			t.Fatalf("automatic memory layer/origin unexpected: %+v", m)
		}
		if chatRoomMemoryTextLooksEphemeral(m.Text) {
			t.Fatalf("ephemeral text persisted: %q", m.Text)
		}
	}
	roomAfter, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload final room: %v", err)
	}
	if roomAfter.MemoryReviewedThrough != ChatRoomMemoryReviewMinMessages {
		t.Fatalf("memory cursor = %d, want %d", roomAfter.MemoryReviewedThrough, ChatRoomMemoryReviewMinMessages)
	}
	if got := len(roomMessages(t, fx.RoomID)); got != ChatRoomMemoryReviewMinMessages {
		t.Fatalf("visible messages = %d, want %d (no extra room messages)", got, ChatRoomMemoryReviewMinMessages)
	}
	// Cursor covers the whole reviewed window: no immediate duplicate review.
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler duplicated memory_review after cursor advanced")
	}
}

func TestChatRoomMemoryDAWE109_LegacyDutyRuntimeKeepsCursorAndRetriesAfterUpgrade(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)
	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("旧运行时群消息 %d", i))
	}
	makeRoomQuiet(t, fx.RoomID)

	// Duty runtime lacks chat-room-internal-v1 / duty-isolated-v1 (e.g. 0.13.0).
	setTestRuntimeMetadata(t, dutyRuntimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("legacy duty runtime scheduled hidden maintenance")
	}
	if got := roomTaskCountByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview); got != 0 {
		t.Fatalf("legacy runtime memory_review tasks = %d, want 0", got)
	}
	room, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	if room.MemoryReviewedThrough != 0 {
		t.Fatalf("legacy runtime advanced memory cursor to %d", room.MemoryReviewedThrough)
	}

	// Once the duty runtime advertises the isolated internal capabilities, the
	// same unreviewed window is picked up and written without losing messages.
	setTestRuntimeMetadata(t, dutyRuntimeID, `{"cli_version":"0.16.0-phase1.79","capabilities":["chat-room-v1","chat-room-internal-v1","chat-room-duty-v1","chat-room-duty-isolated-v1","chat-room-route-v1","rpc-v1"]}`)
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("upgraded duty runtime did not schedule overdue memory_review")
	}
	claim := claimNextRoomTask(t, dutyRuntimeID)
	if claim.ChatRoom == nil || claim.ChatRoom.InternalKind != service.ChatRoomInternalKindMemoryReview {
		t.Fatalf("duty claim = %+v, want memory_review", claim)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, `{"add":[{"text":"项目背景：展会智能客服项目包含私域中心和营销中心的数字员工。"}]}`, "")

	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	if len(memories) != 1 || !strings.Contains(memories[0].Text, "展会智能客服项目") {
		t.Fatalf("memories after runtime upgrade = %+v, want one project background fact", memories)
	}
	roomAfter, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room: %v", err)
	}
	if roomAfter.MemoryReviewedThrough != ChatRoomMemoryReviewMinMessages {
		t.Fatalf("memory cursor after upgrade = %d, want %d", roomAfter.MemoryReviewedThrough, ChatRoomMemoryReviewMinMessages)
	}
}

func TestChatRoomMemoryDAWE109_LargeBacklogCursorBatchNoSkipNoDuplicate(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	const total = chatRoomMemoryReviewHistoryLimit + 5
	for i := 1; i <= total; i++ {
		seedRoomMessage(t, fx.RoomID, fmt.Sprintf("批量游标消息 %03d", i))
	}
	aged := time.Now().Add(-20 * time.Minute)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_message SET created_at = $2 WHERE room_id = $1`, fx.RoomID, aged); err != nil {
		t.Fatalf("age backlog: %v", err)
	}
	// Keep the room itself active so only the overdue memory backlog fires and
	// no rolling-summary task competes for the next claim.
	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET updated_at = now() WHERE id = $1`, fx.RoomID); err != nil {
		t.Fatalf("keep room active: %v", err)
	}

	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("first batch did not schedule")
	}
	first := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	var firstMeta map[string]any
	if err := json.Unmarshal(first.Metadata, &firstMeta); err != nil {
		t.Fatalf("decode first metadata: %v", err)
	}
	if got := int64(firstMeta["snapshot_through"].(float64)); got != chatRoomMemoryReviewHistoryLimit {
		t.Fatalf("first snapshot_through = %d, want %d", got, chatRoomMemoryReviewHistoryLimit)
	}
	if !strings.Contains(first.Instruction, "批量游标消息 001") || strings.Contains(first.Instruction, "批量游标消息 121") {
		t.Fatalf("first review window wrong (contains 001=%v contains 121=%v)",
			strings.Contains(first.Instruction, "批量游标消息 001"), strings.Contains(first.Instruction, "批量游标消息 121"))
	}
	claim1 := claimNextRoomTask(t, dutyRuntimeID)
	startRoomAgentTask(t, claim1.ID)
	completeRoomAgentTask(t, claim1.ID, `{"add":[{"text":"项目事实一：展会智能客服是当前项目。"}]}`, "")
	roomMid, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load room mid: %v", err)
	}
	if roomMid.MemoryReviewedThrough != chatRoomMemoryReviewHistoryLimit {
		t.Fatalf("cursor after first batch = %d, want %d (never skip remaining messages)", roomMid.MemoryReviewedThrough, chatRoomMemoryReviewHistoryLimit)
	}

	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("second batch did not schedule after first boundary")
	}
	second := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	if second.ID == first.ID {
		t.Fatal("second batch reused the completed task")
	}
	var secondMeta map[string]any
	if err := json.Unmarshal(second.Metadata, &secondMeta); err != nil {
		t.Fatalf("decode second metadata: %v", err)
	}
	if got := int64(secondMeta["snapshot_through"].(float64)); got != total {
		t.Fatalf("second snapshot_through = %d, want %d", got, total)
	}
	for _, want := range []string{"批量游标消息 121", fmt.Sprintf("批量游标消息 %03d", total)} {
		if !strings.Contains(second.Instruction, want) {
			t.Fatalf("second window missing %q", want)
		}
	}
	if strings.Contains(second.Instruction, "批量游标消息 001") {
		t.Fatal("second window re-consumed already reviewed message 001")
	}
	claim2 := claimNextRoomTask(t, dutyRuntimeID)
	startRoomAgentTask(t, claim2.ID)
	completeRoomAgentTask(t, claim2.ID, `{"add":[{"text":"项目事实二：私域中心与营销中心各自保留数字员工入口。"}]}`, "")
	finalRoom, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load final room: %v", err)
	}
	if finalRoom.MemoryReviewedThrough != total {
		t.Fatalf("final cursor = %d, want %d", finalRoom.MemoryReviewedThrough, total)
	}
	memories, err := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	if len(memories) != 2 {
		t.Fatalf("memories after two batches = %d, want 2", len(memories))
	}
}
