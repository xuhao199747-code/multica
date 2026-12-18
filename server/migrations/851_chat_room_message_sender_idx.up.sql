CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_message_room_sender
    ON chat_room_message (room_id, sender_type, sender_id);
