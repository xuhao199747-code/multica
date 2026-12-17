-- Room-scoped lookups for attachments on group-chat messages.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_message_attachment_room
    ON chat_room_message_attachment (room_id);
