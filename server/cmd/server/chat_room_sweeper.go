package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/handler"
)

const chatRoomSweepInterval = 30 * time.Second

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
