-- One unified wakeup per migrated legacy routine.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_chat_wakeup_legacy_routine
    ON chat_wakeup (legacy_routine_id) WHERE legacy_routine_id IS NOT NULL;
