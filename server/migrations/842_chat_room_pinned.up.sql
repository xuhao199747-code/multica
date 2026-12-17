-- Mirror chat_session.pinned_at on group chat rooms so rooms share the 1:1
-- list's pin/unpin ordering. NULL = not pinned; the timestamp orders the
-- pinned group (most recently pinned first) and doubles as the boolean flag.
ALTER TABLE chat_room ADD COLUMN IF NOT EXISTS pinned_at TIMESTAMPTZ;
