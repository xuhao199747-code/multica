-- DAWE-84: group chat memory layering + persistent memory-review cursor.
-- essential = always injected into member replies; searchable = injected only
-- when deterministically relevant to the current topic.
ALTER TABLE chat_room_memory
    ADD COLUMN IF NOT EXISTS layer TEXT NOT NULL DEFAULT 'essential'
    CHECK (layer IN ('essential', 'searchable'));

ALTER TABLE chat_room
    ADD COLUMN IF NOT EXISTS memory_reviewed_through BIGINT NOT NULL DEFAULT 0;

-- Existing rooms start at their current sequence so deployment does not burst
-- a memory-review model call for every quiet room. The next new message in a
-- room will trigger a review that still sees the recent history window.
UPDATE chat_room SET memory_reviewed_through = next_sequence;

-- Backfill historical rows with the same deterministic rule used at runtime:
-- manual/protected memories are always essential and count toward the budget;
-- automatic memories fill the remaining serialized byte budget newest-first,
-- and anything beyond 8000 bytes becomes searchable.
WITH manual_budget AS (
    SELECT room_id, COALESCE(SUM(octet_length('- ' || text || E'\n')), 0)::BIGINT AS used
    FROM chat_room_memory
    WHERE origin = 'manual' OR protected
    GROUP BY room_id
), ranked AS (
    SELECT m.id,
           COALESCE(mb.used, 0) +
           SUM(octet_length('- ' || m.text || E'\n')) OVER (
               PARTITION BY m.room_id
               ORDER BY m.updated_at DESC, m.created_at DESC, m.id DESC
               ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
           ) AS used
    FROM chat_room_memory m
    LEFT JOIN manual_budget mb ON mb.room_id = m.room_id
    WHERE m.origin = 'automatic' AND NOT m.protected
)
UPDATE chat_room_memory m
SET layer = CASE WHEN r.used <= 8000 THEN 'essential' ELSE 'searchable' END
FROM ranked r
WHERE m.id = r.id;
