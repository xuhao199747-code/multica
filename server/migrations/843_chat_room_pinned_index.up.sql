-- Partial index over pinned rooms only, matching idx_chat_session_pinned.
--
-- Single-statement migration: CREATE INDEX CONCURRENTLY cannot run inside a
-- transaction or a multi-command string.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_pinned
    ON chat_room (creator_id, workspace_id, pinned_at DESC)
    WHERE pinned_at IS NOT NULL;
