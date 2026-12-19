-- One room reminder per duty routing task, so retries are idempotent.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_chat_wakeup_room_source
    ON chat_wakeup (source_room_task_id)
    WHERE scope = 'room' AND source_room_task_id IS NOT NULL;
