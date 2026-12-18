CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_message_room_created_at
    ON chat_room_message (room_id, created_at DESC);
