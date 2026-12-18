-- Restore the pre-DAWE-92 budget-based layering: manual/protected are essential,
-- automatic memories fill the remaining 8000-byte essential budget newest-first.
UPDATE chat_room_memory
SET layer = 'essential'
WHERE (origin = 'manual' OR protected) AND layer <> 'essential';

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
