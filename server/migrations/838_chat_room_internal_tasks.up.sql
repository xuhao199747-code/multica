-- DAWE-71: hidden internal room tasks run by the room leader runtime for
-- memory review and rolling summary maintenance.
ALTER TABLE chat_room_task
    DROP CONSTRAINT IF EXISTS chat_room_task_kind_check,
    ADD CONSTRAINT chat_room_task_kind_check
    CHECK (kind IN ('root', 'assignment', 'reply', 'summary', 'reassign', 'memory_review', 'room_summary')) NOT VALID;

ALTER TABLE chat_room_task
    ADD COLUMN IF NOT EXISTS metadata JSONB NOT NULL DEFAULT '{}'::jsonb;
