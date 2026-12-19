-- Serves a room's wakeup list, its active-count limit and its cleanup.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_wakeup_room
    ON chat_wakeup (chat_room_id, created_at DESC);
