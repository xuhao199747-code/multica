-- Room-scoped reminders roll back with the scope columns. 863's down migration
-- has already restored migrated legacy routines before this runs.
DELETE FROM chat_wakeup WHERE scope = 'room';

ALTER TABLE chat_wakeup ALTER COLUMN chat_session_id SET NOT NULL;

ALTER TABLE chat_wakeup DROP CONSTRAINT IF EXISTS chat_wakeup_scope_room_check;
ALTER TABLE chat_wakeup DROP CONSTRAINT IF EXISTS chat_wakeup_scope_session_check;
ALTER TABLE chat_wakeup DROP CONSTRAINT IF EXISTS chat_wakeup_target_mode_check;
ALTER TABLE chat_wakeup DROP CONSTRAINT IF EXISTS chat_wakeup_scope_check;

ALTER TABLE chat_wakeup
    DROP COLUMN IF EXISTS legacy_routine_id,
    DROP COLUMN IF EXISTS source_room_message_id,
    DROP COLUMN IF EXISTS source_room_task_id,
    DROP COLUMN IF EXISTS last_delivery_error,
    DROP COLUMN IF EXISTS next_retry_at,
    DROP COLUMN IF EXISTS delivery_attempts,
    DROP COLUMN IF EXISTS target_agent_ids,
    DROP COLUMN IF EXISTS target_mode,
    DROP COLUMN IF EXISTS chat_room_id,
    DROP COLUMN IF EXISTS scope;
