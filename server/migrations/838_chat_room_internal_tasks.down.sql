DELETE FROM chat_room_task WHERE kind IN ('memory_review', 'room_summary');

ALTER TABLE chat_room_task DROP COLUMN IF EXISTS metadata;

ALTER TABLE chat_room_task
    DROP CONSTRAINT IF EXISTS chat_room_task_kind_check,
    ADD CONSTRAINT chat_room_task_kind_check
    CHECK (kind IN ('root', 'assignment', 'reply', 'summary', 'reassign'));
