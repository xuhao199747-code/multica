-- DAWE-92: tightens group-chat long-term memory. Human-owned memories
-- (origin manual or protected) stay always-injected essential; every automatic
-- memory becomes searchable (injected only when relevant) so discussion
-- residue can never pollute every reply.
UPDATE chat_room_memory
SET layer = 'searchable'
WHERE origin = 'automatic' AND NOT protected AND layer <> 'searchable';

UPDATE chat_room_memory
SET layer = 'essential'
WHERE (origin = 'manual' OR protected) AND layer <> 'essential';
