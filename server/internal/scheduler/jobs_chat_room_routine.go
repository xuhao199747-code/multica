package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	JobNameChatRoomRoutineDispatch = "chat_room_routine_dispatch"
	ScopeKindChatRoomRoutine       = "chat_room_routine"
)

// ChatRoomRoutineDispatcher is implemented by handler.Handler. Delivery runs
// entirely in the backend so legacy 0.13.0 group rooms work unchanged.
type ChatRoomRoutineDispatcher interface {
	DispatchChatRoomRoutineForPlan(
		ctx context.Context,
		routine db.ChatRoomRoutine,
		plannedAt time.Time,
		attempt int,
	) (db.ChatRoomRoutineRun, error)
}

type chatRoomRoutineScheduleCache struct {
	mu       sync.RWMutex
	routines map[string]chatRoomRoutineConfig
}

type chatRoomRoutineConfig struct {
	NextRunAt time.Time
	Status    string
}

func newChatRoomRoutineScheduleCache() *chatRoomRoutineScheduleCache {
	return &chatRoomRoutineScheduleCache{routines: map[string]chatRoomRoutineConfig{}}
}

func (c *chatRoomRoutineScheduleCache) replace(next map[string]chatRoomRoutineConfig) {
	c.mu.Lock()
	c.routines = next
	c.mu.Unlock()
}

func (c *chatRoomRoutineScheduleCache) get(id string) (chatRoomRoutineConfig, bool) {
	c.mu.RLock()
	v, ok := c.routines[id]
	c.mu.RUnlock()
	return v, ok
}

func chatRoomRoutinePlansForScope(cache *chatRoomRoutineScheduleCache) func(
	ctx context.Context, scope Scope, now time.Time, latest LatestPlanInfo,
) ([]time.Time, error) {
	return func(ctx context.Context, scope Scope, now time.Time, latest LatestPlanInfo) ([]time.Time, error) {
		if latest.RetryEligible(now) {
			return []time.Time{latest.PlanTime}, nil
		}
		cfg, ok := cache.get(scope.ID)
		if !ok || cfg.Status != "active" || cfg.NextRunAt.IsZero() {
			return nil, nil
		}
		if cfg.NextRunAt.After(now) {
			return nil, nil
		}
		return []time.Time{cfg.NextRunAt}, nil
	}
}

// ChatRoomRoutineDispatchJob drives room-level routines through the shared
// DB-backed lease/retry/audit scheduler. Every active routine is its own scope
// and next_run_at is the next canonical plan_time. Missed occurrences still
// reach the handler, which applies the routine's catch_up/skip policy and
// records the run.
func ChatRoomRoutineDispatchJob(
	pool *pgxpool.Pool,
	queries *db.Queries,
	dispatcher ChatRoomRoutineDispatcher,
) JobSpec {
	_ = pool
	cache := newChatRoomRoutineScheduleCache()

	scopes := func(ctx context.Context, now time.Time) ([]Scope, error) {
		rows, err := queries.ListSchedulableChatRoomRoutines(ctx)
		if err != nil {
			return nil, fmt.Errorf("chat room routine scope: %w", err)
		}
		next := make(map[string]chatRoomRoutineConfig, len(rows))
		out := make([]Scope, 0, len(rows))
		for _, r := range rows {
			id := util.UUIDToString(r.ID)
			if id == "" || !r.NextRunAt.Valid {
				continue
			}
			next[id] = chatRoomRoutineConfig{NextRunAt: r.NextRunAt.Time.UTC(), Status: r.Status}
			out = append(out, Scope{Kind: ScopeKindChatRoomRoutine, ID: id})
		}
		cache.replace(next)
		return out, nil
	}

	plans := chatRoomRoutinePlansForScope(cache)

	handler := func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
		routineID, err := parseScopeUUID(in.Scope.ID)
		if err != nil {
			return HandlerResult{}, fmt.Errorf("chat room routine handler: bad scope id: %w", err)
		}
		routine, err := queries.GetChatRoomRoutine(ctx, routineID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return HandlerResult{RowsAffected: 0, Result: map[string]any{"skipped_reason": "routine_not_found"}}, nil
			}
			return HandlerResult{}, fmt.Errorf("load routine: %w", err)
		}
		if routine.Status != "active" {
			return HandlerResult{RowsAffected: 0, Result: map[string]any{"skipped_reason": "routine_paused"}}, nil
		}
		// One-shot "提醒：" routines migrated into chat_wakeup (DAWE-96) must
		// never fire from the periodic routine scheduler again.
		if _, legacyErr := queries.GetChatWakeupByLegacyRoutineID(ctx, routine.ID); legacyErr == nil {
			_, _ = queries.SetChatRoomRoutineStatus(ctx, routine.ID, routine.RoomID, "paused", pgtype.Timestamptz{})
			return HandlerResult{RowsAffected: 0, Result: map[string]any{"skipped_reason": "legacy_reminder_migrated"}}, nil
		} else if !errors.Is(legacyErr, pgx.ErrNoRows) {
			return HandlerResult{}, fmt.Errorf("check migrated reminder routine: %w", legacyErr)
		}
		if routine.NextRunAt.Valid && routine.NextRunAt.Time.UTC().After(in.PlanTime) {
			return HandlerResult{RowsAffected: 0, Result: map[string]any{"skipped_reason": "already_advanced"}}, nil
		}
		run, err := dispatcher.DispatchChatRoomRoutineForPlan(ctx, routine, in.PlanTime, in.Attempt)
		if err != nil {
			return HandlerResult{}, fmt.Errorf("dispatch room routine: %w", err)
		}
		return HandlerResult{
			RowsAffected: 1,
			Result: map[string]any{
				"run_id":     util.UUIDToString(run.ID),
				"run_status": run.Status,
			},
		}, nil
	}

	return JobSpec{
		Name:              JobNameChatRoomRoutineDispatch,
		Cadence:           0,
		ScheduleDelay:     0,
		CatchUpMode:       CatchUpLatestOnly,
		CatchUpWindow:     24 * time.Hour,
		RunTimeout:        2 * time.Minute,
		StaleTimeout:      5 * time.Minute,
		HeartbeatInterval: 30 * time.Second,
		AllowStaleReentry: true,
		MaxAttempts:       3,
		RetryBackoff: []time.Duration{
			1 * time.Minute,
			5 * time.Minute,
			15 * time.Minute,
		},
		MaxPlansPerTick: 10,
		Scopes:          scopes,
		PlansForScope:   plans,
		Handler:         handler,
	}
}
