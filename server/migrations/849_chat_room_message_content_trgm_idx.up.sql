CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_message_content_trgm
    ON chat_room_message USING gin (content gin_trgm_ops);
