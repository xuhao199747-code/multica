-- DAWE-108: atomic per-message dispatch claims and standby fallback records.
-- Relationships are enforced in application code (no foreign keys/cascades).

CREATE TABLE chat_room_message_claim (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    message_id UUID NOT NULL,
    claim_key TEXT NOT NULL,
    owner_agent_id UUID NOT NULL,
    room_task_id UUID,
    state TEXT NOT NULL DEFAULT 'claimed' CHECK (state IN ('claimed', 'released')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (claim_key)
);

CREATE TABLE chat_room_task_fallback (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    trigger_message_id UUID NOT NULL,
    primary_room_task_id UUID,
    primary_agent_id UUID NOT NULL,
    fallback_agent_id UUID NOT NULL,
    state TEXT NOT NULL DEFAULT 'standby' CHECK (state IN ('standby', 'triggered', 'cancelled')),
    reason TEXT NOT NULL DEFAULT '',
    triggered_room_task_id UUID,
    triggered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (room_id, trigger_message_id, fallback_agent_id)
);
