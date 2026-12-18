-- Platform-level duty agent identity. Membership in this table marks a user
-- agent as the hidden group-chat duty agent for its runtime. Relationships are
-- enforced in application code (no foreign keys or cascades here).
CREATE TABLE IF NOT EXISTS agent_duty_binding (
    agent_id UUID PRIMARY KEY,
    workspace_id UUID NOT NULL,
    runtime_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Backfill the existing workspace setting (chat_room_duty_agent_id) so the
-- currently configured duty agent (群聊值班员) is marked without manual action.
WITH configured AS (
    SELECT w.id AS workspace_id, w.settings->>'chat_room_duty_agent_id' AS agent_id
    FROM workspace w
    WHERE COALESCE(w.settings->>'chat_room_duty_agent_id', '') ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
)
INSERT INTO agent_duty_binding (agent_id, workspace_id, runtime_id)
SELECT DISTINCT ON (a.runtime_id)
       a.id, a.workspace_id, a.runtime_id
FROM configured c
JOIN agent a ON a.id = c.agent_id::uuid
WHERE a.workspace_id = c.workspace_id
  AND a.kind = 'user'
  AND a.archived_at IS NULL
  AND a.runtime_id IS NOT NULL
ORDER BY a.runtime_id, a.created_at, a.id
ON CONFLICT (agent_id) DO NOTHING;
