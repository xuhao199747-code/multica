-- DAWE-80: link chat attachments to group-chat messages. Attachments are
-- uploaded unbound and bound when the message is sent; relationships are
-- enforced in application code (no foreign keys / cascades).
CREATE TABLE IF NOT EXISTS chat_room_message_attachment (
    message_id UUID NOT NULL,
    attachment_id UUID NOT NULL,
    room_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (message_id, attachment_id),
    UNIQUE (attachment_id)
);
