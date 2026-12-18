CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_duty_binding_workspace
    ON agent_duty_binding (workspace_id);
