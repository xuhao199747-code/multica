-- DAWE-100: execution lane separating visible group-chat member replies from
-- the shared ordinary task queue. Every existing row stays on the ordinary
-- lane; no foreign keys or cascades (repo migration rule).
ALTER TABLE agent_task_queue
    ADD COLUMN IF NOT EXISTS lane TEXT NOT NULL DEFAULT 'default';
