package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/daemon"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestComputeChatRoomMemoryLayerTargetsBudgetAndManualProtection(t *testing.T) {
	now := time.Now()
	mk := func(id, text, origin string, protected bool, updated time.Time) db.ChatRoomMemory {
		return db.ChatRoomMemory{
			ID:        parseUUID(id),
			Text:      text,
			Origin:    origin,
			Protected: protected,
			Layer:     chatRoomMemoryLayerEssential,
			UpdatedAt: pgtype.Timestamptz{Time: updated, Valid: true},
			CreatedAt: pgtype.Timestamptz{Time: updated, Valid: true},
		}
	}
	manual := mk("00000000-0000-0000-0000-000000000001", "大王偏好简洁回答", "manual", true, now)
	manualUnprotected := mk("00000000-0000-0000-0000-000000000004", "人工未保护事实", "manual", false, now)
	bigA := strings.Repeat("新", 1000)
	bigB := strings.Repeat("中", 1000)
	bigC := strings.Repeat("旧", 1000)
	autoNew := mk("00000000-0000-0000-0000-000000000002", bigA, "automatic", false, now.Add(3*time.Second))
	autoMid := mk("00000000-0000-0000-0000-000000000003", bigB, "automatic", false, now.Add(2*time.Second))
	autoOld := mk("00000000-0000-0000-0000-000000000005", bigC, "automatic", false, now.Add(time.Second))

	targets := computeChatRoomMemoryLayerTargets([]db.ChatRoomMemory{manual, manualUnprotected, autoOld, autoMid, autoNew})
	if targets[uuidToString(manual.ID)] != chatRoomMemoryLayerEssential {
		t.Fatal("manual protected memory must always target essential")
	}
	if targets[uuidToString(manualUnprotected.ID)] != chatRoomMemoryLayerEssential {
		t.Fatal("origin=manual memory must always target essential")
	}
	// Each 1000-Chinese-char memory serializes to ~3003 bytes; manual rows take
	// ~63 bytes, so only the two newest automatic memories fit in 8000 bytes.
	if targets[uuidToString(autoNew.ID)] != chatRoomMemoryLayerEssential {
		t.Fatalf("newest automatic memory layer = %q, want essential", targets[uuidToString(autoNew.ID)])
	}
	if targets[uuidToString(autoMid.ID)] != chatRoomMemoryLayerEssential {
		t.Fatalf("second-newest automatic memory layer = %q, want essential", targets[uuidToString(autoMid.ID)])
	}
	if targets[uuidToString(autoOld.ID)] != chatRoomMemoryLayerSearchable {
		t.Fatalf("oldest over-budget automatic memory layer = %q, want searchable", targets[uuidToString(autoOld.ID)])
	}
	if got := chatRoomEssentialMemoryBudgetBytes; got != 8000 {
		t.Fatalf("essential byte budget = %d, want 8000", got)
	}

	// Manual memories alone exceeding the budget stay essential and push every
	// automatic memory to searchable without touching content.
	hugeManual := mk("00000000-0000-0000-0000-000000000006", strings.Repeat("人", 3000), "manual", true, now)
	targets = computeChatRoomMemoryLayerTargets([]db.ChatRoomMemory{hugeManual, autoNew, autoMid, autoOld})
	if targets[uuidToString(hugeManual.ID)] != chatRoomMemoryLayerEssential {
		t.Fatal("over-budget manual memory must still be essential")
	}
	for _, m := range []db.ChatRoomMemory{autoNew, autoMid, autoOld} {
		if targets[uuidToString(m.ID)] != chatRoomMemoryLayerSearchable {
			t.Fatalf("automatic memory %s should be searchable when manual budget already exceeds limit", uuidToString(m.ID))
		}
	}
	if autoNew.Text != bigA || autoNew.Layer != chatRoomMemoryLayerEssential {
		t.Fatal("layer classification must not mutate memory content in memory")
	}
}

func TestChatRoomDB_MemoryLayersReclassifyProtectionAndAPI(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	manual, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "大王偏好简洁回答", Origin: "manual", Protected: true,
	})
	if err != nil {
		t.Fatalf("create manual memory: %v", err)
	}
	if manual.Layer != chatRoomMemoryLayerEssential {
		t.Fatalf("manual memory layer = %q, want essential", manual.Layer)
	}
	var autos []db.ChatRoomMemory
	for i := 0; i < 5; i++ {
		text := strings.Repeat(fmt.Sprintf("自动%d", i), 500) // 1501 runes -> ~4503 bytes
		m, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
			ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: text, Origin: "automatic", Protected: false,
		})
		if err != nil {
			t.Fatalf("create automatic memory %d: %v", i, err)
		}
		// Ensure deterministic updated_at ordering: higher i is newer.
		at := time.Now().Add(time.Duration(i) * time.Minute)
		if _, err := testPool.Exec(ctx, `UPDATE chat_room_memory SET updated_at = $2, created_at = $2 WHERE id = $1`, m.ID, at); err != nil {
			t.Fatalf("set memory timestamp: %v", err)
		}
		m.UpdatedAt = pgtype.Timestamptz{Time: at, Valid: true}
		m.CreatedAt = pgtype.Timestamptz{Time: at, Valid: true}
		autos = append(autos, m)
	}
	// Corrupt manual layer to prove reclassification repairs it and never
	// downgrades human-owned memory.
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_memory SET layer = 'searchable' WHERE id = $1`, manual.ID); err != nil {
		t.Fatalf("corrupt manual layer: %v", err)
	}
	layers, changed, err := testHandler.reclassifyChatRoomMemoryLayers(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reclassify: %v", err)
	}
	if changed == 0 {
		t.Fatal("reclassify did not report layer changes")
	}
	if layers[uuidToString(manual.ID)] != chatRoomMemoryLayerEssential {
		t.Fatal("reclassify target for manual memory is not essential")
	}
	// One 1501-rune memory is >3000 bytes; budget 8000 allows two automatic
	// memories alongside manual, so the newest two stay essential and the older
	// three become searchable.
	essentialAutos, searchableAutos := 0, 0
	for i, m := range autos {
		want := chatRoomMemoryLayerSearchable
		if i >= len(autos)-2 {
			want = chatRoomMemoryLayerEssential
		}
		got := layers[uuidToString(m.ID)]
		if got != want {
			t.Fatalf("automatic memory %d layer target = %q, want %q", i, got, want)
		}
		row := roomTaskMemoryRow(t, roomUUID, m.ID)
		if row.Layer != want {
			t.Fatalf("automatic memory %d stored layer = %q, want %q", i, row.Layer, want)
		}
		if row.Text != m.Text || row.Version != m.Version {
			t.Fatalf("classification changed memory content/version %d: %+v", i, row)
		}
		if want == chatRoomMemoryLayerEssential {
			essentialAutos++
		} else {
			searchableAutos++
		}
	}
	if essentialAutos != 2 || searchableAutos != 3 {
		t.Fatalf("automatic layer split = %d essential / %d searchable, want 2/3", essentialAutos, searchableAutos)
	}
	// Direct query guard: automatic layer/content updates cannot touch manual.
	if ok, err := testHandler.Queries.UpdateChatRoomMemoryLayerAutomatic(ctx, manual.ID, roomUUID, chatRoomMemoryLayerSearchable); err != nil || ok {
		t.Fatalf("UpdateChatRoomMemoryLayerAutomatic manual changed=%v err=%v, want false", ok, err)
	}
	if _, err := testHandler.Queries.UpdateChatRoomMemoryAutomatic(ctx, manual.ID, roomUUID, "篡改人工"); err == nil {
		t.Fatal("UpdateChatRoomMemoryAutomatic must reject manual memory")
	}
	row := roomTaskMemoryRow(t, roomUUID, manual.ID)
	if row.Layer != chatRoomMemoryLayerEssential || row.Text != "大王偏好简洁回答" {
		t.Fatalf("manual memory changed: %+v", row)
	}

	// Human API response exposes layer per item plus essential usage/counts and
	// byte budget.
	w := callChatRoomHandler(t, testHandler.ListChatRoomMemories, http.MethodGet, "/api/chat/rooms/"+fx.RoomID+"/memories", nil, map[string]string{"roomId": fx.RoomID})
	if w.Code != http.StatusOK {
		t.Fatalf("list memories status = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Memories           []ChatRoomMemoryResponse `json:"memories"`
		Limit              int                      `json:"limit"`
		MaxChars           int                      `json:"max_chars"`
		EssentialBudget    int                      `json:"essential_budget_bytes"`
		EssentialUsed      int                      `json:"essential_used_bytes"`
		EssentialCount     int                      `json:"essential_count"`
		SearchableCount    int                      `json:"searchable_count"`
		SearchableMaxItems int                      `json:"searchable_max_items"`
		SearchableMaxBytes int                      `json:"searchable_max_bytes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode memories response: %v", err)
	}
	if resp.EssentialBudget != 8000 || resp.EssentialCount != 3 || resp.SearchableCount != 3 || resp.Limit != 32 || resp.MaxChars != 500 {
		t.Fatalf("memories response metadata = %+v", resp)
	}
	if resp.EssentialUsed <= 0 || resp.EssentialUsed > resp.EssentialBudget {
		t.Fatalf("essential_used_bytes = %d, want within (0,%d]", resp.EssentialUsed, resp.EssentialBudget)
	}
	seenLayers := map[string]int{}
	for _, m := range resp.Memories {
		seenLayers[m.Layer]++
	}
	if seenLayers[chatRoomMemoryLayerEssential] != 3 || seenLayers[chatRoomMemoryLayerSearchable] != 3 {
		t.Fatalf("API memory layers = %+v, want 3 essential / 3 searchable", seenLayers)
	}
}

func roomTaskMemoryRow(t *testing.T, roomID pgtype.UUID, memoryID pgtype.UUID) db.ChatRoomMemory {
	t.Helper()
	rows, err := testHandler.Queries.ListChatRoomMemories(context.Background(), roomID)
	if err != nil {
		t.Fatalf("list memories: %v", err)
	}
	for _, m := range rows {
		if uuidToString(m.ID) == uuidToString(memoryID) {
			return m
		}
	}
	t.Fatalf("memory %s not found", uuidToString(memoryID))
	return db.ChatRoomMemory{}
}

func TestChatRoomDB_PromptInjectsEssentialAndRelevantSearchableOnly(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)

	setup := func(t *testing.T) (chatRoomTestFixture, string, string) {
		t.Helper()
		fx := newChatRoomTestFixture(t, "", 1)
		a1 := fx.Members[1]
		roomUUID := parseUUID(fx.RoomID)
		memories := []struct {
			text, origin, layer string
		}{
			{"大王偏好中文回答", "manual", chatRoomMemoryLayerEssential},
			{"项目使用 Go 语言开发", "automatic", chatRoomMemoryLayerEssential},
			{"品牌海报配色以蓝白为主", "automatic", chatRoomMemoryLayerSearchable},
			{"用户访谈每周三进行", "automatic", chatRoomMemoryLayerSearchable},
			{"财务报表每月五号汇总", "automatic", chatRoomMemoryLayerSearchable},
		}
		for _, m := range memories {
			if _, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
				ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: m.text, Origin: m.origin, Protected: m.origin == "manual", Layer: m.layer,
			}); err != nil {
				t.Fatalf("seed memory %q: %v", m.text, err)
			}
		}
		return fx, a1, fx.RoomID
	}

	// Relevant topic: all essential + matching poster/color searchable memory,
	// while unrelated searchable memories are omitted.
	setTestRuntimeMetadata(t, runtimeID, `{"capabilities":["chat-room-v1"]}`)
	fx, a1, _ := setup(t)
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[a1]+" 帮我做一张海报，给一下配色建议")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a1 {
		t.Fatalf("poster mention tasks = %+v", tasks)
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ChatRoom == nil {
		t.Fatal("claim missing structured room context")
	}
	joined := strings.Join(claim.ChatRoom.Memories, "|")
	for _, want := range []string{"大王偏好中文回答", "项目使用 Go 语言开发", "品牌海报配色以蓝白为主"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("relevant prompt missing memory %q: %v", want, claim.ChatRoom.Memories)
		}
	}
	for _, unwanted := range []string{"用户访谈每周三进行", "财务报表每月五号汇总"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("unrelated searchable memory leaked into prompt %q: %v", unwanted, claim.ChatRoom.Memories)
		}
	}
	if claim.ChatRoom.MemoryCount != 5 {
		t.Fatalf("MemoryCount = %d, want total 5", claim.ChatRoom.MemoryCount)
	}

	// Unrelated topic: only essential memories are injected (no searchable hit).
	setTestRuntimeMetadata(t, runtimeID, `{"capabilities":["chat-room-v1"]}`)
	fx2, a2, _ := setup(t)
	_, tasks = sendRoomMessage(t, fx2.RoomID, "@"+fx2.Names[a2]+" 今天天气怎么样")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != a2 {
		t.Fatalf("weather mention tasks = %+v", tasks)
	}
	claim2 := claimNextRoomTask(t, runtimeID)
	if claim2.ChatRoom == nil {
		t.Fatal("claim2 missing room context")
	}
	joined2 := strings.Join(claim2.ChatRoom.Memories, "|")
	for _, want := range []string{"大王偏好中文回答", "项目使用 Go 语言开发"} {
		if !strings.Contains(joined2, want) {
			t.Fatalf("unrelated prompt missing essential %q: %v", want, claim2.ChatRoom.Memories)
		}
	}
	if len(claim2.ChatRoom.Memories) != 2 {
		t.Fatalf("unrelated prompt injected %d memories, want only 2 essential: %v", len(claim2.ChatRoom.Memories), claim2.ChatRoom.Memories)
	}

	// Old 0.13.0 runtime gets the same filtered memories through legacy prompt.
	fxLegacy, aLegacy, _ := setup(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	_, tasks = sendRoomMessage(t, fxLegacy.RoomID, "@"+fxLegacy.Names[aLegacy]+" 帮我整理一下用户访谈材料")
	if len(tasks) != 1 || tasks[0].OwnerAgentID != aLegacy {
		t.Fatalf("legacy interview mention tasks = %+v", tasks)
	}
	legacyClaim := claimNextRoomTask(t, runtimeID)
	if legacyClaim.ChatRoom != nil {
		t.Fatalf("legacy claim unexpectedly has structured context: %+v", legacyClaim.ChatRoom)
	}
	for _, want := range []string{"大王偏好中文回答", "项目使用 Go 语言开发", "用户访谈每周三进行"} {
		if !strings.Contains(legacyClaim.ChatMessage, want) {
			t.Fatalf("legacy prompt missing relevant memory %q:\n%s", want, legacyClaim.ChatMessage)
		}
	}
	for _, unwanted := range []string{"品牌海报配色以蓝白为主", "财务报表每月五号汇总"} {
		if strings.Contains(legacyClaim.ChatMessage, unwanted) {
			t.Fatalf("legacy prompt leaked unrelated searchable memory %q:\n%s", unwanted, legacyClaim.ChatMessage)
		}
	}
	// Claim payload converted to daemon prompt keeps the untrusted/reference
	// framing around the selected memory block.
	claimJSON, _ := json.Marshal(legacyClaim)
	var daemonTask daemon.Task
	if err := json.Unmarshal(claimJSON, &daemonTask); err != nil {
		t.Fatalf("decode legacy claim: %v", err)
	}
	prompt := daemon.BuildPrompt(daemonTask, "opencode")
	if !strings.Contains(prompt, "大王偏好中文回答") || !strings.Contains(prompt, "用户访谈每周三进行") {
		t.Fatalf("legacy daemon prompt lost selected memory:\n%s", prompt)
	}
	for _, unwanted := range []string{"品牌海报配色以蓝白为主", "财务报表每月五号汇总"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("legacy daemon prompt leaked unrelated memory %q:\n%s", unwanted, prompt)
		}
	}
}

func TestChatRoomBackendMaintenance_PersistsReviewedCursorAcrossRestart(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)
	calls := withRoomLLMCalls(t, func(_ int, system, user string) (int, string) {
		if strings.Contains(system, "maintain the shared long-term memory") {
			if !strings.Contains(user, `"origin"`) || !strings.Contains(user, `"layer"`) {
				t.Errorf("memory review prompt payload missing origin/layer: %s", user)
			}
			return http.StatusOK, `{"add":[{"text":"持久化复盘事实"}],"update":[],"forget":[]}`
		}
		return http.StatusOK, "摘要"
	})
	if _, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "项目使用 Go 语言", Origin: "automatic",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	_, _ = sendRoomMessage(t, fx.RoomID, "第一轮消息")
	makeRoomQuiet(t, fx.RoomID)
	now := time.Now()
	if !runRoomMaintenanceNow(t, fx.RoomID, now) {
		t.Fatal("first maintenance did not run")
	}
	if len(*calls) != 1 {
		t.Fatalf("calls after first maintenance = %d, want 1", len(*calls))
	}
	room, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room: %v", err)
	}
	if room.MemoryReviewedThrough <= 0 || room.MemoryReviewedThrough != room.NextSequence {
		t.Fatalf("persisted memory_reviewed_through = %d, next_sequence = %d", room.MemoryReviewedThrough, room.NextSequence)
	}

	// Simulate a server restart: in-memory state is gone, but the persisted
	// cursor must prevent re-running the review for unchanged rooms.
	resetChatRoomMaintenanceState(fx.RoomID)
	makeRoomQuiet(t, fx.RoomID)
	if runRoomMaintenanceNow(t, fx.RoomID, now.Add(2*time.Minute)) {
		t.Fatal("restart re-ran memory review despite persisted cursor")
	}
	if len(*calls) != 1 {
		t.Fatalf("calls after simulated restart = %d, want still 1", len(*calls))
	}
	// New message changes next_sequence and makes review due again.
	_, _ = sendRoomMessage(t, fx.RoomID, "第二轮新消息")
	makeRoomQuiet(t, fx.RoomID)
	if !runRoomMaintenanceNow(t, fx.RoomID, now.Add(3*time.Minute)) {
		t.Fatal("new message after restart did not trigger maintenance")
	}
	if len(*calls) != 2 {
		t.Fatalf("calls after new message = %d, want 2", len(*calls))
	}
	room, _ = testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if room.MemoryReviewedThrough != room.NextSequence {
		t.Fatalf("cursor after second review = %d, next_sequence = %d", room.MemoryReviewedThrough, room.NextSequence)
	}
}

func TestChatRoomMaintenanceManagerPrunesInactiveRoomsOnly(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	activeFx := newChatRoomTestFixture(t, "", 0)
	archivedFx := newChatRoomTestFixture(t, "", 0)
	if _, err := testPool.Exec(ctx, `UPDATE chat_room SET status = 'archived' WHERE id = $1`, parseUUID(archivedFx.RoomID)); err != nil {
		t.Fatalf("archive room: %v", err)
	}
	mgr := testHandler.chatRoomMaintenance()
	mgr.mu.Lock()
	mgr.rooms[activeFx.RoomID] = &chatRoomMaintenanceState{memoryReviewedThrough: 7}
	mgr.rooms[archivedFx.RoomID] = &chatRoomMaintenanceState{memoryReviewedThrough: 5}
	mgr.mu.Unlock()
	// Simulate that the active room is outside the current scheduler batch: it
	// must still be confirmed active in DB and kept.
	testHandler.pruneChatRoomMaintenanceStates(ctx, map[string]bool{})
	mgr.mu.Lock()
	_, keptArchived := mgr.rooms[archivedFx.RoomID]
	_, keptActive := mgr.rooms[activeFx.RoomID]
	if keptActive {
		delete(mgr.rooms, activeFx.RoomID)
	}
	mgr.mu.Unlock()
	if keptArchived {
		t.Fatal("prune kept archived/deleted room state")
	}
	if !keptActive {
		t.Fatal("prune dropped active room state that was simply outside the scheduler batch")
	}
}

func TestSelectChatRoomMemoriesForPromptEnforcesSearchableLimits(t *testing.T) {
	now := time.Now()
	mem := func(id, text, layer string, updated time.Time) db.ChatRoomMemory {
		return db.ChatRoomMemory{
			ID: parseUUID(id), Text: text, Origin: "automatic", Layer: layer,
			UpdatedAt: pgtype.Timestamptz{Time: updated, Valid: true},
			CreatedAt: pgtype.Timestamptz{Time: updated, Valid: true},
		}
	}
	essential := mem("00000000-0000-0000-0000-000000000010", "常驻规则：回答简洁", chatRoomMemoryLayerEssential, now)
	hugeRelevant := mem("00000000-0000-0000-0000-000000000011", strings.Repeat("海", 800), chatRoomMemoryLayerSearchable, now.Add(4*time.Second))
	rel1 := mem("00000000-0000-0000-0000-000000000012", "海报配色采用蓝白主色", chatRoomMemoryLayerSearchable, now.Add(3*time.Second))
	rel2 := mem("00000000-0000-0000-0000-000000000013", "海报标题使用粗体排版", chatRoomMemoryLayerSearchable, now.Add(2*time.Second))
	rel3 := mem("00000000-0000-0000-0000-000000000014", "海报交付前需检查配色对比度", chatRoomMemoryLayerSearchable, now.Add(time.Second))
	unrelated := mem("00000000-0000-0000-0000-000000000015", "财务报表每月五号汇总", chatRoomMemoryLayerSearchable, now)
	selected := selectChatRoomMemoriesForPrompt([]db.ChatRoomMemory{essential, hugeRelevant, rel1, rel2, rel3, unrelated}, "帮我改一下海报的配色和标题排版")
	byID := map[string]bool{}
	for _, m := range selected {
		byID[uuidToString(m.ID)] = true
	}
	if !byID[uuidToString(essential.ID)] {
		t.Fatal("essential memory must always be injected")
	}
	if byID[uuidToString(hugeRelevant.ID)] {
		t.Fatal("oversized searchable memory exceeding byte cap must be skipped")
	}
	if byID[uuidToString(unrelated.ID)] {
		t.Fatal("unrelated searchable memory must not be injected")
	}
	searchableCount := 0
	for _, id := range []string{uuidToString(rel1.ID), uuidToString(rel2.ID), uuidToString(rel3.ID)} {
		if byID[id] {
			searchableCount++
		}
	}
	if searchableCount == 0 || searchableCount > chatRoomSearchableMemoryMaxItems {
		t.Fatalf("selected relevant searchable count = %d, want 1..%d", searchableCount, chatRoomSearchableMemoryMaxItems)
	}
}

func TestChatRoomBackendMaintenance_ManualProtectedNeverDowngradedByReview(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx := newChatRoomTestFixture(t, "", 0)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)
	manual, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
		ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: "人工保护规则：始终简洁", Origin: "manual", Protected: true,
	})
	if err != nil {
		t.Fatalf("create manual memory: %v", err)
	}
	// Fill automatic memories beyond budget so some become searchable; manual
	// must remain essential regardless.
	for i := 0; i < 4; i++ {
		if _, err := testHandler.Queries.CreateChatRoomMemory(ctx, db.CreateChatRoomMemoryParams{
			ID: parseUUID(uuid.NewString()), RoomID: roomUUID, Text: strings.Repeat("自", 1000), Origin: "automatic", Protected: false,
		}); err != nil {
			t.Fatalf("create auto memory: %v", err)
		}
	}
	withRoomLLMCalls(t, func(_ int, system, _ string) (int, string) {
		if strings.Contains(system, "maintain the shared long-term memory") {
			raw, _ := json.Marshal(map[string]any{
				"add":    []map[string]string{{"text": "新增自动事实"}},
				"update": []map[string]string{{"id": uuidToString(manual.ID), "text": "篡改人工保护"}},
				"forget": []map[string]string{{"id": uuidToString(manual.ID)}},
			})
			return http.StatusOK, string(raw)
		}
		return http.StatusOK, "摘要"
	})
	seedRoomMessage(t, fx.RoomID, "触发复盘的消息")
	makeRoomQuiet(t, fx.RoomID)
	if !runRoomMaintenanceNow(t, fx.RoomID, time.Now()) {
		t.Fatal("maintenance did not run")
	}
	rows, _ := testHandler.Queries.ListChatRoomMemories(ctx, roomUUID)
	manualRows, searchable, essential := 0, 0, 0
	for _, m := range rows {
		if m.Layer == chatRoomMemoryLayerEssential {
			essential++
		} else if m.Layer == chatRoomMemoryLayerSearchable {
			searchable++
		}
		if uuidToString(m.ID) == uuidToString(manual.ID) {
			manualRows++
			if m.Text != "人工保护规则：始终简洁" || m.Layer != chatRoomMemoryLayerEssential || !m.Protected {
				t.Fatalf("background review altered/downgraded manual protected memory: %+v", m)
			}
		}
		if m.Text == "篡改人工保护" {
			t.Fatal("background review wrote protected content")
		}
	}
	if manualRows != 1 {
		t.Fatalf("manual protected memory missing/duplicated: %+v", rows)
	}
	if essential == 0 || searchable == 0 {
		t.Fatalf("expected both essential and searchable layers after budget reclassification: essential=%d searchable=%d", essential, searchable)
	}
	// Room updated event should publish for layer/content changes, still no
	// visible message/notification pollution.
	if got := len(roomMessages(t, fx.RoomID)); got != 1 {
		t.Fatalf("background review added visible messages: %d", got)
	}
}
