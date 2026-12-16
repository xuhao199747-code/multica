CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_message_room_seq ON chat_room_message (room_id, sequence);
