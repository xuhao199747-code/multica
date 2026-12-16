CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_task_internal_active
    ON chat_room_task (room_id, kind)
    WHERE kind IN ('memory_review', 'room_summary') AND state IN ('queued', 'running');
