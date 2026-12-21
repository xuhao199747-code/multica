package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
