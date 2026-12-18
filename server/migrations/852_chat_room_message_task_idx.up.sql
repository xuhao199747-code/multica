CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_message_room_task
    ON chat_room_message (room_id, task_id)
    WHERE task_id IS NOT NULL;
