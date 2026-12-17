-- Repair pre-existing dirty room read cursors (e.g. last_read_sequence=100
-- while next_sequence=28). A cursor above the allocated sequence makes the
-- list's unread gate never fire, so new agent messages never show unread.
-- Clamp to the room's sequence high-water mark; new messages allocate one
-- past next_sequence and therefore count as unread for an untouched room.
UPDATE chat_room
SET last_read_sequence = LEAST(GREATEST(last_read_sequence, 0), next_sequence)
WHERE last_read_sequence > next_sequence OR last_read_sequence < 0;
