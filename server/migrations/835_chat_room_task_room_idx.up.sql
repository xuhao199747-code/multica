CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_task_room ON chat_room_task (room_id, created_at);
