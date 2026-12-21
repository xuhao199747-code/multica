-- Serves lane-scoped queued candidate scans (ordinary lane vs reserved room
-- reply lane) without scanning the other lane's backlog.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_lane_claim_candidates
    ON agent_task_queue (runtime_id, lane, priority DESC, created_at ASC, id ASC)
    WHERE status = 'queued';
