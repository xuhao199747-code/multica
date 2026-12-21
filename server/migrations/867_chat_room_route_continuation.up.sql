-- DAWE-99: no-@ continuation target persisted on the room, plus the transient
-- pending model-routing state used by the assigning indicator instead of a
-- hidden route task. No foreign keys (repo rule).
ALTER TABLE chat_room
    ADD COLUMN IF NOT EXISTS last_visible_reply_agent_id UUID,
    ADD COLUMN IF NOT EXISTS last_visible_reply_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS last_visible_reply_source TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS routing_started_at TIMESTAMPTZ;
