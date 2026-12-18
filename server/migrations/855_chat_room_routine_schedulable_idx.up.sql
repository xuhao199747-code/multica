CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_routine_schedulable
    ON chat_room_routine (status, next_run_at)
    WHERE status = 'active' AND next_run_at IS NOT NULL;
