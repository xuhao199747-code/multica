package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/handler"
)

const (
	chatRoomSweepInterval       = 30 * time.Second
	chatRoomRouteSweepInterval  = handler.ChatRoomRouteSweepInterval
	chatRoomMaintenanceInterval = 5 * time.Second
)

// runChatRoomSweeper is the server-side backstop for group chat room tasks
// that never reach a terminal state (older daemons, stuck runtime states).
// It closes stale tasks with a clear system notice instead of leaving the UI
// showing "执行中" forever.
func runChatRoomSweeper(ctx context.Context, h *handler.Handler, timeout time.Duration) {
	runPeriodicSweep(ctx, chatRoomSweepInterval, func() {
		if n := h.SweepStaleChatRoomTasks(ctx, timeout, 100); n > 0 {
			slog.Info("chat room sweeper: closed stale room tasks", "count", n)
		}
	})
}

// runChatRoomRouteSweeper enforces the hard route-fallback deadline (<= 15s)
// with a dedicated short sweep interval instead of waiting for the 30s sweeper.
func runChatRoomRouteSweeper(ctx context.Context, h *handler.Handler, timeout time.Duration) {
	runPeriodicSweep(ctx, chatRoomRouteSweepInterval, func() {
		if n := h.SweepStaleChatRoomRouteTasks(ctx, timeout, 100); n > 0 {
			slog.Info("chat room route sweeper: timed out routes handed to leader", "count", n)
		}
	})
}

// runChatRoomMaintenanceScheduler periodically schedules hidden memory/summary
// maintenance only for rooms that are idle and have been quiet long enough.
// Legacy runtimes are skipped inside the handler; user messages preempt any
// queued/running internal task immediately on the send path.
func runChatRoomMaintenanceScheduler(ctx context.Context, h *handler.Handler, quiet time.Duration) {
	runPeriodicSweep(ctx, chatRoomMaintenanceInterval, func() {
		if n := h.ScheduleChatRoomInternalMaintenance(ctx, time.Now(), quiet, 100); n > 0 {
			slog.Debug("chat room maintenance: scheduled internal tasks", "count", n)
		}
	})
}
