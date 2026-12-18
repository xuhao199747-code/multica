CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_duty_binding_runtime
    ON agent_duty_binding (runtime_id);
