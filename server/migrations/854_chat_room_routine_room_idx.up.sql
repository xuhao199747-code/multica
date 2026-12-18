CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_routine_room
    ON chat_room_routine (room_id, created_at DESC);
