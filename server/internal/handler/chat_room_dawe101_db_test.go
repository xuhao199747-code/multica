package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestDutyMaintenanceBlocked_DeferredIsNeutralAndKeepsPriorBackoff(t *testing.T) {
	now := time.Now()
	ts := func(d time.Duration) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: now.Add(d), Valid: true}
	}
	kind := service.ChatRoomInternalKindMemoryReview
	deferredMeta := []byte(`{"deferred":true,"deferred_reason":"user_activity"}`)

	if dutyMaintenanceBlocked([]db.ChatRoomTask{
		{Kind: kind, State: "cancelled", Metadata: deferredMeta, CompletedAt: ts(-time.Second)},
	}, kind, now) {
		t.Fatal("a deferred maintenance row must not block rescheduling")
	}
	// A deferral after a real failure must not erase that failure's backoff.
	afterFailure := []db.ChatRoomTask{
		{Kind: kind, State: "cancelled", Metadata: deferredMeta, CompletedAt: ts(-10 * time.Second)},
		{Kind: kind, State: "failed", CompletedAt: ts(-20 * time.Second)},
		{Kind: kind, State: "completed", CompletedAt: ts(-time.Hour)},
	}
	if !dutyMaintenanceBlocked(afterFailure, kind, now) {
		t.Fatal("failure backoff must survive a newer deferred row")
	}
	if dutyMaintenanceBlocked(afterFailure, kind, now.Add(3*time.Minute)) {
		t.Fatal("failure backoff must open after 2m for one prior failure")
	}
	// A deferral after a success does not block either.
	afterCompleted := []db.ChatRoomTask{
		{Kind: kind, State: "cancelled", Metadata: deferredMeta, CompletedAt: ts(-time.Second)},
		{Kind: kind, State: "completed", CompletedAt: ts(-time.Hour)},
	}
	if dutyMaintenanceBlocked(afterCompleted, kind, now) {
		t.Fatal("deferred row after a completed task must not block")
	}
}

func countActiveInternalByKind(t *testing.T, roomID, kind string) int {
	t.Helper()
	return roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_task
		WHERE room_id = $1 AND kind = $2 AND state IN ('queued','running')`, roomID, kind)
}

func countAllInternalByKind(t *testing.T, roomID, kind string) int {
	t.Helper()
	return roomTaskCountByRow(t, `
		SELECT count(*) FROM chat_room_task
		WHERE room_id = $1 AND kind = $2`, roomID, kind)
}

func TestChatRoomDB_UserMessageDefersUnstartedInternalTasksAndRebuildsOnce(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, dutyRuntimeID := setupDutyRouteRoom(t)
	memberID := fx.Members[1]
	memberRuntimeID := handlerTestRuntimeID(t)
	// Old runtime metadata keeps the visible member reply on the default lane
	// so claimNextRoomTask can exercise it.
	setTestRuntimeMetadata(t, memberRuntimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)

	for i := 1; i <= 30; i++ {
		seedRoomMessage(t, fx.RoomID, "历史消息用于生成摘要和记忆复盘")
	}
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("initial maintenance did not schedule")
	}
	memTask := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	sumTask := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindRoomSummary)
	if !memTask.AgentTaskID.Valid || !sumTask.AgentTaskID.Valid {
		t.Fatal("internal tasks missing agent task ids")
	}

	// Make one queued backend task "dispatched but never started" and the
	// other "waiting_local_directory but never started".
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = now()
		WHERE id = $1`, uuidToString(memTask.AgentTaskID)); err != nil {
		t.Fatalf("mark memory_review dispatched: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue
		SET status = 'waiting_local_directory', dispatched_at = now(),
		    wait_reason = '设计稿目录 (held by task abc12345)'
		WHERE id = $1`, uuidToString(sumTask.AgentTaskID)); err != nil {
		t.Fatalf("mark room_summary waiting local directory: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		UPDATE chat_room_task SET state = 'running', updated_at = now() WHERE id = $1`,
		uuidToString(sumTask.ID)); err != nil {
		t.Fatalf("mark summary room task running: %v", err)
	}

	roomBefore, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("load room before send: %v", err)
	}

	_, userTasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[memberID]+" 新消息来了，别让后台任务堵住")
	if len(userTasks) != 1 || userTasks[0].OwnerAgentID != memberID {
		t.Fatalf("user tasks = %+v, want only %s", userTasks, memberID)
	}

	for _, old := range []db.ChatRoomTask{memTask, sumTask} {
		rt := roomTaskByID(t, uuidToString(old.ID))
		if rt.State != "cancelled" {
			t.Fatalf("internal task %s state = %q, want cancelled after user message", rt.Kind, rt.State)
		}
		if !chatRoomInternalTaskDeferred(rt.Metadata) {
			t.Fatalf("internal task %s metadata lost deferred flag: %s", rt.Kind, rt.Metadata)
		}
		at, err := testHandler.Queries.GetAgentTask(ctx, rt.AgentTaskID)
		if err != nil {
			t.Fatalf("load agent task: %v", err)
		}
		if at.Status != "cancelled" || at.StartedAt.Valid {
			t.Fatalf("internal agent task status=%s started_at=%v, want cancelled/unstarted", at.Status, at.StartedAt)
		}
		if at.FailureReason.Valid {
			t.Fatalf("deferred task stored failure_reason %q, want none", at.FailureReason.String)
		}
		var taskCtx map[string]any
		if err := json.Unmarshal(at.Context, &taskCtx); err != nil {
			t.Fatalf("decode deferred task context: %v", err)
		}
		if taskCtx["deferred"] != true {
			t.Fatalf("agent task context missing deferred marker: %s", at.Context)
		}
	}

	roomAfter, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload room: %v", err)
	}
	if roomAfter.MemoryReviewedThrough != roomBefore.MemoryReviewedThrough {
		t.Fatalf("memory cursor advanced on deferral: %d -> %d", roomBefore.MemoryReviewedThrough, roomAfter.MemoryReviewedThrough)
	}
	if _, err := testHandler.Queries.GetChatRoomSummary(ctx, roomUUID); err == nil {
		t.Fatal("deferral wrote a rolling summary")
	}

	// Duty runtime default lane has no claimable internal task (both deferred).
	if got := claimTaskOnLaneForTest(t, dutyRuntimeID, protocol.TaskLaneDefault); got != nil {
		t.Fatalf("deferred internal task was still claimable: %s", uuidToString(got.ID))
	}

	// The user's visible task claims and completes first.
	claim := claimNextRoomTask(t, memberRuntimeID)
	if claim.ID != userTasks[0].AgentTaskID {
		t.Fatalf("claimed %s, want user task %s", claim.ID, userTasks[0].AgentTaskID)
	}
	startRoomAgentTask(t, claim.ID)
	completeRoomAgentTask(t, claim.ID, "用户消息先回复了", "")

	// Room goes quiet again: the same batch is rebuilt idempotently.
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance was not rebuilt after deferral + quiet period")
	}
	if got := countActiveInternalByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview); got != 1 {
		t.Fatalf("active memory_review = %d, want 1", got)
	}
	if got := countActiveInternalByKind(t, fx.RoomID, service.ChatRoomInternalKindRoomSummary); got != 1 {
		t.Fatalf("active room_summary = %d, want 1", got)
	}
	if got := countAllInternalByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview); got != 2 {
		t.Fatalf("total memory_review = %d, want 1 deferred + 1 rebuilt", got)
	}
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler duplicated active internal tasks")
	}
	newMem := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	if newMem.ID == memTask.ID {
		t.Fatal("rebuilt memory_review reused the deferred row instead of creating one")
	}

	// Complete the rebuilt batch exactly once: cursor advances once and no
	// further memory_review is scheduled.
	for i := 0; i < 2; i++ {
		task := claimTaskOnLaneForTest(t, dutyRuntimeID, protocol.TaskLaneDefault)
		if task == nil {
			t.Fatal("expected rebuilt internal task to be claimable")
		}
		startRoomAgentTask(t, uuidToString(task.ID))
		roomTask, err := testHandler.Queries.GetChatRoomTaskByAgentTaskID(ctx, task.ID)
		if err != nil {
			t.Fatalf("load room task for claimed internal task: %v", err)
		}
		if roomTask.Kind == service.ChatRoomInternalKindMemoryReview {
			completeRoomAgentTask(t, uuidToString(task.ID), `{"add":[{"text":"用户偏好简洁回复"}]}`, "")
		} else {
			completeRoomAgentTask(t, uuidToString(task.ID), "较早消息的滚动摘要", "")
		}
	}
	roomFinal, err := testHandler.Queries.GetChatRoom(ctx, roomUUID)
	if err != nil {
		t.Fatalf("reload final room: %v", err)
	}
	if roomFinal.MemoryReviewedThrough <= 0 {
		t.Fatalf("memory cursor did not advance after rebuilt task completed: %+v", roomFinal)
	}
	summary, err := testHandler.Queries.GetChatRoomSummary(ctx, roomUUID)
	if err != nil || summary.ThroughSequence <= 0 {
		t.Fatalf("rolling summary missing after rebuilt task completion: %+v err=%v", summary, err)
	}
	makeRoomQuiet(t, fx.RoomID)
	if testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("scheduler recreated maintenance after completion advanced cursors")
	}
	if got := countAllInternalByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview); got != 2 {
		t.Fatalf("memory_review rows after completion = %d, want exactly deferred + completed", got)
	}
}

func TestChatRoomDB_InternalMaintenanceNotClaimableWhileVisibleRoomTaskActive(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 2)
	member1 := fx.Members[1]
	member2 := fx.Members[2]

	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[member1]+" 先处理用户消息")
	if len(tasks) != 1 {
		t.Fatalf("visible room tasks = %d, want 1", len(tasks))
	}
	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	// Create + enqueue the hidden task directly (bypass the send deferral) to
	// simulate an internal task that raced ahead of the visible task.
	rt, err := testHandler.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID: dbid.NewV7(), RoomID: room.ID, OwnerAgentID: parseUUID(member2),
		Kind: service.ChatRoomInternalKindMemoryReview, Instruction: "hidden review",
		ExpectedResult: "json",
	})
	if err != nil {
		t.Fatalf("create internal room task: %v", err)
	}
	internalTask, err := testHandler.TaskService.EnqueueChatRoomTask(ctx, room, rt, room.CreatorID)
	if err != nil {
		t.Fatalf("enqueue internal room task: %v", err)
	}

	// Priority ordering gives the visible task first claim, then the claim gate
	// must refuse the internal task while the visible one is still active.
	first := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault)
	if first == nil || uuidToString(first.ID) != tasks[0].AgentTaskID {
		t.Fatalf("first claim = %+v, want visible task %s", first, tasks[0].AgentTaskID)
	}
	if again := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault); again != nil {
		t.Fatalf("internal task %s claimed while room had active visible work", uuidToString(again.ID))
	}

	// Visible work finishes → the deferred-by-claim internal task becomes claimable.
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, tasks[0].AgentTaskID); err != nil {
		t.Fatalf("complete visible task: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET state = 'completed', completed_at = now() WHERE id = $1`, tasks[0].ID); err != nil {
		t.Fatalf("complete visible room task: %v", err)
	}
	after := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault)
	if after == nil || uuidToString(after.ID) != uuidToString(internalTask.ID) {
		t.Fatalf("claim after visible completion = %+v, want internal task %s", after, uuidToString(internalTask.ID))
	}
}

func setTestAgentMaxConcurrent(t *testing.T, agentID string, max int) {
	t.Helper()
	var previous int
	if err := testPool.QueryRow(context.Background(), `SELECT max_concurrent_tasks FROM agent WHERE id = $1`, agentID).Scan(&previous); err != nil {
		t.Fatalf("read agent max concurrent: %v", err)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE agent SET max_concurrent_tasks = $2 WHERE id = $1`, agentID, max); err != nil {
		t.Fatalf("update agent max concurrent: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE agent SET max_concurrent_tasks = $2 WHERE id = $1`, agentID, previous)
	})
}

func TestChatRoomDB_RunningInternalSurvivesUserActivityAndDoesNotBlockVisible(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	setTestRuntimeMaxConcurrentTasks(t, runtimeID, 4)
	fx := newChatRoomTestFixture(t, "", 2)
	member := fx.Members[2]
	setTestAgentMaxConcurrent(t, member, 2)

	room, err := testHandler.Queries.GetChatRoom(ctx, parseUUID(fx.RoomID))
	if err != nil {
		t.Fatalf("load room: %v", err)
	}
	rt, err := testHandler.Queries.CreateChatRoomTask(ctx, db.CreateChatRoomTaskParams{
		ID: dbid.NewV7(), RoomID: room.ID, OwnerAgentID: parseUUID(member),
		Kind: service.ChatRoomInternalKindMemoryReview, Instruction: "hidden running",
		ExpectedResult: "json",
	})
	if err != nil {
		t.Fatalf("create internal room task: %v", err)
	}
	internalTask, err := testHandler.TaskService.EnqueueChatRoomTask(ctx, room, rt, room.CreatorID)
	if err != nil {
		t.Fatalf("enqueue internal room task: %v", err)
	}
	claimedInternal := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault)
	if claimedInternal == nil || uuidToString(claimedInternal.ID) != uuidToString(internalTask.ID) {
		t.Fatalf("initial claim = %+v, want internal task %s", claimedInternal, uuidToString(internalTask.ID))
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, uuidToString(internalTask.ID)); err != nil {
		t.Fatalf("mark internal task running: %v", err)
	}

	_, userTasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[member]+" 插队的新消息")
	if len(userTasks) != 1 || userTasks[0].OwnerAgentID != member {
		t.Fatalf("user tasks = %+v, want only %s", userTasks, member)
	}
	stillRunning := roomTaskByID(t, uuidToString(rt.ID))
	if stillRunning.State != "running" && stillRunning.State != "queued" {
		t.Fatalf("running internal task was cancelled by user activity: %+v", stillRunning)
	}
	var internalStatus string
	var internalStarted pgtype.Timestamptz
	if err := testPool.QueryRow(ctx, `SELECT status, started_at FROM agent_task_queue WHERE id = $1`, uuidToString(internalTask.ID)).Scan(&internalStatus, &internalStarted); err != nil {
		t.Fatalf("reload internal task: %v", err)
	}
	if internalStatus != "running" || !internalStarted.Valid {
		t.Fatalf("running internal task status=%s started_at=%v, must not be killed", internalStatus, internalStarted)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET state = 'running' WHERE id = $1`, uuidToString(rt.ID)); err != nil {
		t.Fatalf("mark internal room task running: %v", err)
	}

	// The visible task is claimable even though the same agent still has a
	// running internal task (the null-FK serialization exempts it).
	claimedUser := claimTaskOnLaneForTest(t, runtimeID, protocol.TaskLaneDefault)
	if claimedUser == nil || uuidToString(claimedUser.ID) != userTasks[0].AgentTaskID {
		t.Fatalf("user claim with running internal task = %+v, want %s", claimedUser, userTasks[0].AgentTaskID)
	}
}

func TestChatRoomDB_InternalSweeperDefersUnstartedQueueSilently(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	fx, _, _ := setupDutyRouteRoom(t)
	roomUUID := parseUUID(fx.RoomID)
	resetChatRoomMaintenanceState(fx.RoomID)
	for i := 1; i <= ChatRoomMemoryReviewMinMessages; i++ {
		seedRoomMessage(t, fx.RoomID, "短超时排队测试消息")
	}
	makeRoomQuiet(t, fx.RoomID)
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance did not schedule")
	}
	rt := roomTaskByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview)
	if !rt.AgentTaskID.Valid {
		t.Fatal("internal task missing agent task id")
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET created_at = now() - interval '2 minutes' WHERE id = $1`, uuidToString(rt.AgentTaskID)); err != nil {
		t.Fatalf("age internal task queue time: %v", err)
	}
	beforeMessages := len(roomMessages(t, fx.RoomID))

	if changed := testHandler.SweepStaleChatRoomTasksWithTimeouts(ctx, 15*time.Minute, 5*time.Minute, 100); changed < 1 {
		t.Fatal("sweeper did not defer stale unstarted internal task")
	}
	updated := roomTaskByID(t, uuidToString(rt.ID))
	if updated.State != "cancelled" || !chatRoomInternalTaskDeferred(updated.Metadata) {
		t.Fatalf("stale unstarted internal task state=%q metadata=%s, want deferred cancelled", updated.State, updated.Metadata)
	}
	at, err := testHandler.Queries.GetAgentTask(ctx, rt.AgentTaskID)
	if err != nil {
		t.Fatalf("load deferred agent task: %v", err)
	}
	if at.Status != "cancelled" || at.FailureReason.Valid {
		t.Fatalf("deferred agent task status=%s failure_reason=%q, want cancelled without failure reason", at.Status, at.FailureReason.String)
	}
	if afterMessages := len(roomMessages(t, fx.RoomID)); afterMessages != beforeMessages {
		t.Fatalf("deferral added %d visible messages, want silent", afterMessages-beforeMessages)
	}
	// Deferral is not a failure: quiet-room scheduling can rebuild it at once.
	if !testHandler.scheduleChatRoomInternalMaintenance(ctx, roomUUID, time.Now(), ChatRoomInternalQuietPeriod) {
		t.Fatal("maintenance was not rebuilt after short-timeout deferral")
	}
	if got := countActiveInternalByKind(t, fx.RoomID, service.ChatRoomInternalKindMemoryReview); got != 1 {
		t.Fatalf("active memory_review after rebuild = %d, want 1", got)
	}
}

func TestChatRoomDB_LegacyRuntimeStripsLocalDirectoryForRoomChat(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	projectID := createChatProjectTestProject(t, testWorkspaceID, "Legacy Room Dir Project", "群聊目录降级测试")
	const localPath = "/Users/example/legacy-user-repo"
	resources := []string{
		`{"url":"https://github.com/example/legacy-keep-repo","ref":"main"}`,
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO project_resource (project_id, workspace_id, resource_type, resource_ref, label, position)
		VALUES ($1, $2, 'github_repo', $3::jsonb, 'Keep repo', 0)`,
		projectID, testWorkspaceID, resources[0]); err != nil {
		t.Fatalf("insert github_repo resource: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO project_resource (project_id, workspace_id, resource_type, resource_ref, label, position)
		VALUES ($1, $2, 'local_directory', $3::jsonb, '设计稿目录', 1)`,
		projectID, testWorkspaceID,
		`{"daemon_id":"legacy-daemon","local_path":"`+localPath+`","execution_mode":"in_place","label":"设计稿目录"}`); err != nil {
		t.Fatalf("insert local_directory resource: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM project_resource WHERE project_id = $1`, projectID)
	})

	// A long-running in_place issue task occupies the same local_directory path
	// on this old runtime, reproducing the directory-lock contention.
	holderAgentID := createRoomTestAgent(t, "LegacyInPlaceHolder")
	holderIssueID := dbfx.Issue(t, "long in_place task holds the directory", testutil.Cols{
		"project_id": projectID,
		"priority":   "high",
	})
	dbfx.Task(t, holderAgentID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   holderIssueID,
		"status":     "running",
		"priority":   5,
		"started_at": testutil.Raw("now()"),
	})

	fx := newChatRoomTestFixture(t, projectID, 1)
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[fx.Members[1]]+" 看下本地目录")
	if len(tasks) != 1 {
		t.Fatalf("legacy room tasks = %d, want 1", len(tasks))
	}
	claim := claimNextRoomTask(t, runtimeID)
	if claim.ChatRoom != nil {
		t.Fatalf("legacy runtime must use legacy prompt path, got ChatRoom=%+v", claim.ChatRoom)
	}
	if claim.ChatSessionID != fx.RoomID {
		t.Fatalf("legacy claim chat_session_id=%q, want room id", claim.ChatSessionID)
	}
	foundRepo := false
	for _, r := range claim.ProjectResources {
		if r.ResourceType == "local_directory" {
			t.Fatalf("legacy room claim still carried local_directory: %+v", r)
		}
		if r.ResourceType == "github_repo" {
			foundRepo = true
		}
	}
	if !foundRepo {
		t.Fatalf("legacy room claim dropped unrelated project resources: %+v", claim.ProjectResources)
	}
	if claim.PriorWorkDir != "" {
		t.Fatalf("legacy room claim kept prior work dir %q", claim.PriorWorkDir)
	}
	rawClaim, _ := json.Marshal(claim)
	if strings.Contains(string(rawClaim), localPath) {
		t.Fatalf("legacy degraded claim leaked local path: %s", rawClaim)
	}
	var agentCtx string
	if err := testPool.QueryRow(ctx, `SELECT context::text FROM agent_task_queue WHERE id = $1`, claim.ID).Scan(&agentCtx); err != nil {
		t.Fatalf("read claim task context: %v", err)
	}
	var ctxMap map[string]any
	if err := json.Unmarshal([]byte(agentCtx), &ctxMap); err != nil {
		t.Fatalf("decode claim context: %v", err)
	}
	if ctxMap["local_directory_stripped"] != "legacy_runtime_chat" {
		t.Fatalf("claim context missing degradation marker: %s", agentCtx)
	}

	// New runtime on the same project keeps its local_directory resource.
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.16.0-phase1.46","capabilities":["chat-room-v1"]}`)
	fxNew := newChatRoomTestFixture(t, projectID, 0)
	_, newTasks := sendRoomMessage(t, fxNew.RoomID, "新运行时看目录")
	if len(newTasks) != 1 {
		t.Fatalf("new runtime room tasks = %d, want 1", len(newTasks))
	}
	claimNew := claimNextRoomTask(t, runtimeID)
	if claimNew.ID != newTasks[0].AgentTaskID {
		t.Fatalf("new runtime claim=%s, want %s", claimNew.ID, newTasks[0].AgentTaskID)
	}
	if claimNew.ChatRoom == nil {
		t.Fatal("new runtime claim lost structured chat_room context")
	}
	foundLocalNew := false
	for _, r := range claimNew.ProjectResources {
		if r.ResourceType == "local_directory" {
			foundLocalNew = true
		}
	}
	if !foundLocalNew {
		t.Fatalf("new runtime room claim lost local_directory: %+v", claimNew.ProjectResources)
	}

	// Issue tasks on the legacy runtime are untouched as well.
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	issueAgentID := createRoomTestAgent(t, "LegacyIssueAgent")
	issueID := dbfx.Issue(t, "legacy issue keeps local directory", testutil.Cols{
		"project_id": projectID,
		"priority":   "high",
	})
	issueTaskID := dbfx.Task(t, issueAgentID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   issueID,
		"priority":   3,
	})
	issueClaim := claimNextRoomTask(t, runtimeID)
	if issueClaim.ID != issueTaskID {
		t.Fatalf("issue claim = %s, want %s", issueClaim.ID, issueTaskID)
	}
	foundLocalIssue := false
	for _, r := range issueClaim.ProjectResources {
		if r.ResourceType == "local_directory" {
			foundLocalIssue = true
		}
	}
	if !foundLocalIssue {
		t.Fatalf("legacy issue claim lost local_directory: %+v", issueClaim.ProjectResources)
	}
}

func TestChatRoomDB_RoomWaitReasonUsesRealAgentTaskStateAndClears(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	runtimeID := handlerTestRuntimeID(t)
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`)
	fx := newChatRoomTestFixture(t, "", 1)
	_, tasks := sendRoomMessage(t, fx.RoomID, "@"+fx.Names[fx.Members[1]]+" 等等回复")
	if len(tasks) != 1 {
		t.Fatalf("room tasks = %d, want 1", len(tasks))
	}
	rt := roomTaskByID(t, tasks[0].ID)

	item := findRoomTaskResponse(t, getChatRoomDetail(t, fx.RoomID), tasks[0].ID)
	if item.QueueStatus != "queued" {
		t.Fatalf("queued room task status = %q, want queued", item.QueueStatus)
	}
	if item.WaitReason == "" || !strings.Contains(item.WaitReason, "旧版 Multica") {
		t.Fatalf("legacy queued wait reason = %q, want accurate old-runtime reason", item.WaitReason)
	}
	if item.WaitReason == "正在处理上一条，稍后回复…" {
		t.Fatal("server returned generic queued hint instead of real cause")
	}

	// Daemon parks the backing task on a busy local_directory path.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue
		SET status = 'waiting_local_directory', dispatched_at = now(),
		    wait_reason = '设计稿目录 (held by task abc12345)'
		WHERE id = $1`, uuidToString(rt.AgentTaskID)); err != nil {
		t.Fatalf("park agent task waiting_local_directory: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE chat_room_task SET state = 'running', updated_at = now() WHERE id = $1`, uuidToString(rt.ID)); err != nil {
		t.Fatalf("mark room task running: %v", err)
	}
	item = findRoomTaskResponse(t, getChatRoomDetail(t, fx.RoomID), tasks[0].ID)
	if item.QueueStatus != "waiting_local_directory" {
		t.Fatalf("parked room task queue_status = %q, want waiting_local_directory", item.QueueStatus)
	}
	if !strings.Contains(item.WaitReason, "设计稿目录") || !strings.Contains(item.WaitReason, "abc12345") {
		t.Fatalf("wait reason = %q, want real holder display text", item.WaitReason)
	}

	// Legacy absolute-path reason is dropped on read, never leaked.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET wait_reason = 'local_directory /Users/alice/secret-repo'
		WHERE id = $1`, uuidToString(rt.AgentTaskID)); err != nil {
		t.Fatalf("set legacy absolute wait reason: %v", err)
	}
	item = findRoomTaskResponse(t, getChatRoomDetail(t, fx.RoomID), tasks[0].ID)
	if strings.Contains(item.WaitReason, "/Users/alice") {
		t.Fatalf("wait reason leaked absolute path: %q", item.WaitReason)
	}
	if !strings.Contains(item.WaitReason, "旧版 Multica") || !strings.Contains(item.WaitReason, "本地目录") {
		t.Fatalf("old runtime directory wait reason = %q, want visible legacy directory explanation", item.WaitReason)
	}

	// New runtime prefers the real wait_reason over the legacy wording.
	setTestRuntimeMetadata(t, runtimeID, `{"cli_version":"0.16.0-phase1.46","capabilities":["chat-room-v1"]}`)
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET wait_reason = '设计稿目录 (held by task abc12345)'
		WHERE id = $1`, uuidToString(rt.AgentTaskID)); err != nil {
		t.Fatalf("restore display wait reason: %v", err)
	}
	item = findRoomTaskResponse(t, getChatRoomDetail(t, fx.RoomID), tasks[0].ID)
	if strings.Contains(item.WaitReason, "旧版 Multica") || !strings.Contains(item.WaitReason, "设计稿目录") {
		t.Fatalf("new runtime wait reason = %q, want real wait_reason preferred", item.WaitReason)
	}

	// Resuming clears both the reason and the wait status.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'running', started_at = now(), wait_reason = NULL
		WHERE id = $1`, uuidToString(rt.AgentTaskID)); err != nil {
		t.Fatalf("resume task: %v", err)
	}
	item = findRoomTaskResponse(t, getChatRoomDetail(t, fx.RoomID), tasks[0].ID)
	if item.WaitReason != "" || item.QueueStatus != "" {
		t.Fatalf("resumed task still reports wait reason=%q queue_status=%q", item.WaitReason, item.QueueStatus)
	}
	// Cancellation also reports nothing.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'cancelled', completed_at = now(), wait_reason = 'stale hold'
		WHERE id = $1`, uuidToString(rt.AgentTaskID)); err != nil {
		t.Fatalf("cancel task: %v", err)
	}
	item = findRoomTaskResponse(t, getChatRoomDetail(t, fx.RoomID), tasks[0].ID)
	if item.WaitReason != "" || item.QueueStatus != "" {
		t.Fatalf("cancelled task still reports wait reason=%q queue_status=%q", item.WaitReason, item.QueueStatus)
	}
}
