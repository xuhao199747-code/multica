-- DAWE-96: one reminder model for 1:1 chat sessions and group chat rooms.
-- Room-scoped reminders live in the same chat_wakeup table, with delivery
-- fields for room routing/retry and a legacy_routine_id when migrated from the
-- previous one-shot "提醒：" group routine. No foreign keys (repo rule).
ALTER TABLE chat_wakeup
    ADD COLUMN IF NOT EXISTS scope TEXT NOT NULL DEFAULT 'session',
    ADD COLUMN IF NOT EXISTS chat_room_id UUID,
    ADD COLUMN IF NOT EXISTS target_mode TEXT NOT NULL DEFAULT 'route',
    ADD COLUMN IF NOT EXISTS target_agent_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS delivery_attempts INT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS last_delivery_error TEXT,
    ADD COLUMN IF NOT EXISTS source_room_task_id UUID,
    ADD COLUMN IF NOT EXISTS source_room_message_id UUID,
    ADD COLUMN IF NOT EXISTS legacy_routine_id UUID;

ALTER TABLE chat_wakeup ALTER COLUMN chat_session_id DROP NOT NULL;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chat_wakeup_scope_check') THEN
        ALTER TABLE chat_wakeup ADD CONSTRAINT chat_wakeup_scope_check
            CHECK (scope IN ('session', 'room'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chat_wakeup_target_mode_check') THEN
        ALTER TABLE chat_wakeup ADD CONSTRAINT chat_wakeup_target_mode_check
            CHECK (target_mode IN ('route', 'members', 'leader'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chat_wakeup_scope_session_check') THEN
        ALTER TABLE chat_wakeup ADD CONSTRAINT chat_wakeup_scope_session_check
            CHECK ((scope = 'session') = (chat_session_id IS NOT NULL));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chat_wakeup_scope_room_check') THEN
        ALTER TABLE chat_wakeup ADD CONSTRAINT chat_wakeup_scope_room_check
            CHECK ((scope = 'room') = (chat_room_id IS NOT NULL));
    END IF;
END $$;
