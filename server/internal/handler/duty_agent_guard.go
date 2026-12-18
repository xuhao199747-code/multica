package handler

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// agentIsDuty reports whether an agent carries the platform-level duty marker.
// It fails closed only for refusal paths where the caller wants a boolean;
// callers that need to block ordinary assignment use dutyAgentCheck.
func (h *Handler) agentIsDuty(ctx context.Context, agentID pgtype.UUID) bool {
	if !agentID.Valid {
		return false
	}
	ok, err := h.Queries.AgentIsDuty(ctx, agentID)
	return err == nil && ok
}

func agentIsDutyQuery(ctx context.Context, q *db.Queries, agentID pgtype.UUID) bool {
	if q == nil || !agentID.Valid {
		return false
	}
	ok, err := q.AgentIsDuty(ctx, agentID)
	return err == nil && ok
}

func (h *Handler) dutyAgentSet(ctx context.Context, workspaceID pgtype.UUID) map[string]bool {
	out := map[string]bool{}
	if !workspaceID.Valid {
		return out
	}
	ids, err := h.Queries.ListDutyAgentIDsByWorkspace(ctx, workspaceID)
	if err != nil {
		return out
	}
	for _, id := range ids {
		out[uuidToString(id)] = true
	}
	return out
}
