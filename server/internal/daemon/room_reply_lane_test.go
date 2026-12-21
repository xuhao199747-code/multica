package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

// TestClaimTasksBodyOnLane_OptionalLane pins the wire compatibility contract:
// the ordinary poller's body stays byte-identical to the pre-DAWE-100 request,
// while the dedicated room-reply poller adds the lane selector explicitly.
func TestClaimTasksBodyOnLane_OptionalLane(t *testing.T) {
	base := claimTasksBody("daemon-x", []string{"rt-1"}, 3)
	if _, present := base["lane"]; present {
		t.Fatalf("ordinary claim body unexpectedly carries lane: %v", base)
	}
	room := claimTasksBodyOnLane("daemon-x", []string{"rt-1"}, 2, protocol.TaskLaneRoomReply)
	if room["lane"] != protocol.TaskLaneRoomReply {
		t.Fatalf("room claim body lane = %v, want %q", room["lane"], protocol.TaskLaneRoomReply)
	}
	if room["max_tasks"] != 2 || room["daemon_id"] != "daemon-x" {
		t.Fatalf("room claim body lost existing fields: %v", room)
	}
}

// TestClaimRoomReplyTasks_SendsLaneAndParsesCapability verifies the dedicated
// poller posts lane=room_reply and understands the server's
// reply_lane_supported capability bit.
func TestClaimRoomReplyTasks_SendsLaneAndParsesCapability(t *testing.T) {
	var gotBody struct {
		DaemonID   string   `json:"daemon_id"`
		RuntimeIDs []string `json:"runtime_ids"`
		MaxTasks   int      `json:"max_tasks"`
		Lane       string   `json:"lane"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[{"id":"t-room","runtime_id":"rt-1","agent":{"name":"member"}}],"reply_lane_supported":true}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	client.SetToken("tok")
	d := &Daemon{
		client: client,
		wsRPC:  newWSRPCClient(time.Second),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	result, err := d.claimRoomReplyTasks(context.Background(), "daemon-x", []string{"rt-1"}, 2)
	if err != nil {
		t.Fatalf("claimRoomReplyTasks: %v", err)
	}
	if gotBody.Lane != protocol.TaskLaneRoomReply {
		t.Fatalf("posted lane = %q, want %q", gotBody.Lane, protocol.TaskLaneRoomReply)
	}
	if gotBody.DaemonID != "daemon-x" || len(gotBody.RuntimeIDs) != 1 || gotBody.RuntimeIDs[0] != "rt-1" || gotBody.MaxTasks != 2 {
		t.Fatalf("posted body = %+v", gotBody)
	}
	if !result.ReplyLaneSupported {
		t.Fatal("result did not parse reply_lane_supported")
	}
	if len(result.Tasks) != 1 || result.Tasks[0] == nil || result.Tasks[0].ID != "t-room" {
		t.Fatalf("result tasks = %+v, want t-room", result.Tasks)
	}
}

// TestRunRoomReplyPollerHonorsClaimBarrier pins the DAWE-100 review fix: the
// dedicated room-reply poller must not claim while the auto-update/server-update
// claim barrier is held, and must resume once the barrier is released.
func TestRunRoomReplyPollerHonorsClaimBarrier(t *testing.T) {
	var claims atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/daemon/tasks/claim") {
			claims.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[],"reply_lane_supported":true}`))
	}))
	defer srv.Close()

	d := New(Config{
		ServerBaseURL:      srv.URL,
		DaemonID:           "daemon-room-barrier",
		PollInterval:       20 * time.Millisecond,
		MaxConcurrentTasks: 2,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.workspaces["ws-1"] = &workspaceState{workspaceID: "ws-1", runtimeIDs: []string{"rt-1"}}
	d.runtimeIndex["rt-1"] = Runtime{ID: "rt-1", Provider: "codex"}
	d.taskSlotWait = 20 * time.Millisecond
	d.roomReplyLaneSupported.Store(true)
	if !d.trySetClaimBarrier() {
		t.Fatal("could not set claim barrier on idle daemon")
	}

	sem := newTaskSlotSemaphoreRange(d.cfg.MaxConcurrentTasks, chatRoomReplyLaneLocalSlots)
	wakeup := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var taskWG sync.WaitGroup
	go func() {
		defer close(done)
		d.runRoomReplyPoller(ctx, ctx, sem, wakeup, &taskWG)
	}()

	time.Sleep(150 * time.Millisecond)
	if got := claims.Load(); got != 0 {
		t.Fatalf("room poller claimed %d times while claim barrier was held, want 0", got)
	}
	d.releaseClaimBarrier()
	signalPollerWakeup(wakeup)
	deadline := time.After(2 * time.Second)
	for claims.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("room poller did not resume claiming after barrier release")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("room poller did not stop after cancel")
	}
	d.claimMu.Lock()
	inflight := d.claimsInFlight
	d.claimMu.Unlock()
	if inflight != 0 {
		t.Fatalf("claimsInFlight = %d after room poller stopped, want 0 (exitClaim paired)", inflight)
	}
}

// TestRunRoomReplyPollerClaimsWhileOrdinarySlotsFullAndSlotsStayUnique pins
// both DAWE-100 review fixes together:
//   - the ordinary semaphore is fully drained (long ordinary tasks running)
//     yet the dedicated room poller still claims and executes its task;
//   - the room slot index is outside the ordinary range, so concurrent
//     MULTICA_TASK_SLOT values can never collide.
func TestRunRoomReplyPollerClaimsWhileOrdinarySlotsFullAndSlotsStayUnique(t *testing.T) {
	var roomClaimed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/daemon/tasks/claim") {
			var body struct {
				Lane string `json:"lane"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Lane == protocol.TaskLaneRoomReply && roomClaimed.CompareAndSwap(false, true) {
				_, _ = w.Write([]byte(`{"tasks":[{"id":"room-task-1","runtime_id":"rt-1","issue_id":"i1","agent_id":"a-room","agent":{"id":"a-room","name":"room"}}],"reply_lane_supported":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"tasks":[],"reply_lane_supported":true}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	d := New(Config{
		ServerBaseURL:      srv.URL,
		DaemonID:           "daemon-room-slots",
		WorkspacesRoot:     t.TempDir(),
		PollInterval:       20 * time.Millisecond,
		MaxConcurrentTasks: 2,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.workspaces["ws-1"] = &workspaceState{workspaceID: "ws-1", runtimeIDs: []string{"rt-1"}}
	d.runtimeIndex["rt-1"] = Runtime{ID: "rt-1", Provider: "codex"}
	d.cancelPollInterval = time.Hour
	d.taskSlotWait = 20 * time.Millisecond
	d.roomReplyLaneSupported.Store(true)

	// Simulate both ordinary slots occupied by long-running ordinary tasks.
	normalSem := newTaskSlotSemaphore(d.cfg.MaxConcurrentTasks)
	occupiedOrdinary := []int{<-normalSem, <-normalSem}
	roomSem := newTaskSlotSemaphoreRange(d.cfg.MaxConcurrentTasks, chatRoomReplyLaneLocalSlots)

	type startedSlot struct {
		taskID string
		slot   int
	}
	started := make(chan startedSlot, 2)
	release := make(chan struct{})
	d.runner = taskRunnerFunc(func(ctx context.Context, task Task, _ string, slot int, _ *slog.Logger) (TaskResult, error) {
		started <- startedSlot{taskID: task.ID, slot: slot}
		<-release
		return TaskResult{Status: "completed"}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wakeup := make(chan struct{}, 1)
	var taskWG sync.WaitGroup
	go func() {
		defer close(done)
		d.runRoomReplyPoller(ctx, ctx, roomSem, wakeup, &taskWG)
	}()

	var got startedSlot
	select {
	case got = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("room reply poller did not start its task while ordinary slots were full")
	}
	if got.taskID != "room-task-1" {
		t.Fatalf("started task = %q, want room-task-1", got.taskID)
	}
	roomSlot := got.slot
	for _, ord := range occupiedOrdinary {
		if roomSlot == ord {
			t.Fatalf("room slot %d collides with occupied ordinary slot %d (ordinary=%v)", roomSlot, ord, occupiedOrdinary)
		}
	}
	if roomSlot < d.cfg.MaxConcurrentTasks {
		t.Fatalf("room slot = %d, want >= MaxConcurrentTasks (%d) to keep MULTICA_TASK_SLOT daemon-wide unique", roomSlot, d.cfg.MaxConcurrentTasks)
	}
	if len(normalSem) != 0 {
		t.Fatalf("ordinary semaphore unexpectedly free: len=%d", len(normalSem))
	}
	// Also pin the range helper directly so future edits cannot re-overlap.
	all := map[int]bool{}
	for _, s := range occupiedOrdinary {
		all[s] = true
	}
	all[roomSlot] = true
	for i := 0; i < chatRoomReplyLaneLocalSlots; i++ {
		s := d.cfg.MaxConcurrentTasks + i
		if s == 0 && all[0] {
			t.Fatalf("overlapping pool ranges")
		}
		if all[s] && s != roomSlot {
			t.Fatalf("room range overlaps occupied slot %d", s)
		}
	}

	close(release)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("room poller did not stop after cancel")
	}
	// Restore held ordinary slots so nothing leaks into later assertions.
	normalSem <- occupiedOrdinary[0]
	normalSem <- occupiedOrdinary[1]
	taskWG.Wait()
}

// TestRunRoomReplyPollerStaysDormantWithoutServerCapability pins the old-server
// compatibility path: without reply_lane_supported the room poller must not
// issue lane-scoped claims.
func TestRunRoomReplyPollerStaysDormantWithoutServerCapability(t *testing.T) {
	var claims atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/daemon/tasks/claim") {
			claims.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[]}`))
	}))
	defer srv.Close()

	d := New(Config{
		ServerBaseURL:      srv.URL,
		DaemonID:           "daemon-room-dormant",
		PollInterval:       20 * time.Millisecond,
		MaxConcurrentTasks: 2,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.workspaces["ws-1"] = &workspaceState{workspaceID: "ws-1", runtimeIDs: []string{"rt-1"}}
	d.runtimeIndex["rt-1"] = Runtime{ID: "rt-1", Provider: "codex"}
	d.taskSlotWait = 20 * time.Millisecond
	// roomReplyLaneSupported stays false, as it does against an old server that
	// never returns reply_lane_supported.

	sem := newTaskSlotSemaphoreRange(d.cfg.MaxConcurrentTasks, chatRoomReplyLaneLocalSlots)
	wakeup := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var taskWG sync.WaitGroup
	go func() {
		defer close(done)
		d.runRoomReplyPoller(ctx, ctx, sem, wakeup, &taskWG)
	}()
	time.Sleep(120 * time.Millisecond)
	if got := claims.Load(); got != 0 {
		t.Fatalf("room poller sent %d claims without server capability, want 0", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dormant room poller did not stop after cancel")
	}
}
