package migrations

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestChatRoomMemoryLayersMigrationBackfillsPerRoomBudget executes migration
// 847 against isolated temporary tables containing multiple rooms. It catches
// cross-room budget leakage: a manual/budget-heavy room must not downgrade
// automatic memories in another room, and each room must fill its own 8000-byte
// essential budget newest-first.
func TestChatRoomMemoryLayersMigrationBackfillsPerRoomBudget(t *testing.T) {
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

	const schema = "chat_room_memory_layers_migration_test"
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
		CREATE TABLE chat_room (
			id UUID PRIMARY KEY,
			next_sequence BIGINT NOT NULL DEFAULT 0
		);
		CREATE TABLE chat_room_memory (
			id UUID PRIMARY KEY,
			room_id UUID NOT NULL,
			text TEXT NOT NULL,
			origin TEXT NOT NULL,
			protected BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`); err != nil {
		t.Fatalf("create minimal chat room tables: %v", err)
	}

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	roomA := "00000000-0000-4000-8000-00000000000a"
	roomB := "00000000-0000-4000-8000-00000000000b"
	roomC := "00000000-0000-4000-8000-00000000000c"
	roomD := "00000000-0000-4000-8000-00000000000d"
	roomE := "00000000-0000-4000-8000-00000000000e"
	for id, seq := range map[string]int64{roomA: 11, roomB: 22, roomC: 33, roomD: 44, roomE: 55} {
		if _, err := conn.Exec(ctx, `INSERT INTO chat_room (id, next_sequence) VALUES ($1, $2)`, id, seq); err != nil {
			t.Fatalf("insert room %s: %v", id, err)
		}
	}
	type memSeed struct {
		id        string
		roomID    string
		text      string
		origin    string
		protected bool
		updatedAt time.Time
		wantLayer string
	}
	cn := func(ch string, count int) string { return strings.Repeat(ch, count) }
	var seeds []memSeed
	add := func(id, room, text, origin string, protected bool, at time.Time, want string) {
		seeds = append(seeds, memSeed{id: id, roomID: room, text: text, origin: origin, protected: protected, updatedAt: at, wantLayer: want})
	}
	// Room A: 1 manual + 2 small automatic memories -> both automatic fit in
	// room A's own budget and must stay essential.
	add("10000000-0000-4000-8000-000000000001", roomA, "人工A规则", "manual", true, base, "essential")
	add("10000000-0000-4000-8000-000000000002", roomA, cn("甲", 600), "automatic", false, base.Add(2*time.Second), "essential")
	add("10000000-0000-4000-8000-000000000003", roomA, cn("乙", 600), "automatic", false, base.Add(3*time.Second), "essential")
	// Room B: a very large manual memory leaves just enough budget for its one
	// automatic memory. A cross-room sum would push this automatic out.
	add("20000000-0000-4000-8000-000000000001", roomB, cn("管", 2500), "manual", true, base, "essential")
	add("20000000-0000-4000-8000-000000000002", roomB, cn("丙", 100), "automatic", false, base.Add(2*time.Second), "essential")
	// Room C: no manual row; five 1000-Chinese-char automatics (~3003 bytes each)
	// -> newest two essential, older three searchable.
	for i := 0; i < 5; i++ {
		want := "searchable"
		if i >= 3 {
			want = "essential"
		}
		add(fmt.Sprintf("30000000-0000-4000-8000-00000000000%d", i+1), roomC, fmt.Sprintf("自动%d%s", i, cn("字", 998)), "automatic", false, base.Add(time.Duration(i)*time.Second), want)
	}
	// Room D/E: reviewer's explicit scenario — room D's single manual memory
	// alone exceeds 8000 bytes while room E has only one tiny automatic memory.
	// Room E must still be essential under per-room budgeting.
	add("40000000-0000-4000-8000-000000000001", roomD, cn("超", 3000), "manual", true, base, "essential")
	add("50000000-0000-4000-8000-000000000001", roomE, "群E自动小记忆", "automatic", false, base.Add(2*time.Second), "essential")
	for _, s := range seeds {
		if _, err := conn.Exec(ctx, `
			INSERT INTO chat_room_memory (id, room_id, text, origin, protected, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)`, s.id, s.roomID, s.text, s.origin, s.protected, s.updatedAt); err != nil {
			t.Fatalf("insert memory %s: %v", s.id, err)
		}
	}
	applyMigrationFile(t, ctx, conn.Conn(), "847_chat_room_memory_layers.up.sql")

	roomLabels := map[string]string{roomA: "A", roomB: "B", roomC: "C", roomD: "D", roomE: "E"}
	roomCounts := map[string]map[string]int{}
	for _, s := range seeds {
		var gotLayer string
		if err := conn.QueryRow(ctx, `SELECT layer FROM chat_room_memory WHERE id = $1`, s.id).Scan(&gotLayer); err != nil {
			t.Fatalf("read layer for %s: %v", s.id, err)
		}
		if roomCounts[s.roomID] == nil {
			roomCounts[s.roomID] = map[string]int{}
		}
		roomCounts[s.roomID][gotLayer]++
		if gotLayer != s.wantLayer {
			t.Errorf("memory %s (room %s, origin %s) layer = %q, want %q", s.id, roomLabels[s.roomID], s.origin, gotLayer, s.wantLayer)
		}
	}
	for room, wantSeq := range map[string]int64{roomA: 11, roomB: 22, roomC: 33, roomD: 44, roomE: 55} {
		var got int64
		if err := conn.QueryRow(ctx, `SELECT memory_reviewed_through FROM chat_room WHERE id = $1`, room).Scan(&got); err != nil {
			t.Fatalf("read memory_reviewed_through for %s: %v", room, err)
		}
		if got != wantSeq {
			t.Errorf("room %s memory_reviewed_through = %d, want %d", room, got, wantSeq)
		}
		t.Logf("room %s: memory_reviewed_through=%d layers=%v", roomLabels[room], got, roomCounts[room])
	}

	// Down migration removes both added columns cleanly.
	applyMigrationFile(t, ctx, conn.Conn(), "847_chat_room_memory_layers.down.sql")
	for _, check := range []struct {
		table, column string
	}{
		{"chat_room_memory", "layer"},
		{"chat_room", "memory_reviewed_through"},
	} {
		var exists bool
		if err := conn.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = $1 AND table_name = $2 AND column_name = $3
			)`, schema, check.table, check.column).Scan(&exists); err != nil {
			t.Fatalf("check column %s.%s: %v", check.table, check.column, err)
		}
		if exists {
			t.Errorf("down migration left column %s.%s", check.table, check.column)
		}
	}
}
