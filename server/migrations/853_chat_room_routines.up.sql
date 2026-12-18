-- DAWE-85: room-scoped routines (group chat scheduled instructions).
-- Relationships are enforced in application code, matching 832_chat_room
-- (no foreign keys / cascades in this schema area).
CREATE TABLE IF NOT EXISTS chat_room_routine (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    room_id UUID NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    instruction TEXT NOT NULL,
    schedule_type TEXT NOT NULL DEFAULT 'interval'
        CHECK (schedule_type IN ('cron', 'interval')),
    cron_expression TEXT,
    interval_seconds INT CHECK (interval_seconds IS NULL OR interval_seconds >= 180),
    timezone TEXT NOT NULL DEFAULT 'UTC',
    target_mode TEXT NOT NULL DEFAULT 'route'
        CHECK (target_mode IN ('route', 'members')),
    target_agent_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    status TEXT NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'paused')),
    max_runs INT CHECK (max_runs IS NULL OR max_runs > 0),
    max_runs_per_day INT CHECK (max_runs_per_day IS NULL OR max_runs_per_day > 0),
    missed_policy TEXT NOT NULL DEFAULT 'skip'
        CHECK (missed_policy IN ('catch_up', 'skip')),
    next_run_at TIMESTAMPTZ,
    last_run_at TIMESTAMPTZ,
    run_count BIGINT NOT NULL DEFAULT 0,
    created_by_type TEXT NOT NULL DEFAULT 'member'
        CHECK (created_by_type IN ('member', 'agent')),
    created_by_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (
        (schedule_type = 'cron' AND cron_expression IS NOT NULL AND cron_expression <> '')
        OR (schedule_type = 'interval' AND interval_seconds IS NOT NULL AND interval_seconds >= 180)
    )
);

CREATE INDEX IF NOT EXISTS idx_chat_room_routine_room
    ON chat_room_routine (room_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_chat_room_routine_schedulable
    ON chat_room_routine (status, next_run_at)
    WHERE status = 'active' AND next_run_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS chat_room_routine_run (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    routine_id UUID NOT NULL,
    room_id UUID NOT NULL,
    workspace_id UUID NOT NULL,
    planned_at TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL DEFAULT 'failed'
        CHECK (status IN ('succeeded', 'failed', 'skipped')),
    trigger_message_id UUID,
    task_count INT NOT NULL DEFAULT 0,
    attempts INT NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (routine_id, planned_at)
);

CREATE INDEX IF NOT EXISTS idx_chat_room_routine_run_routine
    ON chat_room_routine_run (routine_id, planned_at DESC);
