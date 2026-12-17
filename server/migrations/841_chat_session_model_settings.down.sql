ALTER TABLE chat_session
  DROP COLUMN IF EXISTS thinking_level,
  DROP COLUMN IF EXISTS model;
