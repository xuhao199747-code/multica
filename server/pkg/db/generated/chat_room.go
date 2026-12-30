package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Hand-written data access for group chat rooms. New tables were added without
// running sqlc (no network in this environment); the queries live here in the
// db package so both handlers and services can use them through *Queries and
// *Queries.WithTx.

const chatRoomColumns = `
	id, workspace_id, project_id, squad_id, creator_id, lead_agent_id,
	title, instructions, status, next_sequence, last_read_sequence, memory_reviewed_through, pinned_at,
	last_visible_reply_agent_id, last_visible_reply_at, last_visible_reply_source, routing_started_at,
	created_at, updated_at`

// chatRoomVisibleMessageFilter hides legacy system route hints ("这题交给 XX")
// at every human/agent-facing message surface. New routing writes this state
// into internal task metadata instead of creating messages; old rows stay in
// the database for audit but are never shown or searched.
const chatRoomVisibleMessageFilter = `NOT (sender_type = 'system' AND message_kind = 'system' AND COALESCE(metadata->>'kind', '') = 'route')`

func scanChatRoom(row pgx.Row) (ChatRoom, error) {
	var r ChatRoom
	err := row.Scan(
		&r.ID, &r.WorkspaceID, &r.ProjectID, &r.SquadID, &r.CreatorID, &r.LeadAgentID,
		&r.Title, &r.Instructions, &r.Status, &r.NextSequence, &r.LastReadSequence, &r.MemoryReviewedThrough, &r.PinnedAt,
		&r.LastVisibleReplyAgentID, &r.LastVisibleReplyAt, &r.LastVisibleReplySource, &r.RoutingStartedAt,
		&r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}

type CreateChatRoomParams struct {
	ID           pgtype.UUID
	WorkspaceID  pgtype.UUID
	ProjectID    pgtype.UUID
	SquadID      pgtype.UUID
	CreatorID    pgtype.UUID
	LeadAgentID  pgtype.UUID
	Title        string
	Instructions string
}

func (q *Queries) CreateChatRoom(ctx context.Context, arg CreateChatRoomParams) (ChatRoom, error) {
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room (id, workspace_id, project_id, squad_id, creator_id, lead_agent_id, title, instructions)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+chatRoomColumns,
		arg.ID, arg.WorkspaceID, arg.ProjectID, arg.SquadID, arg.CreatorID, arg.LeadAgentID, arg.Title, arg.Instructions)
	return scanChatRoom(row)
}

func (q *Queries) GetChatRoom(ctx context.Context, id pgtype.UUID) (ChatRoom, error) {
	return scanChatRoom(q.db.QueryRow(ctx, `SELECT `+chatRoomColumns+` FROM chat_room WHERE id = $1`, id))
}

func (q *Queries) GetChatRoomInWorkspace(ctx context.Context, id, workspaceID pgtype.UUID) (ChatRoom, error) {
	return scanChatRoom(q.db.QueryRow(ctx, `SELECT `+chatRoomColumns+` FROM chat_room WHERE id = $1 AND workspace_id = $2`, id, workspaceID))
}

type ChatRoomListRow struct {
	ChatRoom
	LastMessageContent    string
	LastMessageSenderType string
	LastMessageSenderID   pgtype.UUID
	LastMessageAt         pgtype.Timestamptz
	MemberCount           int32
	PendingApprovalCount  int32
	ActiveTaskCount       int32
}

func (q *Queries) ListChatRoomsByCreator(ctx context.Context, workspaceID, creatorID pgtype.UUID) ([]ChatRoomListRow, error) {
	rows, err := q.db.Query(ctx, `
		SELECT chat_room.id, chat_room.workspace_id, chat_room.project_id, chat_room.squad_id,
		       chat_room.creator_id, chat_room.lead_agent_id, chat_room.title, chat_room.instructions,
		       chat_room.status, chat_room.next_sequence, chat_room.last_read_sequence, chat_room.memory_reviewed_through, chat_room.pinned_at,
		       chat_room.last_visible_reply_agent_id, chat_room.last_visible_reply_at, chat_room.last_visible_reply_source, chat_room.routing_started_at,
		       chat_room.created_at, chat_room.updated_at,
		       COALESCE(lm.content, ''),
		       COALESCE(lm.sender_type, ''),
		       lm.sender_id,
		       lm.created_at,
		       (SELECT count(*)::int FROM chat_room_member m WHERE m.room_id = chat_room.id),
		       (SELECT count(*)::int FROM chat_room_approval a WHERE a.room_id = chat_room.id AND a.status = 'pending'),
		       (SELECT count(*)::int FROM chat_room_task rt JOIN agent_task_queue t ON t.id = rt.agent_task_id
		          WHERE rt.room_id = chat_room.id AND rt.kind NOT IN ('memory_review', 'room_summary', 'route')
		            AND t.status IN ('queued','dispatched','running'))
		FROM chat_room
		LEFT JOIN LATERAL (
			SELECT content, sender_type, sender_id, created_at
			FROM chat_room_message m
			WHERE m.room_id = chat_room.id AND `+chatRoomVisibleMessageFilter+`
			ORDER BY m.sequence DESC
			LIMIT 1
		) lm ON true
		WHERE chat_room.workspace_id = $1 AND chat_room.creator_id = $2
		ORDER BY (chat_room.pinned_at IS NOT NULL) DESC, chat_room.pinned_at DESC,
		         COALESCE(lm.created_at, chat_room.updated_at) DESC, chat_room.id DESC
	`, workspaceID, creatorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomListRow
	for rows.Next() {
		var r ChatRoomListRow
		if err := rows.Scan(
			&r.ID, &r.WorkspaceID, &r.ProjectID, &r.SquadID, &r.CreatorID, &r.LeadAgentID,
			&r.Title, &r.Instructions, &r.Status, &r.NextSequence, &r.LastReadSequence, &r.MemoryReviewedThrough, &r.PinnedAt,
			&r.LastVisibleReplyAgentID, &r.LastVisibleReplyAt, &r.LastVisibleReplySource, &r.RoutingStartedAt,
			&r.CreatedAt, &r.UpdatedAt,
			&r.LastMessageContent, &r.LastMessageSenderType, &r.LastMessageSenderID, &r.LastMessageAt,
			&r.MemberCount, &r.PendingApprovalCount, &r.ActiveTaskCount,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type UpdateChatRoomParams struct {
	ID           pgtype.UUID
	WorkspaceID  pgtype.UUID
	Title        string
	Instructions string
	ProjectID    pgtype.UUID
}

func (q *Queries) UpdateChatRoom(ctx context.Context, arg UpdateChatRoomParams) (ChatRoom, error) {
	return scanChatRoom(q.db.QueryRow(ctx, `
		UPDATE chat_room
		SET title = $3, instructions = $4, project_id = $5, updated_at = now()
		WHERE id = $1 AND workspace_id = $2
		RETURNING `+chatRoomColumns,
		arg.ID, arg.WorkspaceID, arg.Title, arg.Instructions, arg.ProjectID))
}

func (q *Queries) TouchChatRoom(ctx context.Context, id pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `UPDATE chat_room SET updated_at = now() WHERE id = $1`, id)
	return err
}

// MarkChatRoomRead advances the room's read cursor without ever letting it
// exceed the allocated sequence high-water mark (next_sequence). Clamping both
// the incoming sequence and the stored cursor repairs dirty cursors on the
// next write instead of preserving last_read_sequence > next_sequence.
func (q *Queries) MarkChatRoomRead(ctx context.Context, id pgtype.UUID, sequence int64) (int64, error) {
	var lastRead int64
	err := q.db.QueryRow(ctx, `
		UPDATE chat_room
		SET last_read_sequence = GREATEST(0, LEAST(GREATEST(last_read_sequence, $2), next_sequence))
		WHERE id = $1
		RETURNING last_read_sequence`, id, sequence).Scan(&lastRead)
	return lastRead, err
}

// CountChatRoomUnreadMessages counts agent/system messages after the given
// read cursor. Human-sent messages never count as unread for their author.
func (q *Queries) CountChatRoomUnreadMessages(ctx context.Context, roomID pgtype.UUID, afterSequence int64) (int, error) {
	var n int
	err := q.db.QueryRow(ctx, `
		SELECT count(*)::int FROM chat_room_message
		WHERE room_id = $1 AND sequence > $2 AND sender_type <> 'member' AND `+chatRoomVisibleMessageFilter, roomID, afterSequence).Scan(&n)
	return n, err
}

// SetChatRoomPinned pins or unpins a room for its creator. Like the chat
// session counterpart it deliberately does not touch updated_at, and pinning
// an already-pinned room keeps the original pinned_at ordering.
func (q *Queries) SetChatRoomPinned(ctx context.Context, id, workspaceID pgtype.UUID, pinned bool) (ChatRoom, error) {
	return scanChatRoom(q.db.QueryRow(ctx, `
		UPDATE chat_room
		SET pinned_at = CASE WHEN $3::bool THEN COALESCE(pinned_at, now()) ELSE NULL END
		WHERE id = $1 AND workspace_id = $2
		RETURNING `+chatRoomColumns, id, workspaceID, pinned))
}

// SetChatRoomArchived flips a room between active and archived. Bumps
// updated_at so an unarchived room re-sorts by activity on the active list.
func (q *Queries) SetChatRoomArchived(ctx context.Context, id, workspaceID pgtype.UUID, archived bool) (ChatRoom, error) {
	return scanChatRoom(q.db.QueryRow(ctx, `
		UPDATE chat_room
		SET status = CASE WHEN $3::bool THEN 'archived' ELSE 'active' END,
		    updated_at = now()
		WHERE id = $1 AND workspace_id = $2
		RETURNING `+chatRoomColumns, id, workspaceID, archived))
}

func (q *Queries) NextChatRoomSequence(ctx context.Context, roomID pgtype.UUID) (int64, error) {
	var seq int64
	// Clamp any dirty read cursor to the old high-water mark while allocating
	// the next sequence, so a new message is never swallowed by a stale
	// cursor > next_sequence (expression reads pre-UPDATE next_sequence).
	err := q.db.QueryRow(ctx, `
		UPDATE chat_room
		SET next_sequence = next_sequence + 1,
		    last_read_sequence = LEAST(GREATEST(last_read_sequence, 0), next_sequence),
		    updated_at = now()
		WHERE id = $1 RETURNING next_sequence`, roomID).Scan(&seq)
	return seq, err
}

func (q *Queries) DeleteChatRoom(ctx context.Context, id, workspaceID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room WHERE id = $1 AND workspace_id = $2`, id, workspaceID)
	return err
}

func (q *Queries) DeleteChatRoomRows(ctx context.Context, roomID pgtype.UUID, tables ...string) error {
	allowed := map[string]bool{
		"chat_room_member": true, "chat_room_message": true, "chat_room_task": true,
		"chat_room_memory": true, "chat_room_summary": true, "chat_room_approval": true,
		"chat_room_routine": true, "chat_room_routine_run": true,
		"chat_room_message_claim": true, "chat_room_task_fallback": true,
	}
	for _, table := range tables {
		if !allowed[table] {
			return fmt.Errorf("chat room cleanup: unexpected table %q", table)
		}
		if _, err := q.db.Exec(ctx, `DELETE FROM `+table+` WHERE room_id = $1`, roomID); err != nil {
			return err
		}
	}
	return nil
}

// ---- Members ----

const chatRoomMemberColumns = `
	id, room_id, agent_id, role, session_id, work_dir, runtime_id,
	last_read_sequence, previous_session_id, session_continued_at,
	pending_continue_through, context_warned_at, joined_at, updated_at`

func scanChatRoomMember(row pgx.Row) (ChatRoomMember, error) {
	var m ChatRoomMember
	err := row.Scan(
		&m.ID, &m.RoomID, &m.AgentID, &m.Role, &m.SessionID, &m.WorkDir, &m.RuntimeID,
		&m.LastReadSequence, &m.PreviousSessionID, &m.SessionContinuedAt,
		&m.PendingContinueThrough, &m.ContextWarnedAt, &m.JoinedAt, &m.UpdatedAt,
	)
	return m, err
}

func (q *Queries) AddChatRoomMember(ctx context.Context, id, roomID, agentID pgtype.UUID, role string) (ChatRoomMember, error) {
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_member (id, room_id, agent_id, role)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (room_id, agent_id) DO UPDATE SET role = EXCLUDED.role, updated_at = now()
		RETURNING `+chatRoomMemberColumns, id, roomID, agentID, role)
	return scanChatRoomMember(row)
}

func (q *Queries) GetChatRoomMember(ctx context.Context, roomID, agentID pgtype.UUID) (ChatRoomMember, error) {
	return scanChatRoomMember(q.db.QueryRow(ctx,
		`SELECT `+chatRoomMemberColumns+` FROM chat_room_member WHERE room_id = $1 AND agent_id = $2`, roomID, agentID))
}

func (q *Queries) ListChatRoomMembers(ctx context.Context, roomID pgtype.UUID) ([]ChatRoomMember, error) {
	rows, err := q.db.Query(ctx,
		`SELECT `+chatRoomMemberColumns+` FROM chat_room_member WHERE room_id = $1 ORDER BY (role = 'leader') DESC, joined_at ASC`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomMember
	for rows.Next() {
		m, err := scanChatRoomMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (q *Queries) RemoveChatRoomMember(ctx context.Context, roomID, agentID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room_member WHERE room_id = $1 AND agent_id = $2`, roomID, agentID)
	return err
}

func (q *Queries) UpdateChatRoomMemberSession(ctx context.Context, roomID, agentID pgtype.UUID, sessionID, workDir pgtype.Text, runtimeID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_member
		SET session_id = COALESCE($3, session_id),
		    work_dir = COALESCE($4, work_dir),
		    runtime_id = COALESCE($5, runtime_id),
		    updated_at = now()
		WHERE room_id = $1 AND agent_id = $2`, roomID, agentID, sessionID, workDir, runtimeID)
	return err
}

func (q *Queries) UpdateChatRoomMemberCursor(ctx context.Context, roomID, agentID pgtype.UUID, sequence int64) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_member SET last_read_sequence = GREATEST(last_read_sequence, $3), updated_at = now()
		WHERE room_id = $1 AND agent_id = $2`, roomID, agentID, sequence)
	return err
}

// ContinueChatRoomMemberSession archives the member's current provider session
// pointer into previous_session_id, clears session_id and resets the room read
// cursor so the next turn rebuilds context from the rolling summary + shared
// memories + recent messages. It also clears any pending continuation marker
// and the context-warning dedupe state.
func (q *Queries) ContinueChatRoomMemberSession(ctx context.Context, roomID, agentID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_member
		SET previous_session_id = COALESCE(session_id, previous_session_id),
		    session_id = NULL,
		    last_read_sequence = 0,
		    pending_continue_through = 0,
		    context_warned_at = NULL,
		    session_continued_at = now(),
		    updated_at = now()
		WHERE room_id = $1 AND agent_id = $2`, roomID, agentID)
	return err
}

// SetChatRoomMemberPendingContinue records the sequence a member's session
// continuation is waiting on before the duty agent's summary/memory flush
// catches up. A through of 0 clears the marker.
func (q *Queries) SetChatRoomMemberPendingContinue(ctx context.Context, roomID, agentID pgtype.UUID, through int64) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_member
		SET pending_continue_through = $3, updated_at = now()
		WHERE room_id = $1 AND agent_id = $2`, roomID, agentID, through)
	return err
}

// MarkChatRoomMemberContextWarned flips context_warned_at once per session and
// reports whether this call was the first (rows affected > 0), deduping the
// context-health hint posted to the room.
func (q *Queries) MarkChatRoomMemberContextWarned(ctx context.Context, roomID, agentID pgtype.UUID) (bool, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_member
		SET context_warned_at = now(), updated_at = now()
		WHERE room_id = $1 AND agent_id = $2 AND context_warned_at IS NULL`, roomID, agentID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ---- Messages ----

const chatRoomMessageColumns = `
	id, room_id, sequence, sender_type, sender_id, content, reply_to_message_id,
	task_id, message_kind, metadata, created_at`

func scanChatRoomMessage(row pgx.Row) (ChatRoomMessage, error) {
	var m ChatRoomMessage
	err := row.Scan(
		&m.ID, &m.RoomID, &m.Sequence, &m.SenderType, &m.SenderID, &m.Content,
		&m.ReplyToMessageID, &m.TaskID, &m.MessageKind, &m.Metadata, &m.CreatedAt,
	)
	return m, err
}

type CreateChatRoomMessageParams struct {
	ID               pgtype.UUID
	RoomID           pgtype.UUID
	Sequence         int64
	SenderType       string
	SenderID         pgtype.UUID
	Content          string
	ReplyToMessageID pgtype.UUID
	TaskID           pgtype.UUID
	MessageKind      string
	Metadata         []byte
}

func (q *Queries) CreateChatRoomMessage(ctx context.Context, arg CreateChatRoomMessageParams) (ChatRoomMessage, error) {
	kind := arg.MessageKind
	if kind == "" {
		kind = "message"
	}
	meta := arg.Metadata
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_message (id, room_id, sequence, sender_type, sender_id, content,
			reply_to_message_id, task_id, message_kind, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING `+chatRoomMessageColumns,
		arg.ID, arg.RoomID, arg.Sequence, arg.SenderType, arg.SenderID, arg.Content,
		arg.ReplyToMessageID, arg.TaskID, kind, meta)
	return scanChatRoomMessage(row)
}

func (q *Queries) GetChatRoomMessage(ctx context.Context, id pgtype.UUID) (ChatRoomMessage, error) {
	return scanChatRoomMessage(q.db.QueryRow(ctx, `SELECT `+chatRoomMessageColumns+` FROM chat_room_message WHERE id = $1`, id))
}

// CountChatRoomAgentMessages reports whether the room has any agent replies.
// Used to detect the room opening / first greeting so every member can say hi
// once without turning normal task messages into broadcasts.
func (q *Queries) CountChatRoomAgentMessages(ctx context.Context, roomID pgtype.UUID) (int64, error) {
	var n int64
	err := q.db.QueryRow(ctx, `
		SELECT count(*) FROM chat_room_message
		WHERE room_id = $1 AND sender_type = 'agent'`, roomID).Scan(&n)
	return n, err
}

func (q *Queries) ListChatRoomMessagesAfter(ctx context.Context, roomID pgtype.UUID, afterSequence int64, limit int) ([]ChatRoomMessage, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomMessageColumns+` FROM chat_room_message
		WHERE room_id = $1 AND sequence > $2 AND `+chatRoomVisibleMessageFilter+`
		ORDER BY sequence ASC LIMIT $3`, roomID, afterSequence, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomMessages(rows)
}

// ListVisibleChatRoomMessagesAfter returns non-system messages after a cursor
// in ascending sequence order. It backs the bounded memory-review window.
func (q *Queries) ListVisibleChatRoomMessagesAfter(ctx context.Context, roomID pgtype.UUID, afterSequence int64, limit int) ([]ChatRoomMessage, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomMessageColumns+` FROM chat_room_message
		WHERE room_id = $1 AND sequence > $2 AND sender_type <> 'system' AND `+chatRoomVisibleMessageFilter+`
		ORDER BY sequence ASC LIMIT $3`, roomID, afterSequence, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomMessages(rows)
}

func (q *Queries) ListChatRoomMessagesRecent(ctx context.Context, roomID pgtype.UUID, limit int) ([]ChatRoomMessage, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomMessageColumns+` FROM (
			SELECT `+chatRoomMessageColumns+` FROM chat_room_message
			WHERE room_id = $1 AND `+chatRoomVisibleMessageFilter+` ORDER BY sequence DESC LIMIT $2
		) recent ORDER BY sequence ASC`, roomID, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomMessages(rows)
}

func (q *Queries) ListChatRoomMessagesBefore(ctx context.Context, roomID pgtype.UUID, beforeSequence int64, limit int) ([]ChatRoomMessage, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomMessageColumns+` FROM (
			SELECT `+chatRoomMessageColumns+` FROM chat_room_message
			WHERE room_id = $1 AND sequence < $2 AND `+chatRoomVisibleMessageFilter+` ORDER BY sequence DESC LIMIT $3
		) older ORDER BY sequence ASC`, roomID, beforeSequence, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomMessages(rows)
}

func scanChatRoomMessages(rows pgx.Rows) ([]ChatRoomMessage, error) {
	defer rows.Close()
	var out []ChatRoomMessage
	for rows.Next() {
		m, err := scanChatRoomMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- Tasks ----

const chatRoomTaskColumns = `
	id, room_id, root_task_id, parent_task_id, owner_agent_id, agent_task_id, kind,
	state, instruction, expected_result, trigger_message_id, reply_to_message_id,
	requested_by_type, requested_by_id, assignment_count, reply_count, result_message_id,
	pause_reason, result_notified, metadata, created_at, updated_at, completed_at`

// chatRoomTaskColumnsRT is chatRoomTaskColumns qualified for joins where the
// other table (agent_task_queue) also carries id/created_at/updated_at.
const chatRoomTaskColumnsRT = `
	rt.id, rt.room_id, rt.root_task_id, rt.parent_task_id, rt.owner_agent_id, rt.agent_task_id, rt.kind,
	rt.state, rt.instruction, rt.expected_result, rt.trigger_message_id, rt.reply_to_message_id,
	rt.requested_by_type, rt.requested_by_id, rt.assignment_count, rt.reply_count, rt.result_message_id,
	rt.pause_reason, rt.result_notified, rt.metadata, rt.created_at, rt.updated_at, rt.completed_at`

func scanChatRoomTask(row pgx.Row) (ChatRoomTask, error) {
	var t ChatRoomTask
	err := row.Scan(
		&t.ID, &t.RoomID, &t.RootTaskID, &t.ParentTaskID, &t.OwnerAgentID, &t.AgentTaskID,
		&t.Kind, &t.State, &t.Instruction, &t.ExpectedResult, &t.TriggerMessageID,
		&t.ReplyToMessageID, &t.RequestedByType, &t.RequestedByID, &t.AssignmentCount,
		&t.ReplyCount, &t.ResultMessageID, &t.PauseReason, &t.ResultNotified, &t.Metadata,
		&t.CreatedAt, &t.UpdatedAt, &t.CompletedAt,
	)
	return t, err
}

type CreateChatRoomTaskParams struct {
	ID               pgtype.UUID
	RoomID           pgtype.UUID
	RootTaskID       pgtype.UUID
	ParentTaskID     pgtype.UUID
	OwnerAgentID     pgtype.UUID
	AgentTaskID      pgtype.UUID
	Kind             string
	State            string
	Instruction      string
	ExpectedResult   string
	TriggerMessageID pgtype.UUID
	ReplyToMessageID pgtype.UUID
	RequestedByType  string
	RequestedByID    pgtype.UUID
	Metadata         []byte
}

func (q *Queries) CreateChatRoomTask(ctx context.Context, arg CreateChatRoomTaskParams) (ChatRoomTask, error) {
	if arg.Kind == "" {
		arg.Kind = "assignment"
	}
	if arg.State == "" {
		arg.State = "queued"
	}
	if arg.RequestedByType == "" {
		arg.RequestedByType = "member"
	}
	meta := arg.Metadata
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	rootID := arg.RootTaskID
	if !rootID.Valid {
		rootID = arg.ID
	}
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_task (id, room_id, root_task_id, parent_task_id, owner_agent_id,
			agent_task_id, kind, state, instruction, expected_result, trigger_message_id,
			reply_to_message_id, requested_by_type, requested_by_id, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		RETURNING `+chatRoomTaskColumns,
		arg.ID, arg.RoomID, rootID, arg.ParentTaskID, arg.OwnerAgentID, arg.AgentTaskID,
		arg.Kind, arg.State, arg.Instruction, arg.ExpectedResult, arg.TriggerMessageID,
		arg.ReplyToMessageID, arg.RequestedByType, arg.RequestedByID, meta)
	return scanChatRoomTask(row)
}

// CreateChatRoomInternalTaskIfAbsent inserts a hidden internal room task only
// when no queued/running task of the same kind already exists for the room.
// The partial unique index idx_chat_room_task_internal_active backs this
// ON CONFLICT guard so concurrent triggers cannot enqueue duplicates.
func (q *Queries) CreateChatRoomInternalTaskIfAbsent(ctx context.Context, arg CreateChatRoomTaskParams) (ChatRoomTask, bool, error) {
	if arg.Kind == "" {
		arg.Kind = "memory_review"
	}
	meta := arg.Metadata
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	requestedByType := arg.RequestedByType
	if requestedByType == "" {
		requestedByType = "system"
	}
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_task (id, room_id, root_task_id, parent_task_id, owner_agent_id,
			agent_task_id, kind, state, instruction, expected_result, trigger_message_id,
			reply_to_message_id, requested_by_type, requested_by_id, metadata)
		VALUES ($1,$2,$1,NULL,$3,NULL,$4,'queued',$5,$6,$7,NULL,$8,$9,$10)
		ON CONFLICT DO NOTHING
		RETURNING `+chatRoomTaskColumns,
		arg.ID, arg.RoomID, arg.OwnerAgentID, arg.Kind, arg.Instruction, arg.ExpectedResult,
		arg.TriggerMessageID, requestedByType, arg.RequestedByID, meta)
	t, err := scanChatRoomTask(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoomTask{}, false, nil
	}
	if err != nil {
		return ChatRoomTask{}, false, err
	}
	return t, true, nil
}

func (q *Queries) GetChatRoomTask(ctx context.Context, id pgtype.UUID) (ChatRoomTask, error) {
	return scanChatRoomTask(q.db.QueryRow(ctx, `SELECT `+chatRoomTaskColumns+` FROM chat_room_task WHERE id = $1`, id))
}

func (q *Queries) GetChatRoomTaskByAgentTaskID(ctx context.Context, agentTaskID pgtype.UUID) (ChatRoomTask, error) {
	return scanChatRoomTask(q.db.QueryRow(ctx,
		`SELECT `+chatRoomTaskColumns+` FROM chat_room_task WHERE agent_task_id = $1 ORDER BY created_at DESC LIMIT 1`, agentTaskID))
}

func (q *Queries) ListChatRoomTasks(ctx context.Context, roomID pgtype.UUID, limit int) ([]ChatRoomTask, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumns+` FROM chat_room_task
		WHERE room_id = $1 ORDER BY created_at DESC LIMIT $2`, roomID, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomTasks(rows)
}

// ListVisibleChatRoomTasks excludes hidden internal maintenance tasks from
// human-facing room responses and task lists.
func (q *Queries) ListVisibleChatRoomTasks(ctx context.Context, roomID pgtype.UUID, limit int) ([]ChatRoomTask, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumns+` FROM chat_room_task
		WHERE room_id = $1 AND kind NOT IN ('memory_review', 'room_summary', 'route')
		ORDER BY created_at DESC LIMIT $2`, roomID, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomTasks(rows)
}

// ListDeferrableInternalChatRoomTasks returns hidden maintenance tasks in a
// room that have not actually started yet (the linked agent task is still
// queued/dispatched/waiting_local_directory with started_at NULL). A running
// internal task is never returned: user activity must never kill a maintenance
// run that is already executing.
func (q *Queries) ListDeferrableInternalChatRoomTasks(ctx context.Context, roomID pgtype.UUID) ([]ChatRoomTask, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumnsRT+`
		FROM chat_room_task rt
		JOIN agent_task_queue at ON at.id = rt.agent_task_id
		WHERE rt.room_id = $1
		  AND rt.kind IN ('memory_review', 'room_summary')
		  AND rt.state IN ('queued', 'running')
		  AND at.status IN ('queued', 'dispatched', 'waiting_local_directory')
		  AND at.started_at IS NULL
		ORDER BY rt.created_at ASC, rt.id ASC`, roomID)
	if err != nil {
		return nil, err
	}
	return scanChatRoomTasks(rows)
}

// DeferUnstartedInternalChatRoomTask atomically cancels an unstarted internal
// maintenance task and its backing agent task, marking both as deferred so
// neither failure backoff nor UI notices treat it as a failed run. The
// started_at IS NULL predicate is the CAS: a daemon that already started the
// task wins and the deferral becomes a no-op.
func (q *Queries) DeferUnstartedInternalChatRoomTask(
	ctx context.Context,
	roomTaskID, agentTaskID pgtype.UUID,
	errorMessage string,
	roomMetadata, agentContextPatch []byte,
) (ChatRoomTask, bool, error) {
	if len(roomMetadata) == 0 {
		roomMetadata = []byte("{}")
	}
	if len(agentContextPatch) == 0 {
		agentContextPatch = []byte("{}")
	}
	row := q.db.QueryRow(ctx, `
		WITH cancelled AS (
			UPDATE agent_task_queue
			SET status = 'cancelled',
			    completed_at = now(),
			    prepare_lease_expires_at = NULL,
			    error = $3,
			    failure_reason = NULL,
			    wait_reason = NULL,
			    cancelled_by_type = 'system',
			    cancelled_by_id = NULL,
			    cancelled_by_name = NULL,
			    context = COALESCE(context, '{}'::jsonb) || $5::jsonb
			WHERE id = $2
			  AND status IN ('queued', 'dispatched', 'waiting_local_directory')
			  AND started_at IS NULL
			RETURNING id
		)
		UPDATE chat_room_task rt
		SET state = 'cancelled',
		    completed_at = now(),
		    updated_at = now(),
		    metadata = COALESCE(rt.metadata, '{}'::jsonb) || $4::jsonb
		FROM cancelled c
		WHERE rt.id = $1
		  AND rt.agent_task_id = c.id
		  AND rt.kind IN ('memory_review', 'room_summary')
		  AND rt.state IN ('queued', 'running')
		RETURNING `+chatRoomTaskColumnsRT,
		roomTaskID, agentTaskID, errorMessage, roomMetadata, agentContextPatch)
	t, err := scanChatRoomTask(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoomTask{}, false, nil
	}
	if err != nil {
		return ChatRoomTask{}, false, err
	}
	return t, true, nil
}

// ListStaleUnstartedInternalChatRoomTasks returns hidden maintenance tasks
// whose backing agent task has never started and whose queue age exceeds the
// short internal queue timeout. The sweeper defers these silently so they
// release serialization/capacity instead of occupying the queue until the
// long running timeout.
func (q *Queries) ListStaleUnstartedInternalChatRoomTasks(ctx context.Context, olderThan time.Time, limit int) ([]ChatRoomTask, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumnsRT+`
		FROM chat_room_task rt
		JOIN agent_task_queue at ON at.id = rt.agent_task_id
		WHERE rt.kind IN ('memory_review', 'room_summary')
		  AND rt.state IN ('queued', 'running')
		  AND at.status IN ('queued', 'dispatched', 'waiting_local_directory')
		  AND at.started_at IS NULL
		  AND at.created_at < $1
		ORDER BY at.created_at ASC, rt.id ASC
		LIMIT $2`, olderThan, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomTasks(rows)
}

// MergeAgentTaskContext merges diagnostic keys into an agent task's context
// JSONB without touching status or timestamps (e.g. recording that a legacy
// runtime had local_directory stripped from its group-chat claim).
func (q *Queries) MergeAgentTaskContext(ctx context.Context, id pgtype.UUID, patch []byte) error {
	if len(patch) == 0 {
		return nil
	}
	_, err := q.db.Exec(ctx, `
		UPDATE agent_task_queue
		SET context = COALESCE(context, '{}'::jsonb) || $2::jsonb
		WHERE id = $1`, id, patch)
	return err
}

// ListRecentChatRoomInternalTasks returns recent hidden maintenance tasks for
// a room, newest first. Used for debounce/backoff/dedupe state on existing rows.
func (q *Queries) ListRecentChatRoomInternalTasks(ctx context.Context, roomID pgtype.UUID, limit int) ([]ChatRoomTask, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumns+` FROM chat_room_task
		WHERE room_id = $1 AND kind IN ('memory_review', 'room_summary')
		ORDER BY created_at DESC, id DESC LIMIT $2`, roomID, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomTasks(rows)
}

// CancelActiveChatRoomTask transitions a queued/running room task to cancelled.
// It never overwrites a terminal state, so a completion racing a preemption wins.
func (q *Queries) CancelActiveChatRoomTask(ctx context.Context, id pgtype.UUID) (bool, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_task
		SET state = 'cancelled', completed_at = now(), updated_at = now()
		WHERE id = $1 AND state IN ('queued', 'running')`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// CountActiveInternalChatRoomTasks counts queued/running hidden maintenance tasks.
func (q *Queries) CountActiveInternalChatRoomTasks(ctx context.Context, roomID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		SELECT count(*)::int FROM chat_room_task
		WHERE room_id = $1 AND kind IN ('memory_review', 'room_summary')
		  AND state IN ('queued', 'running')`, roomID).Scan(&n)
	return n, err
}

// CountActiveVisibleChatRoomTasks counts active human-facing tasks in a room.
// It checks both the room-task state and the linked agent-task status so a
// stale room state cannot make the room look idle while a runtime is busy.
func (q *Queries) CountActiveVisibleChatRoomTasks(ctx context.Context, roomID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		SELECT count(*)::int FROM chat_room_task rt
		LEFT JOIN agent_task_queue t ON t.id = rt.agent_task_id
		WHERE rt.room_id = $1 AND rt.kind NOT IN ('memory_review', 'room_summary', 'route')
		  AND (
		    rt.state IN ('queued', 'running')
		    OR t.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred')
		  )`, roomID).Scan(&n)
	return n, err
}

// ListActiveChatRoomsForMaintenance returns active rooms for the periodic
// internal-maintenance scheduler, oldest activity first for fairness.
func (q *Queries) ListActiveChatRoomsForMaintenance(ctx context.Context, limit int) ([]ChatRoom, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomColumns+` FROM chat_room
		WHERE status = 'active'
		ORDER BY updated_at ASC, id ASC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoom
	for rows.Next() {
		r, err := scanChatRoom(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetChatRoomLastVisibleActivityAt returns the most recent human-visible
// activity timestamp (room update, room message, or visible task change).
// Internal maintenance work deliberately does not refresh this timestamp, so
// it never extends the quiet window it is trying to detect.
func (q *Queries) GetChatRoomLastVisibleActivityAt(ctx context.Context, roomID pgtype.UUID) (time.Time, error) {
	var last time.Time
	err := q.db.QueryRow(ctx, `
		SELECT GREATEST(
		  COALESCE((SELECT updated_at FROM chat_room WHERE id = $1), '1970-01-01'::timestamptz),
		  COALESCE((SELECT max(created_at) FROM chat_room_message WHERE room_id = $1 AND `+chatRoomVisibleMessageFilter+`), '1970-01-01'::timestamptz),
		  COALESCE((SELECT max(updated_at) FROM chat_room_task
		            WHERE room_id = $1 AND kind NOT IN ('memory_review', 'room_summary', 'route')), '1970-01-01'::timestamptz)
		)`, roomID).Scan(&last)
	return last, err
}

func scanChatRoomTasks(rows pgx.Rows) ([]ChatRoomTask, error) {
	defer rows.Close()
	var out []ChatRoomTask
	for rows.Next() {
		t, err := scanChatRoomTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (q *Queries) SetChatRoomTaskAgentTask(ctx context.Context, id, agentTaskID pgtype.UUID) (ChatRoomTask, error) {
	return scanChatRoomTask(q.db.QueryRow(ctx, `
		UPDATE chat_room_task SET agent_task_id = $2, updated_at = now()
		WHERE id = $1 RETURNING `+chatRoomTaskColumns, id, agentTaskID))
}

func (q *Queries) UpdateChatRoomTaskState(ctx context.Context, id pgtype.UUID, state string, resultMessageID, agentTaskID pgtype.UUID) (ChatRoomTask, error) {
	return scanChatRoomTask(q.db.QueryRow(ctx, `
		UPDATE chat_room_task
		SET state = $2,
		    result_message_id = COALESCE($3, result_message_id),
		    agent_task_id = COALESCE($4, agent_task_id),
		    completed_at = CASE WHEN $2 IN ('completed','failed','cancelled') THEN now() ELSE completed_at END,
		    updated_at = now()
		WHERE id = $1 RETURNING `+chatRoomTaskColumns, id, state, resultMessageID, agentTaskID))
}

// UpdateChatRoomTaskMetadata merges internal diagnostic fields into a task's
// metadata JSONB without changing its state or timestamps.
func (q *Queries) UpdateChatRoomTaskMetadata(ctx context.Context, id pgtype.UUID, metadata []byte) error {
	if len(metadata) == 0 {
		return nil
	}
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_task
		SET metadata = COALESCE(metadata, '{}'::jsonb) || $2::jsonb
		WHERE id = $1`, id, metadata)
	return err
}

// ChatRoomTaskWithActivity is a room task paired with the last real activity
// timestamp observed for its backing agent task.
type ChatRoomTaskWithActivity struct {
	ChatRoomTask
	LastActivityAt time.Time
}

// chatRoomTaskActivitySQL is the single source of truth for "when did this
// room task last show real activity". updated_at is refreshed by state changes
// and by progress/message heartbeats; the correlated fallbacks make deploys
// safe for tasks whose agent already streamed messages before the heartbeat
// writes existed.
const chatRoomTaskActivitySQL = `GREATEST(
		chat_room_task.updated_at,
		COALESCE((SELECT atq.started_at FROM agent_task_queue atq WHERE atq.id = chat_room_task.agent_task_id), chat_room_task.updated_at),
		COALESCE((SELECT max(tm.created_at) FROM task_message tm WHERE tm.task_id = chat_room_task.agent_task_id), chat_room_task.updated_at)
	)`

func scanChatRoomTaskWithActivity(row pgx.Row) (ChatRoomTaskWithActivity, error) {
	var t ChatRoomTaskWithActivity
	err := row.Scan(
		&t.ID, &t.RoomID, &t.RootTaskID, &t.ParentTaskID, &t.OwnerAgentID, &t.AgentTaskID,
		&t.Kind, &t.State, &t.Instruction, &t.ExpectedResult, &t.TriggerMessageID,
		&t.ReplyToMessageID, &t.RequestedByType, &t.RequestedByID, &t.AssignmentCount,
		&t.ReplyCount, &t.ResultMessageID, &t.PauseReason, &t.ResultNotified, &t.Metadata,
		&t.CreatedAt, &t.UpdatedAt, &t.CompletedAt, &t.LastActivityAt,
	)
	return t, err
}

// TouchChatRoomTaskActivity refreshes the activity timestamp for an active
// room task backed by the given agent task. Progress callbacks and streamed
// agent messages call this so a long task that keeps producing output is never
// mistaken for a stuck one, while a truly idle task still ages out.
func (q *Queries) TouchChatRoomTaskActivity(ctx context.Context, agentTaskID pgtype.UUID) error {
	if !agentTaskID.Valid {
		return nil
	}
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_task
		SET updated_at = now()
		WHERE agent_task_id = $1 AND state IN ('queued', 'running')`, agentTaskID)
	return err
}

// ListStaleChatRoomTasks returns active room tasks whose last real activity is
// older than the cutoff for their kind. Hidden maintenance tasks use a much
// shorter cutoff than visible user tasks so a stuck background task cannot
// occupy a runtime for long. Visible tasks may be listed before their final
// cutoff (the warning lead window); callers compare LastActivityAt to decide
// whether to warn or fail them.
func (q *Queries) ListStaleChatRoomTasks(ctx context.Context, internalBefore, routeBefore, visibleBefore time.Time, limit int) ([]ChatRoomTaskWithActivity, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumns+`, `+chatRoomTaskActivitySQL+`
		FROM chat_room_task
		WHERE state IN ('queued', 'running')
		  AND (
		    (kind IN ('memory_review', 'room_summary') AND `+chatRoomTaskActivitySQL+` < $1)
		    OR (kind = 'route' AND created_at < $2)
		    OR (kind NOT IN ('memory_review', 'room_summary', 'route') AND `+chatRoomTaskActivitySQL+` < $3)
		  )
		ORDER BY `+chatRoomTaskActivitySQL+` ASC LIMIT $4`, internalBefore, routeBefore, visibleBefore, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomTaskWithActivity
	for rows.Next() {
		t, err := scanChatRoomTaskWithActivity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FailStaleChatRoomTask atomically moves a room task to failed only when it
// is still active and still stale, so a completion racing the sweeper wins.
func (q *Queries) FailStaleChatRoomTask(ctx context.Context, id pgtype.UUID, staleBefore time.Time) (ChatRoomTask, bool, error) {
	t, err := scanChatRoomTask(q.db.QueryRow(ctx, `
		UPDATE chat_room_task
		SET state = 'failed', completed_at = now(), updated_at = now()
		WHERE id = $1 AND state IN ('queued', 'running')
		  AND ((kind = 'route' AND created_at < $2) OR (kind <> 'route' AND `+chatRoomTaskActivitySQL+` < $2))
		RETURNING `+chatRoomTaskColumns, id, staleBefore))
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoomTask{}, false, nil
	}
	if err != nil {
		return ChatRoomTask{}, false, err
	}
	return t, true, nil
}

func (q *Queries) UpdateChatRoomTaskPaused(ctx context.Context, id pgtype.UUID, reason string) (ChatRoomTask, error) {
	return scanChatRoomTask(q.db.QueryRow(ctx, `
		UPDATE chat_room_task SET state = 'paused', pause_reason = $2, updated_at = now()
		WHERE id = $1 RETURNING `+chatRoomTaskColumns, id, reason))
}

func (q *Queries) IncrementChatRoomTaskAssignments(ctx context.Context, rootTaskID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		UPDATE chat_room_task SET assignment_count = assignment_count + 1, updated_at = now()
		WHERE id = $1 RETURNING assignment_count`, rootTaskID).Scan(&n)
	return n, err
}

// DecrementChatRoomTaskAssignments rolls back a just-incremented assignment
// counter when creating or enqueueing the assignment task failed.
func (q *Queries) DecrementChatRoomTaskAssignments(ctx context.Context, rootTaskID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		UPDATE chat_room_task SET assignment_count = GREATEST(assignment_count - 1, 0), updated_at = now()
		WHERE id = $1 RETURNING assignment_count`, rootTaskID).Scan(&n)
	return n, err
}

func (q *Queries) IncrementChatRoomTaskReplies(ctx context.Context, rootTaskID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		UPDATE chat_room_task SET reply_count = reply_count + 1, updated_at = now()
		WHERE id = $1 RETURNING reply_count`, rootTaskID).Scan(&n)
	return n, err
}

func (q *Queries) CountChatRoomActiveTasks(ctx context.Context, roomID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		SELECT count(*)::int FROM chat_room_task rt
		JOIN agent_task_queue t ON t.id = rt.agent_task_id
		WHERE rt.room_id = $1 AND rt.kind NOT IN ('memory_review', 'room_summary', 'route')
		  AND t.status IN ('queued','dispatched','running')`, roomID).Scan(&n)
	return n, err
}

func (q *Queries) CountChatRoomAgentActiveTasks(ctx context.Context, roomID, agentID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx, `
		SELECT count(*)::int FROM chat_room_task rt
		JOIN agent_task_queue t ON t.id = rt.agent_task_id
		WHERE rt.room_id = $1 AND rt.owner_agent_id = $2
		  AND rt.kind NOT IN ('memory_review', 'room_summary', 'route')
		  AND t.status IN ('queued','dispatched','running')`,
		roomID, agentID).Scan(&n)
	return n, err
}

func (q *Queries) CountPendingChatRoomApprovals(ctx context.Context, roomID pgtype.UUID) (int32, error) {
	var n int32
	err := q.db.QueryRow(ctx,
		`SELECT count(*)::int FROM chat_room_approval WHERE room_id = $1 AND status = 'pending'`, roomID).Scan(&n)
	return n, err
}

// ---- Memories ----

const chatRoomMemoryColumns = `
	id, room_id, text, origin, protected, layer, source_turn_id, version, created_at, updated_at`

func scanChatRoomMemory(row pgx.Row) (ChatRoomMemory, error) {
	var m ChatRoomMemory
	err := row.Scan(&m.ID, &m.RoomID, &m.Text, &m.Origin, &m.Protected, &m.Layer, &m.SourceTurnID,
		&m.Version, &m.CreatedAt, &m.UpdatedAt)
	return m, err
}

func (q *Queries) ListChatRoomMemories(ctx context.Context, roomID pgtype.UUID) ([]ChatRoomMemory, error) {
	rows, err := q.db.Query(ctx,
		`SELECT `+chatRoomMemoryColumns+` FROM chat_room_memory WHERE room_id = $1 ORDER BY created_at ASC, id ASC`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomMemory
	for rows.Next() {
		m, err := scanChatRoomMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

type CreateChatRoomMemoryParams struct {
	ID           pgtype.UUID
	RoomID       pgtype.UUID
	Text         string
	Origin       string
	Protected    bool
	Layer        string
	SourceTurnID pgtype.UUID
}

func (q *Queries) CreateChatRoomMemory(ctx context.Context, arg CreateChatRoomMemoryParams) (ChatRoomMemory, error) {
	if arg.Origin == "" {
		arg.Origin = "automatic"
	}
	if arg.Layer == "" {
		arg.Layer = "essential"
	}
	if arg.Origin == "manual" || arg.Protected {
		arg.Layer = "essential"
	}
	return scanChatRoomMemory(q.db.QueryRow(ctx, `
		INSERT INTO chat_room_memory (id, room_id, text, origin, protected, layer, source_turn_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING `+chatRoomMemoryColumns,
		arg.ID, arg.RoomID, arg.Text, arg.Origin, arg.Protected, arg.Layer, arg.SourceTurnID))
}

func (q *Queries) UpdateChatRoomMemoryManual(ctx context.Context, id, roomID pgtype.UUID, text string) (ChatRoomMemory, error) {
	return scanChatRoomMemory(q.db.QueryRow(ctx, `
		UPDATE chat_room_memory
		SET text = $3, origin = 'manual', protected = true, layer = 'essential', version = version + 1, updated_at = now()
		WHERE id = $1 AND room_id = $2
		RETURNING `+chatRoomMemoryColumns, id, roomID, text))
}

// UpdateChatRoomMemoryAutomatic only touches rows never edited by a human.
func (q *Queries) UpdateChatRoomMemoryAutomatic(ctx context.Context, id, roomID pgtype.UUID, text string) (ChatRoomMemory, error) {
	return scanChatRoomMemory(q.db.QueryRow(ctx, `
		UPDATE chat_room_memory
		SET text = $3, version = version + 1, updated_at = now()
		WHERE id = $1 AND room_id = $2 AND origin = 'automatic' AND NOT protected
		RETURNING `+chatRoomMemoryColumns, id, roomID, text))
}

func (q *Queries) DeleteChatRoomMemory(ctx context.Context, id, roomID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room_memory WHERE id = $1 AND room_id = $2`, id, roomID)
	return err
}

func (q *Queries) DeleteChatRoomMemoryAutomatic(ctx context.Context, id, roomID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room_memory WHERE id = $1 AND room_id = $2 AND origin = 'automatic' AND NOT protected`, id, roomID)
	return err
}

// UpdateChatRoomMemoryLayerAutomatic changes only the layer of an automatic,
// unprotected memory; content, version and updated_at are intentionally left
// untouched so deterministic ordering stays stable.
func (q *Queries) UpdateChatRoomMemoryLayerAutomatic(ctx context.Context, id, roomID pgtype.UUID, layer string) (bool, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_memory SET layer = $3
		WHERE id = $1 AND room_id = $2 AND origin = 'automatic' AND NOT protected AND layer <> $3`,
		id, roomID, layer)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// EnsureChatRoomMemoryManualEssential repairs any manual/protected row that
// is not in the always-on essential layer. Human-owned memories never downgrade.
func (q *Queries) EnsureChatRoomMemoryManualEssential(ctx context.Context, roomID pgtype.UUID) (int64, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_memory SET layer = 'essential'
		WHERE room_id = $1 AND (origin = 'manual' OR protected) AND layer <> 'essential'`, roomID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// UpdateChatRoomMemoryReviewedThrough persists the background memory review
// watermark so a server restart does not re-review all quiet active rooms.
func (q *Queries) UpdateChatRoomMemoryReviewedThrough(ctx context.Context, roomID pgtype.UUID, through int64) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room SET memory_reviewed_through = GREATEST(memory_reviewed_through, $2)
		WHERE id = $1`, roomID, through)
	return err
}

func (q *Queries) ClearChatRoomMemories(ctx context.Context, roomID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room_memory WHERE room_id = $1`, roomID)
	return err
}

// ---- Summary ----

func (q *Queries) GetChatRoomSummary(ctx context.Context, roomID pgtype.UUID) (ChatRoomSummary, error) {
	var s ChatRoomSummary
	err := q.db.QueryRow(ctx,
		`SELECT room_id, content, through_sequence, version, updated_at FROM chat_room_summary WHERE room_id = $1`, roomID).
		Scan(&s.RoomID, &s.Content, &s.ThroughSequence, &s.Version, &s.UpdatedAt)
	return s, err
}

func (q *Queries) UpsertChatRoomSummary(ctx context.Context, roomID pgtype.UUID, content string, throughSequence int64) (ChatRoomSummary, error) {
	var s ChatRoomSummary
	err := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_summary (room_id, content, through_sequence)
		VALUES ($1, $2, $3)
		ON CONFLICT (room_id) DO UPDATE
		SET content = EXCLUDED.content, through_sequence = EXCLUDED.through_sequence,
		    version = chat_room_summary.version + 1, updated_at = now()
		RETURNING room_id, content, through_sequence, version, updated_at`, roomID, content, throughSequence).
		Scan(&s.RoomID, &s.Content, &s.ThroughSequence, &s.Version, &s.UpdatedAt)
	return s, err
}

// ---- Approvals ----

const chatRoomApprovalColumns = `
	id, room_id, task_id, kind, status, summary, payload, message_id, created_at, resolved_at`

func scanChatRoomApproval(row pgx.Row) (ChatRoomApproval, error) {
	var a ChatRoomApproval
	err := row.Scan(&a.ID, &a.RoomID, &a.TaskID, &a.Kind, &a.Status, &a.Summary,
		&a.Payload, &a.MessageID, &a.CreatedAt, &a.ResolvedAt)
	return a, err
}

type CreateChatRoomApprovalParams struct {
	ID      pgtype.UUID
	RoomID  pgtype.UUID
	TaskID  pgtype.UUID
	Kind    string
	Summary string
	Payload []byte
}

func (q *Queries) CreateChatRoomApproval(ctx context.Context, arg CreateChatRoomApprovalParams) (ChatRoomApproval, error) {
	if len(arg.Payload) == 0 {
		arg.Payload = []byte("{}")
	}
	return scanChatRoomApproval(q.db.QueryRow(ctx, `
		INSERT INTO chat_room_approval (id, room_id, task_id, kind, summary, payload)
		VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING `+chatRoomApprovalColumns,
		arg.ID, arg.RoomID, arg.TaskID, arg.Kind, arg.Summary, arg.Payload))
}

func (q *Queries) SetChatRoomApprovalMessage(ctx context.Context, id, messageID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `UPDATE chat_room_approval SET message_id = $2 WHERE id = $1`, id, messageID)
	return err
}

func (q *Queries) GetChatRoomApproval(ctx context.Context, id, roomID pgtype.UUID) (ChatRoomApproval, error) {
	return scanChatRoomApproval(q.db.QueryRow(ctx,
		`SELECT `+chatRoomApprovalColumns+` FROM chat_room_approval WHERE id = $1 AND room_id = $2`, id, roomID))
}

func (q *Queries) ListChatRoomApprovals(ctx context.Context, roomID pgtype.UUID, pendingOnly bool) ([]ChatRoomApproval, error) {
	query := `SELECT ` + chatRoomApprovalColumns + ` FROM chat_room_approval WHERE room_id = $1`
	if pendingOnly {
		query += ` AND status = 'pending'`
	}
	query += ` ORDER BY created_at ASC`
	rows, err := q.db.Query(ctx, query, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomApproval
	for rows.Next() {
		a, err := scanChatRoomApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ResolveChatRoomApprovalsByTask closes any pending approvals attached to a
// room task or its descendant tasks when the task is cancelled/stopped/
// reassigned, so no stale confirmation card remains actionable in the room.
func (q *Queries) ResolveChatRoomApprovalsByTask(ctx context.Context, roomID, taskID pgtype.UUID, status string) error {
	_, err := q.db.Exec(ctx, `
		WITH RECURSIVE subtree AS (
			SELECT id FROM chat_room_task WHERE room_id = $1 AND id = $2
			UNION ALL
			SELECT child.id FROM chat_room_task child
			JOIN subtree ON child.parent_task_id = subtree.id
			WHERE child.room_id = $1
		)
		UPDATE chat_room_approval SET status = $3, resolved_at = now()
		WHERE room_id = $1 AND status = 'pending' AND task_id IN (SELECT id FROM subtree)`,
		roomID, taskID, status)
	return err
}

// CancelPausedChatRoomTasksByTree cancels paused descendant tasks (whose
// approvals were just closed) so they do not linger as "waiting for approval".
func (q *Queries) CancelPausedChatRoomTasksByTree(ctx context.Context, roomID, taskID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		WITH RECURSIVE subtree AS (
			SELECT id FROM chat_room_task WHERE room_id = $1 AND id = $2
			UNION ALL
			SELECT child.id FROM chat_room_task child
			JOIN subtree ON child.parent_task_id = subtree.id
			WHERE child.room_id = $1
		)
		UPDATE chat_room_task
		SET state = 'cancelled', completed_at = COALESCE(completed_at, now()), updated_at = now()
		WHERE room_id = $1 AND state = 'paused' AND id IN (SELECT id FROM subtree)`,
		roomID, taskID)
	return err
}

func (q *Queries) ResolveChatRoomApproval(ctx context.Context, id, roomID pgtype.UUID, status string) (ChatRoomApproval, error) {
	return scanChatRoomApproval(q.db.QueryRow(ctx, `
		UPDATE chat_room_approval SET status = $3, resolved_at = now()
		WHERE id = $1 AND room_id = $2 AND status = 'pending'
		RETURNING `+chatRoomApprovalColumns, id, roomID, status))
}

// ClaimChatRoomTaskNotification atomically marks a completed room task as having
// triggered its post-completion orchestration (lead handoff / notification).
func (q *Queries) ClaimChatRoomTaskNotification(ctx context.Context, id pgtype.UUID) (bool, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_task SET result_notified = true, updated_at = now()
		WHERE id = $1 AND result_notified = false AND state = 'completed'`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SetChatRoomRoutingStartedAt records the transient model-routing wait state
// on the room. It replaces the old hidden route task as the assigning
// indicator source and is cleared on every exit path.
func (q *Queries) SetChatRoomRoutingStartedAt(ctx context.Context, roomID pgtype.UUID, at pgtype.Timestamptz) error {
	_, err := q.db.Exec(ctx, `UPDATE chat_room SET routing_started_at = $2 WHERE id = $1`, roomID, at)
	return err
}

// ClearStaleChatRoomRoutingStartedAt drops the transient routing wait state
// left behind by a crashed server process so the UI indicator cannot linger.
func (q *Queries) ClearStaleChatRoomRoutingStartedAt(ctx context.Context, before time.Time) (int64, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room SET routing_started_at = NULL
		WHERE routing_started_at IS NOT NULL AND routing_started_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ClearChatRoomRoutingStartedAt clears the transient assigning state.
func (q *Queries) ClearChatRoomRoutingStartedAt(ctx context.Context, roomID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `UPDATE chat_room SET routing_started_at = NULL WHERE id = $1`, roomID)
	return err
}

// UpdateChatRoomLastVisibleReply atomically records the latest visible reply
// target for no-@ continuation. A single UPDATE keeps the agent/time/source
// triple consistent across simultaneous completions and restarts.
func (q *Queries) UpdateChatRoomLastVisibleReply(ctx context.Context, roomID, agentID pgtype.UUID, source string, at time.Time) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room
		SET last_visible_reply_agent_id = $2,
		    last_visible_reply_at = $3,
		    last_visible_reply_source = $4
		WHERE id = $1`, roomID, agentID, at, source)
	return err
}

// DutyAgentBinding marks a user agent as the platform-level hidden duty agent.
// A runtime can hold at most one duty agent (enforced by
// idx_agent_duty_binding_runtime); the workspace settings keep pointing at the
// active selection for compatibility with existing installations.
type DutyAgentBinding struct {
	AgentID     pgtype.UUID
	WorkspaceID pgtype.UUID
	RuntimeID   pgtype.UUID
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SetWorkspaceChatRoomDutyAgent updates the workspace's duty-agent settings
// and keeps the platform-level duty identity in sync. Selecting a new agent
// replaces the workspace's previous duty binding so a runtime never keeps two
// duty agents; clearing the selection removes the binding as well.
func (q *Queries) SetWorkspaceChatRoomDutyAgent(ctx context.Context, workspaceID pgtype.UUID, agentID string, enabled bool) error {
	if _, err := q.db.Exec(ctx, `
		UPDATE workspace
		SET settings = jsonb_set(
		        jsonb_set(COALESCE(settings, '{}'::jsonb), '{chat_room_duty_agent_id}', to_jsonb($2::text), true),
		        '{chat_room_duty_agent_enabled}', to_jsonb($3::boolean), true),
		    updated_at = now()
		WHERE id = $1`, workspaceID, agentID, enabled); err != nil {
		return err
	}
	if _, err := q.db.Exec(ctx, `DELETE FROM agent_duty_binding WHERE workspace_id = $1`, workspaceID); err != nil {
		return err
	}
	if agentID == "" {
		return nil
	}
	_, err := q.db.Exec(ctx, `
		INSERT INTO agent_duty_binding (agent_id, workspace_id, runtime_id)
		SELECT a.id, a.workspace_id, a.runtime_id
		FROM agent a
		WHERE a.id = $2::uuid
		  AND a.workspace_id = $1
		  AND a.kind = 'user'
		  AND a.archived_at IS NULL
		  AND a.runtime_id IS NOT NULL
		ON CONFLICT (agent_id) DO UPDATE
		SET workspace_id = EXCLUDED.workspace_id,
		    runtime_id = EXCLUDED.runtime_id,
		    updated_at = now()`, workspaceID, agentID)
	return err
}

func scanDutyAgentBinding(row pgx.Row) (DutyAgentBinding, error) {
	var b DutyAgentBinding
	err := row.Scan(&b.AgentID, &b.WorkspaceID, &b.RuntimeID, &b.CreatedAt, &b.UpdatedAt)
	return b, err
}

func (q *Queries) GetDutyAgentBinding(ctx context.Context, agentID pgtype.UUID) (DutyAgentBinding, error) {
	return scanDutyAgentBinding(q.db.QueryRow(ctx, `
		SELECT agent_id, workspace_id, runtime_id, created_at, updated_at
		FROM agent_duty_binding WHERE agent_id = $1`, agentID))
}

func (q *Queries) ListDutyAgentBindingsByWorkspace(ctx context.Context, workspaceID pgtype.UUID) ([]DutyAgentBinding, error) {
	rows, err := q.db.Query(ctx, `
		SELECT agent_id, workspace_id, runtime_id, created_at, updated_at
		FROM agent_duty_binding WHERE workspace_id = $1 ORDER BY created_at ASC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DutyAgentBinding
	for rows.Next() {
		var b DutyAgentBinding
		if err := rows.Scan(&b.AgentID, &b.WorkspaceID, &b.RuntimeID, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// AgentIsDuty reports whether the agent is currently bound as a duty agent.
func (q *Queries) AgentIsDuty(ctx context.Context, agentID pgtype.UUID) (bool, error) {
	var exists bool
	err := q.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_duty_binding WHERE agent_id = $1)`, agentID).Scan(&exists)
	return exists, err
}

// ListDutyAgentIDsByWorkspace returns the workspace's duty agent ids.
func (q *Queries) ListDutyAgentIDsByWorkspace(ctx context.Context, workspaceID pgtype.UUID) ([]pgtype.UUID, error) {
	rows, err := q.db.Query(ctx, `SELECT agent_id FROM agent_duty_binding WHERE workspace_id = $1`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgtype.UUID
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// DeleteDutyAgentBindingForAgent removes the duty marker for one agent.
func (q *Queries) DeleteDutyAgentBindingForAgent(ctx context.Context, agentID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM agent_duty_binding WHERE agent_id = $1`, agentID)
	return err
}

// GetChatRoomTaskByID is a small helper to distinguish pgx no-rows cleanly.
func IsChatRoomNotFound(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}

// ---- Room message attachments (DAWE-80) ----

const chatRoomAttachmentColumns = `
	id, workspace_id, issue_id, comment_id, uploader_type, uploader_id,
	filename, url, content_type, size_bytes, created_at, chat_session_id,
	chat_message_id, task_id, source_context_id, width, height`

func scanChatRoomAttachment(row pgx.Row) (Attachment, error) {
	var a Attachment
	err := row.Scan(
		&a.ID, &a.WorkspaceID, &a.IssueID, &a.CommentID, &a.UploaderType, &a.UploaderID,
		&a.Filename, &a.Url, &a.ContentType, &a.SizeBytes, &a.CreatedAt, &a.ChatSessionID,
		&a.ChatMessageID, &a.TaskID, &a.SourceContextID, &a.Width, &a.Height,
	)
	return a, err
}

// ListEligibleChatRoomAttachments returns the caller's still-unbound uploads
// that can be attached to a new room message. Refusing anything already owned
// (issue/comment/chat message/task/another room message) prevents adopting
// files across owners or reusing a bound attachment.
func (q *Queries) ListEligibleChatRoomAttachments(ctx context.Context, workspaceID pgtype.UUID, uploaderType string, uploaderID pgtype.UUID, attachmentIDs []pgtype.UUID) ([]Attachment, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomAttachmentColumns+` FROM attachment a
		WHERE a.workspace_id = $1
		  AND a.id = ANY($4::uuid[])
		  AND a.uploader_type = $2
		  AND a.uploader_id = $3
		  AND a.issue_id IS NULL
		  AND a.comment_id IS NULL
		  AND a.chat_session_id IS NULL
		  AND a.chat_message_id IS NULL
		  AND a.task_id IS NULL
		  AND a.source_context_id IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM chat_room_message_attachment existing
			WHERE existing.attachment_id = a.id
		  )
		ORDER BY a.created_at ASC`, workspaceID, uploaderType, uploaderID, attachmentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attachment
	for rows.Next() {
		a, err := scanChatRoomAttachment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// LinkChatRoomMessageAttachments binds the given attachments to a room message.
// Returns how many rows were newly bound so callers can detect a concurrent
// claim of the same upload.
func (q *Queries) LinkChatRoomMessageAttachments(ctx context.Context, messageID, roomID pgtype.UUID, attachmentIDs []pgtype.UUID) (int64, error) {
	tag, err := q.db.Exec(ctx, `
		INSERT INTO chat_room_message_attachment (message_id, attachment_id, room_id)
		SELECT $1, a.id, $2 FROM attachment a
		WHERE a.id = ANY($3::uuid[])
		  AND NOT EXISTS (
			SELECT 1 FROM chat_room_message_attachment existing
			WHERE existing.attachment_id = a.id
		  )
		ON CONFLICT DO NOTHING`, messageID, roomID, attachmentIDs)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ChatRoomMessageAttachment pairs an attachment with the room message it is
// bound to.
type ChatRoomMessageAttachment struct {
	MessageID pgtype.UUID
	Attachment
}

// ListAttachmentsByChatRoomMessageIDs returns attachments bound to the given
// room messages in creation order.
func (q *Queries) ListAttachmentsByChatRoomMessageIDs(ctx context.Context, workspaceID pgtype.UUID, messageIDs []pgtype.UUID) ([]ChatRoomMessageAttachment, error) {
	rows, err := q.db.Query(ctx, `
		SELECT m.message_id, a.id, a.workspace_id, a.issue_id, a.comment_id, a.uploader_type,
		       a.uploader_id, a.filename, a.url, a.content_type, a.size_bytes,
		       a.created_at, a.chat_session_id, a.chat_message_id, a.task_id,
		       a.source_context_id, a.width, a.height
		FROM attachment a
		JOIN chat_room_message_attachment m ON m.attachment_id = a.id
		WHERE m.message_id = ANY($2::uuid[]) AND a.workspace_id = $1
		ORDER BY a.created_at ASC`, workspaceID, messageIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomMessageAttachment
	for rows.Next() {
		var row ChatRoomMessageAttachment
		a := &row.Attachment
		if err := rows.Scan(
			&row.MessageID,
			&a.ID, &a.WorkspaceID, &a.IssueID, &a.CommentID, &a.UploaderType,
			&a.UploaderID, &a.Filename, &a.Url, &a.ContentType, &a.SizeBytes,
			&a.CreatedAt, &a.ChatSessionID, &a.ChatMessageID, &a.TaskID,
			&a.SourceContextID, &a.Width, &a.Height,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// DeleteChatRoomMessage removes a room message (used to roll back a send when
// its attachment link loses a race).
func (q *Queries) DeleteChatRoomMessage(ctx context.Context, id pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room_message WHERE id = $1`, id)
	return err
}

// DeleteChatRoomAttachments deletes attachments bound to any message in the
// room (and their join rows) and returns their storage URLs for cleanup.
func (q *Queries) DeleteChatRoomAttachments(ctx context.Context, roomID pgtype.UUID) ([]string, error) {
	rows, err := q.db.Query(ctx, `
		WITH doomed AS (
			SELECT attachment_id FROM chat_room_message_attachment WHERE room_id = $1
		), deleted AS (
			DELETE FROM attachment WHERE id IN (SELECT attachment_id FROM doomed)
			RETURNING url
		), gone AS (
			DELETE FROM chat_room_message_attachment WHERE room_id = $1
			RETURNING attachment_id
		)
		SELECT url FROM deleted`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var urls []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		urls = append(urls, u)
	}
	return urls, rows.Err()
}

// DeleteChatRoomAttachmentsByCreator deletes every attachment bound to a
// group room created by the user (and its join rows) and returns the storage
// URLs so account deletion can queue them for object cleanup.
func (q *Queries) DeleteChatRoomAttachmentsByCreator(ctx context.Context, creatorID pgtype.UUID) ([]string, error) {
	rows, err := q.db.Query(ctx, `
		WITH doomed AS (
			SELECT m.attachment_id
			FROM chat_room_message_attachment m
			JOIN chat_room r ON r.id = m.room_id
			WHERE r.creator_id = $1
		), deleted AS (
			DELETE FROM attachment WHERE id IN (SELECT attachment_id FROM doomed)
			RETURNING url
		), gone AS (
			DELETE FROM chat_room_message_attachment
			WHERE room_id IN (SELECT id FROM chat_room WHERE creator_id = $1)
			RETURNING attachment_id
		)
		SELECT url FROM deleted`, creatorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var urls []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		urls = append(urls, u)
	}
	return urls, rows.Err()
}

// AgentTaskLane is one (agent task id, execution lane) pair used to decorate
// room task responses with the queue lane that backs them (DAWE-100).
type AgentTaskLane struct {
	ID   pgtype.UUID
	Lane string
}

// ListAgentTaskLanes loads the execution lanes for the given agent task ids in
// one query. Unknown ids are simply absent.
func (q *Queries) ListAgentTaskLanes(ctx context.Context, taskIDs []pgtype.UUID) ([]AgentTaskLane, error) {
	if len(taskIDs) == 0 {
		return nil, nil
	}
	rows, err := q.db.Query(ctx, `
		SELECT id, lane FROM agent_task_queue
		WHERE id = ANY($1::uuid[])`, taskIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentTaskLane
	for rows.Next() {
		var item AgentTaskLane
		if err := rows.Scan(&item.ID, &item.Lane); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ---- DAWE-108 message claims & fallback standbys ----

const chatRoomMessageClaimColumns = `
	id, room_id, message_id, claim_key, owner_agent_id, room_task_id, state, created_at, updated_at`

func scanChatRoomMessageClaim(row pgx.Row) (ChatRoomMessageClaim, error) {
	var c ChatRoomMessageClaim
	err := row.Scan(&c.ID, &c.RoomID, &c.MessageID, &c.ClaimKey, &c.OwnerAgentID,
		&c.RoomTaskID, &c.State, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// ClaimChatRoomMessage atomically inserts the claim key. The UNIQUE(claim_key)
// constraint makes concurrent/duplicate dispatch attempts for the same message
// (or the same parallel target) safe: exactly one caller wins, the rest get
// ok=false and are never dispatched.
func (q *Queries) ClaimChatRoomMessage(ctx context.Context, id, roomID, messageID, ownerAgentID pgtype.UUID, claimKey string) (ChatRoomMessageClaim, bool, error) {
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_message_claim (id, room_id, message_id, owner_agent_id, claim_key)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (claim_key) DO NOTHING
		RETURNING `+chatRoomMessageClaimColumns,
		id, roomID, messageID, ownerAgentID, claimKey)
	c, err := scanChatRoomMessageClaim(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoomMessageClaim{}, false, nil
	}
	if err != nil {
		return ChatRoomMessageClaim{}, false, err
	}
	return c, true, nil
}

func (q *Queries) GetChatRoomMessageClaimByKey(ctx context.Context, claimKey string) (ChatRoomMessageClaim, error) {
	return scanChatRoomMessageClaim(q.db.QueryRow(ctx,
		`SELECT `+chatRoomMessageClaimColumns+` FROM chat_room_message_claim WHERE claim_key = $1`, claimKey))
}

func (q *Queries) AttachChatRoomMessageClaimTask(ctx context.Context, id, roomTaskID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_message_claim SET room_task_id = $2, updated_at = now() WHERE id = $1`, id, roomTaskID)
	return err
}

func (q *Queries) ReleaseChatRoomMessageClaim(ctx context.Context, id pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `DELETE FROM chat_room_message_claim WHERE id = $1`, id)
	return err
}

// TransferChatRoomMessageClaim hands one claimed message from the primary
// agent to its standby only when the primary still owns the claim. The atomic
// WHERE predicate makes concurrent fallback triggers at most one winner.
func (q *Queries) TransferChatRoomMessageClaim(ctx context.Context, claimKey string, roomID, messageID, fromAgentID, toAgentID pgtype.UUID) (bool, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_message_claim
		SET owner_agent_id = $5, room_task_id = NULL, state = 'claimed', updated_at = now()
		WHERE claim_key = $1 AND room_id = $2 AND message_id = $3
		  AND owner_agent_id = $4 AND state = 'claimed'`,
		claimKey, roomID, messageID, fromAgentID, toAgentID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// RevertChatRoomMessageClaim restores claim ownership after a fallback task
// failed to enqueue.
func (q *Queries) RevertChatRoomMessageClaim(ctx context.Context, claimKey string, roomID, messageID, fromAgentID, toAgentID, previousTaskID pgtype.UUID) (bool, error) {
	tag, err := q.db.Exec(ctx, `
		UPDATE chat_room_message_claim
		SET owner_agent_id = $5, room_task_id = $6, updated_at = now()
		WHERE claim_key = $1 AND room_id = $2 AND message_id = $3
		  AND owner_agent_id = $4 AND state = 'claimed'`,
		claimKey, roomID, messageID, fromAgentID, toAgentID, previousTaskID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

const chatRoomTaskFallbackColumns = `
	id, room_id, trigger_message_id, primary_room_task_id, primary_agent_id,
	fallback_agent_id, state, reason, triggered_room_task_id, triggered_at,
	created_at, updated_at`

func scanChatRoomTaskFallback(row pgx.Row) (ChatRoomTaskFallback, error) {
	var f ChatRoomTaskFallback
	err := row.Scan(&f.ID, &f.RoomID, &f.TriggerMessageID, &f.PrimaryRoomTaskID,
		&f.PrimaryAgentID, &f.FallbackAgentID, &f.State, &f.Reason,
		&f.TriggeredRoomTaskID, &f.TriggeredAt, &f.CreatedAt, &f.UpdatedAt)
	return f, err
}

type CreateChatRoomTaskFallbackParams struct {
	ID                pgtype.UUID
	RoomID            pgtype.UUID
	TriggerMessageID  pgtype.UUID
	PrimaryRoomTaskID pgtype.UUID
	PrimaryAgentID    pgtype.UUID
	FallbackAgentID   pgtype.UUID
	Reason            string
}

// CreateChatRoomTaskFallback records a standby member once per (room, trigger
// message, fallback agent). Repeated dispatch or duplicate seconds become
// no-ops.
func (q *Queries) CreateChatRoomTaskFallback(ctx context.Context, arg CreateChatRoomTaskFallbackParams) (ChatRoomTaskFallback, bool, error) {
	if arg.Reason == "" {
		arg.Reason = "conditional"
	}
	row := q.db.QueryRow(ctx, `
		INSERT INTO chat_room_task_fallback (id, room_id, trigger_message_id, primary_room_task_id,
			primary_agent_id, fallback_agent_id, reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (room_id, trigger_message_id, fallback_agent_id) DO UPDATE
		SET primary_room_task_id = COALESCE(chat_room_task_fallback.primary_room_task_id, EXCLUDED.primary_room_task_id),
		    primary_agent_id = EXCLUDED.primary_agent_id,
		    updated_at = now()
		WHERE chat_room_task_fallback.state = 'standby'
		RETURNING `+chatRoomTaskFallbackColumns,
		arg.ID, arg.RoomID, arg.TriggerMessageID, arg.PrimaryRoomTaskID,
		arg.PrimaryAgentID, arg.FallbackAgentID, arg.Reason)
	f, err := scanChatRoomTaskFallback(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoomTaskFallback{}, false, nil
	}
	if err != nil {
		return ChatRoomTaskFallback{}, false, err
	}
	return f, true, nil
}

func (q *Queries) ListStandbyChatRoomTaskFallbacksForTask(ctx context.Context, roomID, primaryTaskID, triggerMessageID, primaryAgentID pgtype.UUID) ([]ChatRoomTaskFallback, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskFallbackColumns+` FROM chat_room_task_fallback
		WHERE room_id = $1 AND state = 'standby'
		  AND (primary_room_task_id = $2
		       OR (primary_room_task_id IS NULL AND trigger_message_id = $3 AND primary_agent_id = $4))
		ORDER BY created_at ASC, id ASC`, roomID, primaryTaskID, triggerMessageID, primaryAgentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoomTaskFallback
	for rows.Next() {
		f, err := scanChatRoomTaskFallback(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (q *Queries) MarkChatRoomTaskFallbackTriggered(ctx context.Context, id, primaryAgentID pgtype.UUID) (ChatRoomTaskFallback, bool, error) {
	f, err := scanChatRoomTaskFallback(q.db.QueryRow(ctx, `
		UPDATE chat_room_task_fallback
		SET state = 'triggered', triggered_at = now(), updated_at = now()
		WHERE id = $1 AND state = 'standby' AND primary_agent_id = $2
		RETURNING `+chatRoomTaskFallbackColumns, id, primaryAgentID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoomTaskFallback{}, false, nil
	}
	if err != nil {
		return ChatRoomTaskFallback{}, false, err
	}
	return f, true, nil
}

func (q *Queries) AttachChatRoomTaskFallbackResult(ctx context.Context, id, roomTaskID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_task_fallback
		SET triggered_room_task_id = $2, updated_at = now() WHERE id = $1`, id, roomTaskID)
	return err
}

func (q *Queries) RevertTriggeredChatRoomTaskFallback(ctx context.Context, id pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_task_fallback
		SET state = 'standby', triggered_at = NULL, triggered_room_task_id = NULL, updated_at = now()
		WHERE id = $1 AND state = 'triggered'`, id)
	return err
}

func (q *Queries) CancelStandbyChatRoomTaskFallbacks(ctx context.Context, roomID, primaryTaskID, triggerMessageID, primaryAgentID pgtype.UUID) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_task_fallback
		SET state = 'cancelled', updated_at = now()
		WHERE room_id = $1 AND state = 'standby'
		  AND (primary_room_task_id = $2
		       OR (primary_room_task_id IS NULL AND trigger_message_id = $3 AND primary_agent_id = $4))`,
		roomID, primaryTaskID, triggerMessageID, primaryAgentID)
	return err
}

// ReassignStandbyChatRoomTaskFallbacks moves remaining standby members to the
// newly promoted fallback task so a second failure/timeout can promote the
// next standby, while keeping the already-triggered row unchanged.
func (q *Queries) ReassignStandbyChatRoomTaskFallbacks(ctx context.Context, roomID, oldPrimaryTaskID, newPrimaryTaskID, newPrimaryAgentID, promotedAgentID pgtype.UUID, reason string) error {
	_, err := q.db.Exec(ctx, `
		UPDATE chat_room_task_fallback
		SET primary_room_task_id = $3,
		    primary_agent_id = $4,
		    reason = CASE WHEN $6 <> '' THEN $6 ELSE reason END,
		    updated_at = now()
		WHERE room_id = $1 AND primary_room_task_id = $2
		  AND state = 'standby' AND fallback_agent_id <> $5`,
		roomID, oldPrimaryTaskID, newPrimaryTaskID, newPrimaryAgentID, promotedAgentID, reason)
	return err
}

// ListOfflineQueuedRoomReplyTasks returns queued room_reply-lane room tasks
// whose target runtime has been offline past offlineBefore and whose backing
// agent task is still queued (never claimed). DAWE-100 uses it so a reply
// enqueued while the runtime was online then goes offline fails visibly within
// a short grace instead of showing an endless typing row until the 15m stale
// sweeper.
func (q *Queries) ListOfflineQueuedRoomReplyTasks(ctx context.Context, offlineBefore time.Time, limit int) ([]ChatRoomTask, error) {
	rows, err := q.db.Query(ctx, `
		SELECT `+chatRoomTaskColumns+` FROM chat_room_task
		WHERE state = 'queued'
		  AND updated_at < $1
		  AND EXISTS (
		    SELECT 1 FROM agent_task_queue q
		    WHERE q.id = chat_room_task.agent_task_id
		      AND q.status = 'queued'
		      AND q.lane = 'room_reply'
		  )
		  AND EXISTS (
		    SELECT 1 FROM agent a
		    JOIN agent_runtime r ON r.id = a.runtime_id
		    WHERE a.id = chat_room_task.owner_agent_id
		      AND r.status <> 'online'
		      AND COALESCE(r.last_seen_at, r.updated_at) < $1
		  )
		ORDER BY updated_at ASC LIMIT $2`, offlineBefore, limit)
	if err != nil {
		return nil, err
	}
	return scanChatRoomTasks(rows)
}
