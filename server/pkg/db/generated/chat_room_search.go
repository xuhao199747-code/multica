package db

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// SearchChatRoomMessagesParams filters one room's message history. All filters
// are optional and combine with AND; RoomID is always required by callers.
type SearchChatRoomMessagesParams struct {
	RoomID         pgtype.UUID
	Query          string
	SenderType     string
	SenderID       pgtype.UUID
	From           pgtype.Timestamptz
	To             pgtype.Timestamptz
	TaskID         pgtype.UUID
	MessageKind    string
	BeforeSequence int64
	AfterSequence  int64
	Limit          int
}

// escapeLike escapes LIKE/ILIKE wildcards so user search text is matched
// literally (Chinese text is unaffected; % and _ become literal characters).
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// SearchChatRoomMessages returns messages in one room matching the filters.
// Results are ordered by sequence descending (newest first) by default so the
// before_sequence cursor paginates cleanly; when only after_sequence is given
// the order is ascending, mirroring ListChatRoomMessagesAfter.
func (q *Queries) SearchChatRoomMessages(ctx context.Context, arg SearchChatRoomMessagesParams) ([]ChatRoomMessage, error) {
	limit := arg.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	where := []string{"room_id = $1", chatRoomVisibleMessageFilter}
	args := []any{arg.RoomID}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if qstr := strings.TrimSpace(arg.Query); qstr != "" {
		add("content ILIKE $%d ESCAPE '\\'", "%"+escapeLike(qstr)+"%")
	}
	if arg.SenderType != "" {
		add("sender_type = $%d", arg.SenderType)
	}
	if arg.SenderID.Valid {
		add("sender_id = $%d", arg.SenderID)
	}
	if arg.From.Valid {
		add("created_at >= $%d", arg.From)
	}
	if arg.To.Valid {
		add("created_at <= $%d", arg.To)
	}
	if arg.TaskID.Valid {
		add("task_id = $%d", arg.TaskID)
	}
	if arg.MessageKind != "" {
		add("message_kind = $%d", arg.MessageKind)
	}

	ascending := arg.AfterSequence > 0 && arg.BeforeSequence == 0
	switch {
	case arg.BeforeSequence > 0 && arg.AfterSequence > 0:
		args = append(args, arg.BeforeSequence, arg.AfterSequence)
		where = append(where, fmt.Sprintf("sequence > $%d AND sequence < $%d", len(args)-1, len(args)))
	case arg.BeforeSequence > 0:
		add("sequence < $%d", arg.BeforeSequence)
	case arg.AfterSequence > 0:
		add("sequence > $%d", arg.AfterSequence)
	}
	order := "DESC"
	if ascending {
		order = "ASC"
	}
	args = append(args, limit)
	query := `SELECT ` + chatRoomMessageColumns + ` FROM chat_room_message WHERE ` +
		strings.Join(where, " AND ") + ` ORDER BY sequence ` + order + fmt.Sprintf(" LIMIT $%d", len(args))
	rows, err := q.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanChatRoomMessages(rows)
}
