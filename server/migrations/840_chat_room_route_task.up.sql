-- DAWE-78: hidden leader routing decision task for unmentioned room messages.
ALTER TABLE chat_room_task
    DROP CONSTRAINT IF EXISTS chat_room_task_kind_check,
    ADD CONSTRAINT chat_room_task_kind_check
    CHECK (kind IN ('root', 'assignment', 'reply', 'summary', 'reassign', 'memory_review', 'room_summary', 'route')) NOT VALID;
