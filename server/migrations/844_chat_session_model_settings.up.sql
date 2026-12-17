-- Per-conversation model/reasoning overrides chosen from the chat composer.
-- NULL means "inherit the bound agent's setting"; a non-NULL thinking_level
-- (including the empty string = follow the CLI's own config) is an explicit
-- per-chat override.
ALTER TABLE chat_session
  ADD COLUMN IF NOT EXISTS model TEXT,
  ADD COLUMN IF NOT EXISTS thinking_level TEXT;
