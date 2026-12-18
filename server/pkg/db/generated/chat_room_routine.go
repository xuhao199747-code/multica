package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Hand-written data access for group chat routines (DAWE-85), matching the
// style of chat_room.go.

const chatRoomRoutineColumns = `
	id, workspace_id, room_id, name, instruction, schedule_type, cron_expression,
	interval_seconds, timezone, target_mode, target_agent_ids, status, max_runs,
	max_runs_per_day, missed_policy, next_run_at, last_run_at, run_count,
	created_by_type, created_by_id, created_at, updated_at`

func scanChatRoomRoutine(row pgx.Row) (ChatRoomRoutine, error) {
	var r ChatRoomRoutine
	err := row.Scan(
		&r.ID, &r.WorkspaceID, &r.RoomID, &r.Name, &r.Instruction, &r.ScheduleType,
		&r.CronExpression, &r.IntervalSeconds, &r.Timezone, &r.TargetMode,
		&r.TargetAgentIDs, &r.Status, &r.MaxRuns, &r.MaxRunsPerDay, &r.MissedPolicy,
		&r.NextRunAt, &r.LastRunAt, &r.RunCount, &r.CreatedByType, &r.CreatedByID,
		&r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}

type CreateChatRoomRoutineParams struct {
	ID              pgtype.UUID
	WorkspaceID     pgtype.UUID
	RoomID          pgtype.UUID
	Name            string
	Instruction     string
	ScheduleType    string
	CronExpression  pgtype.Text
	IntervalSeconds pgtype.Int4
	Timezone        string
	TargetMode      string
	TargetAgentIDs  []byte
	Status          string
	MaxRuns         pgtype.Int4
	MaxRunsPerDay   pgtype.Int4
	MissedPolicy    string
	NextRunAt       pgtype.Timestamptz
	CreatedByType   string
	CreatedByID     pgtype.UUID
}

func (q *Queries) CreateChatRoomRoutine(ctx context.Context, arg CreateChatRoomRoutineParams) (ChatRoomRoutine, error) {
	meta := arg.TargetAgentIDs
	if len(meta) == 0 {
		meta = []byte("[]")
	}
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_routine (
			id, workspace_id, room_id, name, instruction, schedule_type,
			cron_expression, interval_seconds, timezone, target_mode,
			target_agent_ids, status, max_runs, max_runs_per_day, missed_policy,
			next_run_at, created_by_type, created_by_id
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		RETURNING `+chatRoomRoutineColumns,
		arg.ID, arg.WorkspaceID, arg.RoomID, arg.Name, arg.Instruction, arg.ScheduleType,
		arg.CronExpression, arg.IntervalSeconds, arg.Timezone, arg.TargetMode,
		meta, arg.Status, arg.MaxRuns, arg.MaxRunsPerDay, arg.MissedPolicy,
		arg.NextRunAt, arg.CreatedByType, arg.CreatedByID)
	return scanChatRoomRoutine(row)
}

func (q *Queries) GetChatRoomRoutine(ctx context.Context, id pgtype.UUID) (ChatRoomRoutine, error) {
	return scanChatRoomRoutine(q.db.QueryRow(ctx, `SELECT `+chatRoomRoutineColumns+` FROM chat_room_routine WHERE id = $1`, id))
}

func (q *Queries) GetChatRoomRoutineInRoom(ctx context.Context, id, roomID pgtype.UUID) (ChatRoomRoutine, error) {
	return scanChatRoomRoutine(q.db.QueryRow(ctx, `SELECT `+chatRoomRoutineColumns+` FROM chat_room_routine WHERE id = $1 AND room_id = $2`, id, roomID))
}

func (q *Queries) ListChatRoomRoutines(ctx context.Context, roomID pgtype.UUID) ([]ChatRoomRoutine, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomRoutineColumns+` FROM chat_room_routine
		WHERE room_id = $1 ORDER BY created_at DESC, id DESC`, roomID)
	if err != nil {
		return nil, err
	}
	return scanChatRoomRoutines(rows)
}

func (q *Queries) ListSchedulableChatRoomRoutines(ctx context.Context) ([]ChatRoomRoutine, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomRoutineColumns+` FROM chat_room_routine
		WHERE status = 'active' AND next_run_at IS NOT NULL
		ORDER BY next_run_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	return scanChatRoomRoutines(rows)
}

func scanChatRoomRoutines(rows pgx.Rows) ([]ChatRoomRoutine, error) {
	defer rows.Close()
	var out []ChatRoomRoutine
	for rows.Next() {
		r, err := scanChatRoomRoutine(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type UpdateChatRoomRoutineParams struct {
	ID              pgtype.UUID
	RoomID          pgtype.UUID
	Name            string
	Instruction     string
	ScheduleType    string
	CronExpression  pgtype.Text
	IntervalSeconds pgtype.Int4
	Timezone        string
	TargetMode      string
	TargetAgentIDs  []byte
	MaxRuns         pgtype.Int4
	MaxRunsPerDay   pgtype.Int4
	MissedPolicy    string
	NextRunAt       pgtype.Timestamptz
}

func (q *Queries) UpdateChatRoomRoutine(ctx context.Context, arg UpdateChatRoomRoutineParams) (ChatRoomRoutine, error) {
	meta := arg.TargetAgentIDs
	if len(meta) == 0 {
		meta = []byte("[]")
	}
	return scanChatRoomRoutine(q.db.QueryRow(ctx, `
		UPDATE chat_room_routine SET
			name = $3, instruction = $4, schedule_type = $5, cron_expression = $6,
			interval_seconds = $7, timezone = $8, target_mode = $9,
			target_agent_ids = $10, max_runs = $11, max_runs_per_day = $12,
			missed_policy = $13, next_run_at = $14, updated_at = now()
		WHERE id = $1 AND room_id = $2
		RETURNING `+chatRoomRoutineColumns,
		arg.ID, arg.RoomID, arg.Name, arg.Instruction, arg.ScheduleType,
		arg.CronExpression, arg.IntervalSeconds, arg.Timezone, arg.TargetMode,
		meta, arg.MaxRuns, arg.MaxRunsPerDay, arg.MissedPolicy, arg.NextRunAt))
}

func (q *Queries) SetChatRoomRoutineStatus(ctx context.Context, id, roomID pgtype.UUID, status string, nextRunAt pgtype.Timestamptz) (ChatRoomRoutine, error) {
	return scanChatRoomRoutine(q.db.QueryRow(ctx, `
		UPDATE chat_room_routine SET status = $3, next_run_at = $4, updated_at = now()
		WHERE id = $1 AND room_id = $2
		RETURNING `+chatRoomRoutineColumns, id, roomID, status, nextRunAt))
}

func (q *Queries) AdvanceChatRoomRoutine(ctx context.Context, id pgtype.UUID, nextRunAt, lastRunAt pgtype.Timestamptz, incrementRuns bool) (ChatRoomRoutine, error) {
	return scanChatRoomRoutine(q.db.QueryRow(ctx, `
		UPDATE chat_room_routine SET
			next_run_at = $2,
			last_run_at = COALESCE($3, last_run_at),
			run_count = run_count + CASE WHEN $4 THEN 1 ELSE 0 END,
			updated_at = now()
		WHERE id = $1
		RETURNING `+chatRoomRoutineColumns, id, nextRunAt, lastRunAt, incrementRuns))
}

func (q *Queries) DeleteChatRoomRoutine(ctx context.Context, id, roomID pgtype.UUID) (int64, error) {
	tag, err := q.db.Exec(ctx, `DELETE FROM chat_room_routine WHERE id = $1 AND room_id = $2`, id, roomID)
	return tag.RowsAffected(), err
}

// ---- Routine runs ----

const chatRoomRoutineRunColumns = `
	id, routine_id, room_id, workspace_id, planned_at, status,
	trigger_message_id, task_count, attempts, error, started_at, finished_at, created_at`

func scanChatRoomRoutineRun(row pgx.Row) (ChatRoomRoutineRun, error) {
	var r ChatRoomRoutineRun
	err := row.Scan(
		&r.ID, &r.RoutineID, &r.RoomID, &r.WorkspaceID, &r.PlannedAt, &r.Status,
		&r.TriggerMessageID, &r.TaskCount, &r.Attempts, &r.Error,
		&r.StartedAt, &r.FinishedAt, &r.CreatedAt,
	)
	return r, err
}

// StartChatRoomRoutineRun upserts the run row for (routine, planned_at) and
// increments attempts. A retry of the same plan keeps one run row.
func (q *Queries) StartChatRoomRoutineRun(ctx context.Context, id, routineID, roomID, workspaceID pgtype.UUID, plannedAt pgtype.Timestamptz) (ChatRoomRoutineRun, error) {
	return scanChatRoomRoutineRun(q.db.QueryRow(ctx, `
		INSERT INTO chat_room_routine_run (id, routine_id, room_id, workspace_id, planned_at, status, attempts, started_at)
		VALUES ($1,$2,$3,$4,$5,'failed',1,now())
		ON CONFLICT (routine_id, planned_at) DO UPDATE SET
			attempts = chat_room_routine_run.attempts + 1,
			started_at = now(),
			finished_at = NULL
		RETURNING `+chatRoomRoutineRunColumns, id, routineID, roomID, workspaceID, plannedAt))
}

// SetChatRoomRoutineRunTriggerMessage persists the trigger message as soon as
// it is created, so a retry of the same plan reuses it instead of posting a
// duplicate routine message into the room.
func (q *Queries) SetChatRoomRoutineRunTriggerMessage(ctx context.Context, id, triggerMessageID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `UPDATE chat_room_routine_run SET trigger_message_id = $2 WHERE id = $1`, id, triggerMessageID)
	return err
}

func (q *Queries) FinishChatRoomRoutineRun(ctx context.Context, id pgtype.UUID, status string, triggerMessageID pgtype.UUID, taskCount int, errText string) (ChatRoomRoutineRun, error) {
	return scanChatRoomRoutineRun(q.db.QueryRow(ctx, `
		UPDATE chat_room_routine_run SET
			status = $2,
			trigger_message_id = COALESCE($3, trigger_message_id),
			task_count = $4,
			error = $5,
			finished_at = now()
		WHERE id = $1
		RETURNING `+chatRoomRoutineRunColumns, id, status, triggerMessageID, taskCount, errText))
}

func (q *Queries) ListChatRoomRoutineRuns(ctx context.Context, routineID pgtype.UUID, limit int) ([]ChatRoomRoutineRun, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomRoutineRunColumns+` FROM chat_room_routine_run
		WHERE routine_id = $1 ORDER BY planned_at DESC, created_at DESC LIMIT $2`, routineID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomRoutineRun
	for rows.Next() {
		r, err := scanChatRoomRoutineRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (q *Queries) CountChatRoomRoutineRunsSince(ctx context.Context, routineID pgtype.UUID, since pgtype.Timestamptz) (int, error) {
	var n int
	err := q.db.QueryRow(ctx, `
		SELECT count(*)::int FROM chat_room_routine_run
		WHERE routine_id = $1 AND planned_at >= $2 AND status = 'succeeded'`, routineID, since).Scan(&n)
	return n, err
}
