CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_room_task_agent_task ON chat_room_task (agent_task_id) WHERE agent_task_id IS NOT NULL;
