ALTER TABLE chat_room_member
    DROP COLUMN IF EXISTS context_warned_at,
    DROP COLUMN IF EXISTS pending_continue_through,
    DROP COLUMN IF EXISTS session_continued_at,
    DROP COLUMN IF EXISTS previous_session_id;
