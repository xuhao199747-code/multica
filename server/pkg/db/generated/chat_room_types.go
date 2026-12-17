package db

import "github.com/jackc/pgx/v5/pgtype"

type ChatRoom struct {
	ID                    pgtype.UUID        `json:"id"`
	WorkspaceID           pgtype.UUID        `json:"workspace_id"`
	ProjectID             pgtype.UUID        `json:"project_id"`
	SquadID               pgtype.UUID        `json:"squad_id"`
	CreatorID             pgtype.UUID        `json:"creator_id"`
	LeadAgentID           pgtype.UUID        `json:"lead_agent_id"`
	Title                 string             `json:"title"`
	Instructions          string             `json:"instructions"`
	Status                string             `json:"status"`
	NextSequence          int64              `json:"next_sequence"`
	LastReadSequence      int64              `json:"last_read_sequence"`
	MemoryReviewedThrough int64              `json:"memory_reviewed_through"`
	PinnedAt              pgtype.Timestamptz `json:"pinned_at"`
	CreatedAt             pgtype.Timestamptz `json:"created_at"`
	UpdatedAt             pgtype.Timestamptz `json:"updated_at"`
}

type ChatRoomMember struct {
	ID               pgtype.UUID        `json:"id"`
	RoomID           pgtype.UUID        `json:"room_id"`
	AgentID          pgtype.UUID        `json:"agent_id"`
	Role             string             `json:"role"`
	SessionID        pgtype.Text        `json:"session_id"`
	WorkDir          pgtype.Text        `json:"work_dir"`
	RuntimeID        pgtype.UUID        `json:"runtime_id"`
	LastReadSequence int64              `json:"last_read_sequence"`
	JoinedAt         pgtype.Timestamptz `json:"joined_at"`
	UpdatedAt        pgtype.Timestamptz `json:"updated_at"`
}

type ChatRoomMessage struct {
	ID               pgtype.UUID        `json:"id"`
	RoomID           pgtype.UUID        `json:"room_id"`
	Sequence         int64              `json:"sequence"`
	SenderType       string             `json:"sender_type"`
	SenderID         pgtype.UUID        `json:"sender_id"`
	Content          string             `json:"content"`
	ReplyToMessageID pgtype.UUID        `json:"reply_to_message_id"`
	TaskID           pgtype.UUID        `json:"task_id"`
	MessageKind      string             `json:"message_kind"`
	Metadata         []byte             `json:"metadata"`
	CreatedAt        pgtype.Timestamptz `json:"created_at"`
}

type ChatRoomTask struct {
	ID               pgtype.UUID        `json:"id"`
	RoomID           pgtype.UUID        `json:"room_id"`
	RootTaskID       pgtype.UUID        `json:"root_task_id"`
	ParentTaskID     pgtype.UUID        `json:"parent_task_id"`
	OwnerAgentID     pgtype.UUID        `json:"owner_agent_id"`
	AgentTaskID      pgtype.UUID        `json:"agent_task_id"`
	Kind             string             `json:"kind"`
	State            string             `json:"state"`
	Instruction      string             `json:"instruction"`
	ExpectedResult   string             `json:"expected_result"`
	TriggerMessageID pgtype.UUID        `json:"trigger_message_id"`
	ReplyToMessageID pgtype.UUID        `json:"reply_to_message_id"`
	RequestedByType  string             `json:"requested_by_type"`
	RequestedByID    pgtype.UUID        `json:"requested_by_id"`
	AssignmentCount  int32              `json:"assignment_count"`
	ReplyCount       int32              `json:"reply_count"`
	ResultMessageID  pgtype.UUID        `json:"result_message_id"`
	PauseReason      string             `json:"pause_reason"`
	ResultNotified   bool               `json:"result_notified"`
	Metadata         []byte             `json:"metadata"`
	CreatedAt        pgtype.Timestamptz `json:"created_at"`
	UpdatedAt        pgtype.Timestamptz `json:"updated_at"`
	CompletedAt      pgtype.Timestamptz `json:"completed_at"`
}

type ChatRoomMemory struct {
	ID           pgtype.UUID        `json:"id"`
	RoomID       pgtype.UUID        `json:"room_id"`
	Text         string             `json:"text"`
	Origin       string             `json:"origin"`
	Protected    bool               `json:"protected"`
	Layer        string             `json:"layer"`
	SourceTurnID pgtype.UUID        `json:"source_turn_id"`
	Version      int32              `json:"version"`
	CreatedAt    pgtype.Timestamptz `json:"created_at"`
	UpdatedAt    pgtype.Timestamptz `json:"updated_at"`
}

type ChatRoomSummary struct {
	RoomID          pgtype.UUID        `json:"room_id"`
	Content         string             `json:"content"`
	ThroughSequence int64              `json:"through_sequence"`
	Version         int32              `json:"version"`
	UpdatedAt       pgtype.Timestamptz `json:"updated_at"`
}

type ChatRoomApproval struct {
	ID         pgtype.UUID        `json:"id"`
	RoomID     pgtype.UUID        `json:"room_id"`
	TaskID     pgtype.UUID        `json:"task_id"`
	Kind       string             `json:"kind"`
	Status     string             `json:"status"`
	Summary    string             `json:"summary"`
	Payload    []byte             `json:"payload"`
	MessageID  pgtype.UUID        `json:"message_id"`
	CreatedAt  pgtype.Timestamptz `json:"created_at"`
	ResolvedAt pgtype.Timestamptz `json:"resolved_at"`
}
