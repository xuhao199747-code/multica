-- Restore still-active migrated reminders to their original group routine, then
-- remove every room-scoped row before 862 drops the room columns.
UPDATE chat_room_routine AS r
SET status = 'active',
    next_run_at = w.fire_at,
    updated_at = now()
FROM chat_wakeup AS w
WHERE w.legacy_routine_id = r.id
  AND w.scope = 'room'
  AND w.status = 'active';

DELETE FROM chat_wakeup WHERE scope = 'room';
