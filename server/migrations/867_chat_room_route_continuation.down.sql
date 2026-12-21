ALTER TABLE chat_room
    DROP COLUMN IF EXISTS routing_started_at,
    DROP COLUMN IF EXISTS last_visible_reply_source,
    DROP COLUMN IF EXISTS last_visible_reply_at,
    DROP COLUMN IF EXISTS last_visible_reply_agent_id;
