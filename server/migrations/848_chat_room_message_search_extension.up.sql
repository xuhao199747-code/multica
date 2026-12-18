-- DAWE-85: group chat history search. pg_trgm powers CJK-friendly substring
-- search over chat_room_message.content (ILIKE / similarity). Already installed
-- by migration 137 on current deployments; IF NOT EXISTS keeps fresh databases
-- and self-hosted installs safe.
CREATE EXTENSION IF NOT EXISTS pg_trgm;
