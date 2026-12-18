package migrations

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestChatRoomMemoryAutoSearchableMigration858 verifies DAWE-92 migration 858:
// up downgrades every automatic unprotected memory to searchable while keeping
// manual/protected rows essential; down restores the old 8000-byte per-room
// budget layering without changing content.
func TestChatRoomMemoryAutoSearchableMigration858(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("integration test requires Postgres at DATABASE_URL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to Postgres: %v", err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire Postgres connection: %v", err)
	}
	defer conn.Release()

	const schema = "chat_room_memory_auto_searchable_migration_test"
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	}
	cleanup()
	t.Cleanup(cleanup)
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create isolated schema: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT set_config('search_path', $1, false)`, schema); err != nil {
		t.Fatalf("set isolated search_path: %v", err)
	}
	if _, err := conn.Exec(ctx, `
		CREATE TABLE chat_room_memory (
			id UUID PRIMARY KEY,
			room_id UUID NOT NULL,
			text TEXT NOT NULL,
			origin TEXT NOT NULL,
			protected BOOLEAN NOT NULL DEFAULT FALSE,
			layer TEXT NOT NULL DEFAULT 'essential',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`); err != nil {
		t.Fatalf("create minimal chat_room_memory table: %v", err)
	}
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	room := "00000000-0000-4000-8000-000000000858"
	seed := []struct {
		id, text, origin string
		protected        bool
		layer            string
	}{
		{"10000000-0000-4000-8000-000000000001", "大王偏好简洁回答", "manual", true, "essential"},
		{"10000000-0000-4000-8000-000000000002", "人工未保护事实", "manual", false, "essential"},
		{"10000000-0000-4000-8000-000000000003", "自动常驻坏记忆", "automatic", false, "essential"},
		{"10000000-0000-4000-8000-000000000004", "自动按需事实", "automatic", false, "searchable"},
		{"10000000-0000-4000-8000-000000000005", "受保护自动行", "automatic", true, "essential"},
	}
	for i, s := range seed {
		if _, err := conn.Exec(ctx, `
			INSERT INTO chat_room_memory (id, room_id, text, origin, protected, layer, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`, s.id, room, s.text, s.origin, s.protected, s.layer, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("insert memory %s: %v", s.id, err)
		}
	}
	layerOf := func(id string) string {
		t.Helper()
		var layer, text string
		if err := conn.QueryRow(ctx, `SELECT layer, text FROM chat_room_memory WHERE id = $1`, id).Scan(&layer, &text); err != nil {
			t.Fatalf("read memory %s: %v", id, err)
		}
		return layer + "|" + text
	}

	applyMigrationFile(t, ctx, conn.Conn(), "858_chat_room_memory_auto_searchable.up.sql")
	wantUp := map[string]string{
		"10000000-0000-4000-8000-000000000001": "essential|大王偏好简洁回答",
		"10000000-0000-4000-8000-000000000002": "essential|人工未保护事实",
		"10000000-0000-4000-8000-000000000003": "searchable|自动常驻坏记忆",
		"10000000-0000-4000-8000-000000000004": "searchable|自动按需事实",
		"10000000-0000-4000-8000-000000000005": "essential|受保护自动行",
	}
	for id, want := range wantUp {
		if got := layerOf(id); got != want {
			t.Errorf("after up memory %s = %q, want %q", id, got, want)
		}
	}

	applyMigrationFile(t, ctx, conn.Conn(), "858_chat_room_memory_auto_searchable.down.sql")
	// Down restores the old budget-based rule: small automatic rows fit in the
	// per-room 8000-byte essential budget again; manual/protected stay essential.
	for id, want := range map[string]string{
		"10000000-0000-4000-8000-000000000001": "essential|大王偏好简洁回答",
		"10000000-0000-4000-8000-000000000002": "essential|人工未保护事实",
		"10000000-0000-4000-8000-000000000003": "essential|自动常驻坏记忆",
		"10000000-0000-4000-8000-000000000004": "essential|自动按需事实",
		"10000000-0000-4000-8000-000000000005": "essential|受保护自动行",
	} {
		if got := layerOf(id); got != want {
			t.Errorf("after down memory %s = %q, want %q", id, got, want)
		}
	}
}
