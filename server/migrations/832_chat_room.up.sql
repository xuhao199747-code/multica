-- Group chat rooms bound to a squad. Relationships are enforced in application
-- code (see the migration lint rule); no foreign keys or cascades here.

CREATE TABLE chat_room (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    project_id UUID,
    squad_id UUID,
    creator_id UUID NOT NULL,
    lead_agent_id UUID NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    instructions TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    next_sequence BIGINT NOT NULL DEFAULT 0,
    last_read_sequence BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One row per (room, agent) carrying that member's private room execution
-- context: resume pointer and read cursor are independent from its 1:1 chats.
CREATE TABLE chat_room_member (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('leader', 'member')),
    session_id TEXT,
    work_dir TEXT,
    runtime_id UUID,
    last_read_sequence BIGINT NOT NULL DEFAULT 0,
    joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (room_id, agent_id)
);

CREATE TABLE chat_room_message (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    sequence BIGINT NOT NULL,
    sender_type TEXT NOT NULL CHECK (sender_type IN ('member', 'agent', 'system')),
    sender_id UUID,
    content TEXT NOT NULL DEFAULT '',
    reply_to_message_id UUID,
    task_id UUID,
    message_kind TEXT NOT NULL DEFAULT 'message',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (room_id, sequence)
);

CREATE TABLE chat_room_task (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    root_task_id UUID NOT NULL,
    parent_task_id UUID,
    owner_agent_id UUID NOT NULL,
    agent_task_id UUID,
    kind TEXT NOT NULL DEFAULT 'assignment' CHECK (kind IN ('root', 'assignment', 'reply', 'summary', 'reassign')),
    state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'completed', 'failed', 'cancelled', 'paused')),
    instruction TEXT NOT NULL DEFAULT '',
    expected_result TEXT NOT NULL DEFAULT '',
    trigger_message_id UUID,
    reply_to_message_id UUID,
    requested_by_type TEXT NOT NULL DEFAULT 'member' CHECK (requested_by_type IN ('member', 'agent', 'system')),
    requested_by_id UUID,
    assignment_count INT NOT NULL DEFAULT 0,
    reply_count INT NOT NULL DEFAULT 0,
    result_message_id UUID,
    pause_reason TEXT NOT NULL DEFAULT '',
    result_notified BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ
);

CREATE TABLE chat_room_memory (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    text TEXT NOT NULL,
    origin TEXT NOT NULL DEFAULT 'automatic' CHECK (origin IN ('manual', 'automatic')),
    protected BOOLEAN NOT NULL DEFAULT FALSE,
    source_turn_id UUID,
    version INT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE chat_room_summary (
    room_id UUID PRIMARY KEY,
    content TEXT NOT NULL DEFAULT '',
    through_sequence BIGINT NOT NULL DEFAULT 0,
    version INT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE chat_room_approval (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL,
    task_id UUID,
    kind TEXT NOT NULL CHECK (kind IN ('assign', 'reply', 'remember', 'reassign')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    summary TEXT NOT NULL DEFAULT '',
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    message_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ
);
