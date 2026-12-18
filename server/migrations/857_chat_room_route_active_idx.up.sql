CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_task_route_active
    ON chat_room_task (room_id)
    WHERE kind = 'route' AND state IN ('queued', 'running');
