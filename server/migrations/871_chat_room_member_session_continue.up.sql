-- DAWE-127: group-chat member session continuation. A member's next reply can
-- rebuild context from the room summary + shared memories + recent messages
-- after its provider session is cleared. previous_session_id keeps the archived
-- pointer for rollback; pending_continue_through tracks a continuation waiting
-- on the duty agent's summary/memory flush; context_warned_at dedupes the
-- context-health hint. No foreign keys (repo rule).
ALTER TABLE chat_room_member
    ADD COLUMN IF NOT EXISTS previous_session_id TEXT,
    ADD COLUMN IF NOT EXISTS session_continued_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS pending_continue_through BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS context_warned_at TIMESTAMPTZ;
