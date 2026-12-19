-- DAWE-96: move still-waiting one-shot "提醒：" group routines into the
-- unified chat_wakeup table. Historical routines/runs/cards stay untouched.
INSERT INTO chat_wakeup (
    id, workspace_id, chat_session_id, chat_room_id, agent_id, requester_id,
    title, instruction, kind, fire_at, next_eval_at, expires_at,
    scope, target_mode, target_agent_ids, legacy_routine_id
)
SELECT
    gen_random_uuid(),
    r.workspace_id,
    NULL,
    r.room_id,
    room.lead_agent_id,
    room.creator_id,
    COALESCE(NULLIF(trim(regexp_replace(r.name, '^提醒：', '')), ''), NULLIF(trim(regexp_replace(r.instruction, '^提醒：', '')), ''), '提醒'),
    COALESCE(NULLIF(trim(regexp_replace(r.instruction, '^提醒：', '')), ''), r.instruction),
    'at',
    r.next_run_at,
    r.next_run_at,
    r.next_run_at,
    'room',
    CASE WHEN r.target_mode = 'members' THEN 'members' ELSE 'route' END,
    COALESCE(r.target_agent_ids, '[]'::jsonb),
    r.id
FROM chat_room_routine AS r
JOIN chat_room AS room ON room.id = r.room_id
WHERE r.status = 'active'
  AND r.max_runs = 1
  AND r.next_run_at IS NOT NULL
  AND r.name LIKE '提醒：%'
  AND NOT EXISTS (
      SELECT 1 FROM chat_wakeup AS w WHERE w.legacy_routine_id = r.id
  );

UPDATE chat_room_routine AS r
SET status = 'paused',
    next_run_at = NULL,
    updated_at = now()
WHERE EXISTS (
    SELECT 1 FROM chat_wakeup AS w WHERE w.legacy_routine_id = r.id
);
