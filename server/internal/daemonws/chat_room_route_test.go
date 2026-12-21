package daemonws

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestCallChatRoomRouteRoundTripOverWebSocket(t *testing.T) {
	hub := NewHub()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.HandleWebSocket(w, r, ClientIdentity{RuntimeIDs: []string{"rt-route"}})
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for hub.RuntimeConnectionCount("rt-route") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("route runtime connection was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	type result struct {
		resp protocol.ChatRoomRouteResponsePayload
		err  error
	}
	done := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		resp, err := hub.CallChatRoomRoute(ctx, "rt-route", protocol.ChatRoomRouteRequestPayload{
			RequestID: "route-req-1", RuntimeID: "rt-route", Prompt: "route please",
		})
		done <- result{resp, err}
	}()

	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read route request: %v", err)
	}
	var msg protocol.Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("decode route request frame: %v", err)
	}
	if msg.Type != protocol.EventDaemonChatRoomRouteRequest {
		t.Fatalf("request frame type = %q, want %q", msg.Type, protocol.EventDaemonChatRoomRouteRequest)
	}
	var req protocol.ChatRoomRouteRequestPayload
	if err := json.Unmarshal(msg.Payload, &req); err != nil || req.RequestID != "route-req-1" ||
		req.RuntimeID != "rt-route" || req.Prompt != "route please" {
		t.Fatalf("route request payload = %+v err=%v", req, err)
	}
	reply, _ := json.Marshal(protocol.Message{
		Type: protocol.EventDaemonChatRoomRouteResponse,
		Payload: mustMarshalRaw(protocol.ChatRoomRouteResponsePayload{
			RequestID: "route-req-1", RuntimeID: "rt-route", Output: `{"action":"leader"}`,
		}),
	})
	if err := conn.WriteMessage(websocket.TextMessage, reply); err != nil {
		t.Fatalf("write route response: %v", err)
	}
	got := <-done
	if got.err != nil || got.resp.RequestID != "route-req-1" || got.resp.Output != `{"action":"leader"}` {
		t.Fatalf("route round trip = %+v err=%v", got.resp, got.err)
	}
}

func TestCallChatRoomRouteFailsFastWhenRuntimeOffline(t *testing.T) {
	hub := NewHub()
	start := time.Now()
	_, err := hub.CallChatRoomRoute(context.Background(), "missing-runtime", protocol.ChatRoomRouteRequestPayload{
		RequestID: "route-offline", RuntimeID: "missing-runtime",
	})
	if err == nil {
		t.Fatal("offline runtime route call succeeded, want error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("offline route call took %s, want fail fast", elapsed)
	}
}

func TestCallChatRoomRouteHonorsContextTimeout(t *testing.T) {
	hub := NewHub()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.HandleWebSocket(w, r, ClientIdentity{RuntimeIDs: []string{"rt-slow"}})
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for hub.RuntimeConnectionCount("rt-slow") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("slow runtime connection was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Drain the request frame so the daemon side isn't relevant; never reply.
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = hub.CallChatRoomRoute(ctx, "rt-slow", protocol.ChatRoomRouteRequestPayload{
		RequestID: "route-timeout", RuntimeID: "rt-slow",
	})
	if err == nil {
		t.Fatal("timed out route call succeeded, want error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("route timeout took %s, want bounded by ctx", elapsed)
	}
}
