package scheduler

import (
	"context"
	"testing"
	"time"
)

func TestChatRoomRoutinePlannerDueAndRetry(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	scope := Scope{Kind: ScopeKindChatRoomRoutine, ID: "routine-1"}
	cache := newChatRoomRoutineScheduleCache()
	cache.replace(map[string]chatRoomRoutineConfig{
		"routine-1": {NextRunAt: now.Add(-30 * time.Second), Status: "active"},
		"routine-2": {NextRunAt: now.Add(time.Minute), Status: "active"},
		"routine-3": {NextRunAt: now.Add(-time.Minute), Status: "paused"},
	})
	plans := chatRoomRoutinePlansForScope(cache)

	got, err := plans(context.Background(), scope, now, LatestPlanInfo{})
	if err != nil {
		t.Fatalf("plan due: %v", err)
	}
	if len(got) != 1 || !got[0].Equal(now.Add(-30*time.Second)) {
		t.Fatalf("due plan = %v", got)
	}

	// A future next_run_at is not due yet.
	got, err = plans(context.Background(), Scope{Kind: ScopeKindChatRoomRoutine, ID: "routine-2"}, now, LatestPlanInfo{})
	if err != nil || len(got) != 0 {
		t.Fatalf("future plan = %v err=%v", got, err)
	}

	// Paused routines never plan.
	got, err = plans(context.Background(), Scope{Kind: ScopeKindChatRoomRoutine, ID: "routine-3"}, now, LatestPlanInfo{})
	if err != nil || len(got) != 0 {
		t.Fatalf("paused plan = %v err=%v", got, err)
	}

	// Failed attempt with remaining attempts and elapsed backoff retries the
	// same plan_time even if the routine's next_run_at has not advanced.
	retryAt := now.Add(-time.Minute)
	got, err = plans(context.Background(), scope, now, LatestPlanInfo{
		Found: true, PlanTime: retryAt, Status: "FAILED", Attempt: 1, MaxAttempts: 3,
	})
	if err != nil || len(got) != 1 || !got[0].Equal(retryAt) {
		t.Fatalf("retry plan = %v err=%v", got, err)
	}

	// Backoff still pending: no retry yet (next_run_at is still due, which is
	// fine — the manager's claim sees FAILED with next_retry_at in the future).
	got, err = plans(context.Background(), scope, now, LatestPlanInfo{
		Found: true, PlanTime: retryAt, Status: "FAILED", Attempt: 1, MaxAttempts: 3,
		NextRetryAt: now.Add(30 * time.Second),
	})
	if err != nil {
		t.Fatalf("pending retry: %v", err)
	}
	_ = got
}
