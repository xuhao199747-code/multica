CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_routine_run_routine
    ON chat_room_routine_run (routine_id, planned_at DESC);
