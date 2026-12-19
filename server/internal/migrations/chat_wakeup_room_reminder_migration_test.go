package migrations

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestChatWakeupRoomReminderMigration862863 verifies DAWE-96 migrations:
// 862 adds room scope/columns while keeping private rows intact; 863 moves
// only still-waiting one-shot "提醒：" routines into chat_wakeup and pauses the
// original routine, leaving periodic routines and historical rows alone. The
// down migrations restore active migrated reminders and preserve private ones.
func TestChatWakeupRoomReminderMigration862863(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("integration test requires Postgres at DATABASE_URL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to Postgres: %v", err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire Postgres connection: %v", err)
	}
	defer conn.Release()

	const schema = "chat_wakeup_room_reminder_migration_test"
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	}
	cleanup()
	t.Cleanup(cleanup)
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create isolated schema: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT set_config('search_path', $1, false)`, schema); err != nil {
		t.Fatalf("set isolated search_path: %v", err)
	}
	if _, err := conn.Exec(ctx, `
		CREATE TABLE chat_wakeup (
			id UUID PRIMARY KEY,
			workspace_id UUID NOT NULL,
			chat_session_id UUID NOT NULL,
			agent_id UUID NOT NULL,
			requester_id UUID NOT NULL,
			source_task_id UUID,
			source_message_id UUID,
			title TEXT NOT NULL,
			instruction TEXT NOT NULL,
			kind TEXT NOT NULL CHECK (kind IN ('condition', 'at', 'check')),
			condition JSONB,
			condition_state TEXT NOT NULL DEFAULT '',
			interval_seconds BIGINT,
			fire_at TIMESTAMPTZ,
			next_eval_at TIMESTAMPTZ NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL,
			status TEXT NOT NULL DEFAULT 'active'
				CHECK (status IN ('active', 'fired', 'expired', 'cancelled', 'failed')),
			end_reason TEXT,
			ended_at TIMESTAMPTZ,
			check_count INTEGER NOT NULL DEFAULT 0,
			last_check_note TEXT,
			last_checked_at TIMESTAMPTZ,
			last_checkin_task_id UUID,
			last_task_id UUID,
			last_fired_at TIMESTAMPTZ,
			last_error TEXT,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			CHECK ((kind = 'condition') = (condition IS NOT NULL)),
			CHECK ((kind = 'at') = (fire_at IS NOT NULL)),
			CHECK ((kind = 'check') = (interval_seconds IS NOT NULL))
		);
		CREATE TABLE chat_room (
			id UUID PRIMARY KEY,
			workspace_id UUID NOT NULL,
			creator_id UUID NOT NULL,
			lead_agent_id UUID NOT NULL
		);
		CREATE TABLE chat_room_routine (
			id UUID PRIMARY KEY,
			workspace_id UUID NOT NULL,
			room_id UUID NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			instruction TEXT NOT NULL,
			schedule_type TEXT NOT NULL DEFAULT 'cron',
			cron_expression TEXT,
			interval_seconds INT,
			timezone TEXT NOT NULL DEFAULT 'UTC',
			target_mode TEXT NOT NULL DEFAULT 'route',
			target_agent_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
			status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused')),
			max_runs INT,
			max_runs_per_day INT,
			missed_policy TEXT NOT NULL DEFAULT 'skip',
			next_run_at TIMESTAMPTZ,
			last_run_at TIMESTAMPTZ,
			run_count BIGINT NOT NULL DEFAULT 0,
			created_by_type TEXT NOT NULL DEFAULT 'member',
			created_by_id UUID,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`); err != nil {
		t.Fatalf("create minimal tables: %v", err)
	}

	const (
		workspace = "00000000-0000-4000-8000-000000000001"
		session   = "00000000-0000-4000-8000-000000000002"
		room      = "00000000-0000-4000-8000-000000000003"
		creator   = "00000000-0000-4000-8000-000000000004"
		lead      = "00000000-0000-4000-8000-000000000005"
		reminder  = "00000000-0000-4000-8000-000000000006"
		routine1  = "00000000-0000-4000-8000-000000000011"
		routine2  = "00000000-0000-4000-8000-000000000012"
		routine3  = "00000000-0000-4000-8000-000000000013"
		periodic  = "00000000-0000-4000-8000-000000000014"
	)
	nextRun := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	if _, err := conn.Exec(ctx, `
		INSERT INTO chat_room (id, workspace_id, creator_id, lead_agent_id)
		VALUES ($1, $2, $3, $4)`, room, workspace, creator, lead); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `
		INSERT INTO chat_wakeup (id, workspace_id, chat_session_id, agent_id, requester_id, title, instruction, kind, fire_at, next_eval_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, 'PR merged', 'report it', 'at', $6, $6, $6)`,
		reminder, workspace, session, lead, creator, nextRun); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `
		INSERT INTO chat_room_routine (id, workspace_id, room_id, name, instruction, schedule_type, cron_expression, timezone, target_mode, target_agent_ids, status, max_runs, missed_policy, next_run_at, created_by_type, created_by_id)
		VALUES
		($1, $5, $6, '提醒：喝水', '提醒：喝水', 'cron', '0 10 * * *', 'Asia/Shanghai', 'route', '[]'::jsonb, 'active', 1, 'catch_up', $7, 'agent', $8),
		($2, $5, $6, '提醒：旧的已完成', '提醒：旧的已完成', 'cron', '0 10 * * *', 'Asia/Shanghai', 'route', '[]'::jsonb, 'paused', 1, 'catch_up', $7, 'agent', $8),
		($3, $5, $6, '提醒：成员定向', '提醒：成员定向', 'cron', '0 10 * * *', 'Asia/Shanghai', 'members', '["00000000-0000-4000-8000-000000000005"]'::jsonb, 'active', 1, 'catch_up', $7, 'agent', $8),
		($4, $5, $6, '每日站会', '汇报进度', 'cron', '0 9 * * *', 'Asia/Shanghai', 'route', '[]'::jsonb, 'active', 5, 'skip', $7, 'member', $8)`,
		routine1, routine2, routine3, periodic, workspace, room, nextRun, lead); err != nil {
		t.Fatal(err)
	}
	// routine2 above is paused, so make a fourth active one-shot without a run
	// slot to prove waiting routines are the only ones migrated.
	if _, err := conn.Exec(ctx, `
		INSERT INTO chat_room_routine (id, workspace_id, room_id, name, instruction, schedule_type, cron_expression, timezone, target_mode, target_agent_ids, status, max_runs, missed_policy, next_run_at, created_by_type, created_by_id)
		VALUES ('00000000-0000-4000-8000-000000000015', $1, $2, '提醒：没有下次', '提醒：没有下次', 'cron', '0 10 * * *', 'Asia/Shanghai', 'route', '[]'::jsonb, 'active', 1, 'catch_up', NULL, 'agent', $3)`,
		workspace, room, lead); err != nil {
		t.Fatal(err)
	}

	applyMigrationFile(t, ctx, conn.Conn(), "862_chat_wakeup_room_scope.up.sql")
	applyMigrationFile(t, ctx, conn.Conn(), "863_chat_wakeup_legacy_reminder_migration.up.sql")
	// Re-applying 863 is a no-op (idempotent data migration).
	applyMigrationFile(t, ctx, conn.Conn(), "863_chat_wakeup_legacy_reminder_migration.up.sql")

	var migrated int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM chat_wakeup WHERE scope = 'room' AND legacy_routine_id IS NOT NULL`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if migrated != 2 {
		t.Fatalf("migrated wakeups = %d, want 2 (routine1 + routine3)", migrated)
	}
	var scope, title, instruction, kind, status, targetMode, agentID, requesterID string
	var sessionID *string
	var fireAt time.Time
	if err := conn.QueryRow(ctx, `
		SELECT scope, chat_session_id::text, agent_id::text, requester_id::text, title, instruction, kind, status, target_mode, fire_at
		FROM chat_wakeup WHERE legacy_routine_id = $1`, routine1,
	).Scan(&scope, &sessionID, &agentID, &requesterID, &title, &instruction, &kind, &status, &targetMode, &fireAt); err != nil {
		t.Fatalf("load migrated reminder: %v", err)
	}
	if scope != "room" || sessionID != nil || agentID != lead || requesterID != creator ||
		title != "喝水" || instruction != "提醒：喝水" || kind != "at" || status != "active" || targetMode != "route" ||
		!fireAt.Equal(nextRun) {
		t.Fatalf("unexpected migrated reminder: scope=%s session=%v agent=%s requester=%s title=%q instr=%q kind=%s status=%s target=%s fire=%s",
			scope, sessionID, agentID, requesterID, title, instruction, kind, status, targetMode, fireAt)
	}
	if err := conn.QueryRow(ctx, `
		SELECT target_mode, target_agent_ids->>0
		FROM chat_wakeup WHERE legacy_routine_id = $1`, routine3,
	).Scan(&targetMode, &agentID); err != nil {
		t.Fatal(err)
	}
	if targetMode != "members" || agentID != lead {
		t.Fatalf("members reminder target = %s/%s", targetMode, agentID)
	}
	var r1Status, r3Status, periodicStatus string
	var r1Next, r3Next, periodicNext *time.Time
	if err := conn.QueryRow(ctx, `SELECT status, next_run_at FROM chat_room_routine WHERE id = $1`, routine1).Scan(&r1Status, &r1Next); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT status, next_run_at FROM chat_room_routine WHERE id = $1`, routine3).Scan(&r3Status, &r3Next); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT status, next_run_at FROM chat_room_routine WHERE id = $1`, periodic).Scan(&periodicStatus, &periodicNext); err != nil {
		t.Fatal(err)
	}
	if r1Status != "paused" || r3Status != "paused" || r1Next != nil || r3Next != nil {
		t.Fatalf("migrated routines = %s/%s next=%v/%v, want paused with no next_run_at", r1Status, r3Status, r1Next, r3Next)
	}
	if periodicStatus != "active" || periodicNext == nil || !periodicNext.Equal(nextRun) {
		t.Fatalf("periodic routine changed: status=%s next=%v", periodicStatus, periodicNext)
	}
	// The existing private wakeup defaults to session scope with no changes.
	var privateScope string
	var privateSession string
	if err := conn.QueryRow(ctx, `SELECT scope, chat_session_id::text FROM chat_wakeup WHERE id = $1`, reminder).Scan(&privateScope, &privateSession); err != nil {
		t.Fatal(err)
	}
	if privateScope != "session" || privateSession != session {
		t.Fatalf("private wakeup after migration = %s/%s", privateScope, privateSession)
	}

	// Down restores active migrated reminders to their routines, then 862's
	// down removes room rows/columns while preserving private wakeups.
	applyMigrationFile(t, ctx, conn.Conn(), "863_chat_wakeup_legacy_reminder_migration.down.sql")
	if err := conn.QueryRow(ctx, `SELECT status, next_run_at FROM chat_room_routine WHERE id = $1`, routine1).Scan(&r1Status, &r1Next); err != nil {
		t.Fatal(err)
	}
	if r1Status != "active" || r1Next == nil || !r1Next.Equal(nextRun) {
		t.Fatalf("routine1 rollback = %s next=%v, want active at %s", r1Status, r1Next, nextRun)
	}
	applyMigrationFile(t, ctx, conn.Conn(), "862_chat_wakeup_room_scope.down.sql")
	var privateCount int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM chat_wakeup WHERE id = $1`, reminder).Scan(&privateCount); err != nil {
		t.Fatal(err)
	}
	if privateCount != 1 {
		t.Fatalf("private wakeup count after rollback = %d, want 1", privateCount)
	}
}
