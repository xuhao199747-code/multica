package handler

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	// chatRoomRouteWaitBudget bounds the whole server → daemon lightweight
	// route request (network + one model call). Overridable for tests via
	// MULTICA_CHAT_ROOM_ROUTE_BUDGET_MS; defaults inside the agreed 3–5s.
	defaultChatRoomRouteWaitBudget = 4 * time.Second
	// defaultChatRoomRouteCoalesceWindow folds rapid consecutive unmentioned
	// messages in one room into a single runtime route request.
	defaultChatRoomRouteCoalesceWindow = 150 * time.Millisecond
	// chatRoomRoutingPendingStaleAfter prevents a crashed request from leaving
	// the assigning indicator on forever.
	chatRoomRoutingPendingStaleAfter = 30 * time.Second

	chatRoomContinuationWindowEnv = "MULTICA_CHAT_ROOM_CONTINUATION_WINDOW_MS"
	chatRoomRouteBudgetEnv        = "MULTICA_CHAT_ROOM_ROUTE_BUDGET_MS"
	chatRoomRouteCoalesceEnv      = "MULTICA_CHAT_ROOM_ROUTE_COALESCE_MS"

	// roomContinuationSourceMember marks a normal visible member reply that
	// establishes the continuation target. Leader fallback replies record the
	// fallback source instead so the next unmentioned message returns to the
	// routing layer.
	roomContinuationSourceMember   = "member_reply"
	roomContinuationSourceFallback = "leader_fallback"
)

// ChatRoomRouteCaller sends one lightweight server→daemon routing request.
// *daemonws.Hub implements it over the existing daemon WS connection.
type ChatRoomRouteCaller interface {
	CallChatRoomRoute(ctx context.Context, runtimeID string, req protocol.ChatRoomRouteRequestPayload) (protocol.ChatRoomRouteResponsePayload, error)
}

func envDurationMS(name string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return def
	}
	return time.Duration(n) * time.Millisecond
}

func chatRoomRouteWaitBudget() time.Duration {
	d := envDurationMS(chatRoomRouteBudgetEnv, defaultChatRoomRouteWaitBudget)
	if d <= 0 {
		return defaultChatRoomRouteWaitBudget
	}
	return d
}

// daemonRouteBudget is the model-call timeout sent to the daemon: the server
// wait budget minus a fixed network/correlation margin.
func daemonRouteBudget() time.Duration {
	budget := chatRoomRouteWaitBudget()
	reserve := 300 * time.Millisecond
	if budget <= reserve*2 {
		return budget
	}
	return budget - reserve
}

func chatRoomRouteCoalesceWindow() time.Duration {
	return envDurationMS(chatRoomRouteCoalesceEnv, defaultChatRoomRouteCoalesceWindow)
}

func chatRoomContinuationWindow() time.Duration {
	d := envDurationMS(chatRoomContinuationWindowEnv, 10*time.Minute)
	if d <= 0 {
		return 10 * time.Minute
	}
	return d
}

// roomRoutingPending reports whether the transient lightweight-routing wait
// state should be shown as "正在分配…". Pending state is stored on the room
// itself (never a hidden task) and expires defensively if a request crashes.
func roomRoutingPending(room db.ChatRoom) bool {
	if !room.RoutingStartedAt.Valid {
		return false
	}
	return time.Since(room.RoutingStartedAt.Time) < chatRoomRoutingPendingStaleAfter
}

// roomMemberOnlineAvailable reports whether a room member can receive a
// continued reply right now: the agent is active and its bound runtime is
// online. Availability never calls the model.
func (h *Handler) roomMemberOnlineAvailable(ctx context.Context, info roomMemberInfo) bool {
	if info.Agent.ArchivedAt.Valid || h.agentIsDuty(ctx, info.Agent.ID) {
		return false
	}
	if !info.Agent.RuntimeID.Valid {
		return false
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, info.Agent.RuntimeID)
	if err != nil {
		return false
	}
	return runtime.Status == "online"
}

// roomContinuationTarget returns the recent visible replier when it is still
// inside the continuation window and online. A leader fallback (or no reply
// yet) never establishes a continuation target.
func (h *Handler) roomContinuationTarget(ctx context.Context, room db.ChatRoom, infos []roomMemberInfo) (roomMemberInfo, bool) {
	if room.LastVisibleReplySource != roomContinuationSourceMember {
		return roomMemberInfo{}, false
	}
	if !room.LastVisibleReplyAgentID.Valid || !room.LastVisibleReplyAt.Valid {
		return roomMemberInfo{}, false
	}
	if time.Since(room.LastVisibleReplyAt.Time) > chatRoomContinuationWindow() {
		return roomMemberInfo{}, false
	}
	info, ok := roomMemberInfoByID(infos, room.LastVisibleReplyAgentID)
	if !ok {
		return roomMemberInfo{}, false
	}
	if !h.roomMemberOnlineAvailable(ctx, info) {
		return roomMemberInfo{}, false
	}
	return info, true
}

// buildChatRoomRouteRequest assembles the minimal structured request context
// for one lightweight runtime route call. It reuses the existing strict
// routing prompt so the model contract stays compatible with the old duty
// route task; only the room/membership scope is sent, never unrelated secrets.
func (h *Handler) buildChatRoomRouteRequest(
	ctx context.Context,
	room db.ChatRoom,
	infos []roomMemberInfo,
	triggerMsg db.ChatRoomMessage,
	duty chatRoomDutyAgentState,
	coalesced int,
) (protocol.ChatRoomRouteRequestPayload, error) {
	req := protocol.ChatRoomRouteRequestPayload{
		RequestID:       uuidToString(dbid.NewV7()),
		RuntimeID:       uuidToString(duty.Runtime.ID),
		WorkspaceID:     uuidToString(room.WorkspaceID),
		RoomID:          uuidToString(room.ID),
		Title:           room.Title,
		Instructions:    truncateRoomRunes(strings.TrimSpace(room.Instructions), chatRoomRoutePromptTextLimit),
		TriggerSequence: triggerMsg.Sequence,
		TriggerContent:  truncateRoomRunes(strings.TrimSpace(triggerMsg.Content), chatRoomRouteMessageTextLimit),
		CoalescedCount:  coalesced,
		Prompt:          chatRoomRoutingSystemPrompt + "\n\n" + h.buildRoomRoutingInstruction(ctx, room, infos, triggerMsg),
		Model:           strings.TrimSpace(duty.Agent.Model.String),
		// Leave a small network margin inside the server's wait budget so the
		// daemon's own timeout can report a structured error before the server
		// gives up and falls back to the leader.
		TimeoutMs: daemonRouteBudget().Milliseconds(),
	}
	leadID := uuidToString(room.LeadAgentID)
	for _, info := range infos {
		if len(req.Members) >= chatRoomRouteContextAgentsLimit {
			break
		}
		role := info.Member.Role
		isLeader := strings.EqualFold(uuidToString(info.Member.AgentID), leadID)
		if isLeader {
			role = "leader"
			req.LeadName = info.Agent.Name
		}
		desc := strings.TrimSpace(strings.Join([]string{info.Agent.Description, info.Agent.Instructions}, " / "))
		req.Members = append(req.Members, protocol.ChatRoomRouteMemberPayload{
			AgentID:     uuidToString(info.Member.AgentID),
			Name:        info.Agent.Name,
			Role:        role,
			Description: truncateRoomRunes(desc, chatRoomRoutePromptTextLimit),
			IsLeader:    isLeader,
		})
	}
	if msgs, err := h.Queries.ListChatRoomMessagesRecent(ctx, room.ID, chatRoomRouteHistoryMessages); err == nil {
		for _, m := range msgs {
			senderName := ""
			if m.SenderType == "member" {
				senderName = "大王"
			} else if m.SenderID.Valid {
				if agent, aerr := h.Queries.GetAgent(ctx, m.SenderID); aerr == nil {
					senderName = agent.Name
				}
			} else if m.SenderType == "system" {
				senderName = "系统"
			}
			req.RecentMessages = append(req.RecentMessages, protocol.ChatRoomRouteMessagePayload{
				Sequence:   m.Sequence,
				SenderType: m.SenderType,
				SenderName: senderName,
				Content:    truncateRoomRunes(strings.TrimSpace(m.Content), chatRoomRouteMessageTextLimit),
				Kind:       m.MessageKind,
			})
		}
	}
	if tasks, err := h.Queries.ListChatRoomTasks(ctx, room.ID, 30); err == nil {
		for _, t := range tasks {
			if service.IsInternalChatRoomKind(t.Kind) {
				continue
			}
			if t.State != "queued" && t.State != "running" && t.State != "paused" {
				continue
			}
			name := uuidToString(t.OwnerAgentID)
			if agent, aerr := h.Queries.GetAgent(ctx, t.OwnerAgentID); aerr == nil && agent.Name != "" {
				name = agent.Name
			}
			req.OpenTasks = append(req.OpenTasks, protocol.ChatRoomRouteOpenTaskPayload{
				OwnerAgentID: uuidToString(t.OwnerAgentID),
				OwnerName:    name,
				Kind:         t.Kind,
				State:        t.State,
			})
			if len(req.OpenTasks) >= 10 {
				break
			}
		}
	}
	return req, nil
}

// requestRoomRouteDecision performs one bounded lightweight runtime call and
// strictly parses its output. Every failure mode returns an error; callers
// convert that into the leader fallback.
func (h *Handler) requestRoomRouteDecision(
	ctx context.Context,
	room db.ChatRoom,
	infos []roomMemberInfo,
	triggerMsg db.ChatRoomMessage,
	duty chatRoomDutyAgentState,
	coalesced int,
) (roomRouteDecision, string, error) {
	if h.ChatRoomRouteCaller == nil {
		return roomRouteDecision{}, "route_unavailable", errors.New("chat room route caller unavailable")
	}
	req, err := h.buildChatRoomRouteRequest(ctx, room, infos, triggerMsg, duty, coalesced)
	if err != nil {
		return roomRouteDecision{}, "request_build_failed", err
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatRoomRouteWaitBudget())
	defer cancel()
	resp, err := h.ChatRoomRouteCaller.CallChatRoomRoute(callCtx, uuidToString(duty.Runtime.ID), req)
	if err != nil {
		reason := "rpc_error"
		if errors.Is(err, context.DeadlineExceeded) || callCtx.Err() != nil {
			reason = "timeout"
		}
		return roomRouteDecision{}, reason, err
	}
	if strings.TrimSpace(resp.Error) != "" {
		return roomRouteDecision{}, "runtime_error", errors.New(resp.Error)
	}
	output := strings.TrimSpace(resp.Output)
	if output == "" {
		return roomRouteDecision{}, "empty_output", errors.New("route output is empty")
	}
	decision, perr := parseRoomRouteDecision(output)
	if perr != nil {
		return roomRouteDecision{}, "invalid_output", perr
	}
	return decision, "", nil
}

// roomRouteState holds per-room coalescing batches behind a pointer field so
// Handler remains safe to copy in tests (no embedded mutex).
type roomRouteState struct {
	mu       sync.Mutex
	batches  map[string]*roomRouteBatch
	inflight map[string]int
	changed  chan struct{}
}

var roomRouteStateInitMu sync.Mutex

func newRoomRouteState() *roomRouteState {
	return &roomRouteState{
		batches:  make(map[string]*roomRouteBatch),
		inflight: make(map[string]int),
		changed:  make(chan struct{}),
	}
}

func (s *roomRouteState) notifyLocked() {
	if s.changed != nil {
		close(s.changed)
	}
	s.changed = make(chan struct{})
}

// beginRoomRouteAsync marks an asynchronous routing turn for roomID in flight
// and returns its completion callback. The count lets tests and shutdown
// checks wait for routing to settle without coupling the HTTP response to it.
func (h *Handler) beginRoomRouteAsync(roomID string) func() {
	state := h.roomRoutes()
	state.mu.Lock()
	if state.inflight == nil {
		state.inflight = make(map[string]int)
	}
	state.inflight[roomID]++
	state.notifyLocked()
	state.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			state.mu.Lock()
			if n := state.inflight[roomID]; n <= 1 {
				delete(state.inflight, roomID)
			} else {
				state.inflight[roomID] = n - 1
			}
			state.notifyLocked()
			state.mu.Unlock()
		})
	}
}

// waitRoomRouteIdle blocks until no asynchronous routing turn is active for
// roomID or ctx ends. Used by tests to observe post-send dispatch outcomes.
func (h *Handler) waitRoomRouteIdle(ctx context.Context, roomID string) error {
	for {
		state := h.roomRoutes()
		state.mu.Lock()
		pending := state.inflight[roomID] > 0
		changed := state.changed
		state.mu.Unlock()
		if !pending {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

const chatRoomRouteAsyncTimeout = 30 * time.Second

// startChatRoomRoutingAsync schedules routing after SendChatRoomMessage has
// already persisted the message and is about to write its 201 response. It
// never blocks or delays message delivery; failures are logged and, for live
// model routing, converted into the normal leader fallback inside the
// background turn.
func (h *Handler) startChatRoomRoutingAsync(
	room db.ChatRoom,
	msg db.ChatRoomMessage,
	userID pgtype.UUID,
	routeContent string,
	replyTo *db.ChatRoomMessage,
) {
	done := h.beginRoomRouteAsync(uuidToString(room.ID))
	go func() {
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), chatRoomRouteAsyncTimeout)
		defer cancel()
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("chat room route: async routing panicked", "room_id", uuidToString(room.ID), "panic", rec)
			}
		}()
		h.routeChatRoomMessageAsync(ctx, room, msg, userID, routeContent, replyTo)
	}()
}

// routeChatRoomMessageAsync runs the deterministic-first route resolver and
// dispatch after the send response. Rule-direct routes create their target
// tasks immediately; model routes go through routeRoomMessageWithRuntime,
// whose coalescing, pending indicator, timeout and fallback all stay inside
// this detached background turn.
func (h *Handler) routeChatRoomMessageAsync(
	ctx context.Context,
	room db.ChatRoom,
	msg db.ChatRoomMessage,
	userID pgtype.UUID,
	routeContent string,
	replyTo *db.ChatRoomMessage,
) {
	if fresh, err := h.Queries.GetChatRoom(ctx, room.ID); err == nil {
		room = fresh
	}
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		slog.Warn("chat room route: load members failed", "room_id", uuidToString(room.ID), "error", err)
		return
	}
	route, err := h.resolveRoomMessageRoute(ctx, room, members, routeContent, replyTo)
	if err != nil {
		slog.Warn("chat room route: resolve failed", "room_id", uuidToString(room.ID), "error", err)
		return
	}
	if route.Mode == "duty_route" {
		if _, rerr := h.routeRoomMessageWithRuntime(ctx, room, msg, userID); rerr != nil {
			slog.Warn("chat room route: runtime route failed", "room_id", uuidToString(room.ID), "error", rerr)
			h.fallbackRoomRouteToLeader(ctx, room, msg, userID)
		}
		return
	}
	created := h.dispatchRoomMessageTargetsWithFallbacks(ctx, room, msg, userID, route.Targets, route.Mode, route.Greeting, route.Fallbacks, route.FallbackReason)
	if len(created) > 0 {
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
}

func (h *Handler) roomRoutes() *roomRouteState {
	roomRouteStateInitMu.Lock()
	defer roomRouteStateInitMu.Unlock()
	if h.roomRouteState == nil {
		h.roomRouteState = newRoomRouteState()
	}
	return h.roomRouteState
}

// roomRouteBatch coalesces rapid unmentioned messages in one room so they
// share a single runtime route request and a single dispatch.
type roomRouteBatch struct {
	done        chan struct{}
	mu          sync.Mutex
	trigger     db.ChatRoomMessage
	coalesced   int
	requestedBy pgtype.UUID
	created     []db.ChatRoomTask
	err         error
}

// joinRoomRouteBatch attaches msg to an in-flight/coalescing batch for the
// room or creates a new batch. owner reports whether the caller must execute
// the batch. New messages arriving while the RPC is already in flight share
// its result instead of making a second model call.
func (h *Handler) joinRoomRouteBatch(roomID string, msg db.ChatRoomMessage, requestedBy pgtype.UUID) (batch *roomRouteBatch, owner bool) {
	state := h.roomRoutes()
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.batches == nil {
		state.batches = make(map[string]*roomRouteBatch)
	}
	if existing, ok := state.batches[roomID]; ok {
		existing.mu.Lock()
		if msg.Sequence > existing.trigger.Sequence {
			existing.trigger = msg
		}
		existing.coalesced++
		existing.mu.Unlock()
		return existing, false
	}
	batch = &roomRouteBatch{
		done:        make(chan struct{}),
		trigger:     msg,
		coalesced:   1,
		requestedBy: requestedBy,
	}
	state.batches[roomID] = batch
	return batch, true
}

func (h *Handler) finishRoomRouteBatch(roomID string, batch *roomRouteBatch, created []db.ChatRoomTask, err error) {
	batch.mu.Lock()
	batch.created = created
	batch.err = err
	batch.mu.Unlock()
	state := h.roomRoutes()
	state.mu.Lock()
	if state.batches[roomID] == batch {
		delete(state.batches, roomID)
	}
	state.mu.Unlock()
	close(batch.done)
}

func (h *Handler) setRoomRoutingPending(ctx context.Context, room db.ChatRoom) func() {
	now := time.Now()
	if err := h.Queries.SetChatRoomRoutingStartedAt(ctx, room.ID, pgtype.Timestamptz{Time: now, Valid: true}); err != nil {
		slog.Warn("chat room route: set pending state failed", "room_id", uuidToString(room.ID), "error", err)
	}
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			clearCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := h.Queries.ClearChatRoomRoutingStartedAt(clearCtx, room.ID); err != nil {
				slog.Warn("chat room route: clear pending state failed", "room_id", uuidToString(room.ID), "error", err)
			}
			h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
				"room_id": uuidToString(room.ID),
			})
		})
	}
}

// routeRoomMessageWithRuntime handles one message that needs model-assisted
// routing: coalesce rapid sends, set the transient assigning state, ask the
// online duty runtime once over its existing WS connection, apply the strict
// decision, and always clear the pending state. It creates no hidden route
// task; any failure falls back to the room leader.
func (h *Handler) routeRoomMessageWithRuntime(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requestedBy pgtype.UUID,
) (created []db.ChatRoomTask, routeErr error) {
	batch, owner := h.joinRoomRouteBatch(uuidToString(room.ID), triggerMsg, requestedBy)
	if !owner {
		select {
		case <-batch.done:
			batch.mu.Lock()
			defer batch.mu.Unlock()
			return batch.created, batch.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// Detach from the first HTTP request so a client disconnect never strands
	// joined callers; bound the whole batch by the delivery budget.
	workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatRoomRouteWaitBudget()+chatRoomRouteCoalesceWindow()+10*time.Second)
	defer cancel()

	clearPending := h.setRoomRoutingPending(workCtx, room)
	defer func() {
		clearPending()
		h.finishRoomRouteBatch(uuidToString(room.ID), batch, created, routeErr)
	}()

	if window := chatRoomRouteCoalesceWindow(); window > 0 {
		timer := time.NewTimer(window)
		select {
		case <-timer.C:
		case <-workCtx.Done():
			timer.Stop()
		}
	}
	batch.mu.Lock()
	trigger := batch.trigger
	coalesced := batch.coalesced
	requester := batch.requestedBy
	batch.mu.Unlock()
	if !requester.Valid {
		requester = requestedBy
	}
	if !trigger.ID.Valid {
		trigger = triggerMsg
	}

	members, err := h.Queries.ListChatRoomMembers(workCtx, room.ID)
	if err != nil {
		routeErr = err
		created = h.fallbackRoomRouteToLeader(workCtx, room, trigger, requester)
		return created, nil
	}
	infos := h.availableRoomMemberInfos(workCtx, members)
	duty, derr := h.resolveChatRoomDutyAgent(workCtx, room.WorkspaceID)
	if derr != nil || !duty.Config.Enabled || !duty.Available || !dutyRouteRPCSupported(duty) {
		created = h.fallbackRoomRouteToLeader(workCtx, room, trigger, requester)
		return created, nil
	}
	decision, reason, rerr := h.requestRoomRouteDecision(workCtx, room, infos, trigger, duty, coalesced)
	if rerr != nil {
		slog.Warn("chat room route: lightweight runtime route failed, falling back to leader",
			"room_id", uuidToString(room.ID), "runtime_id", uuidToString(duty.Runtime.ID), "reason", reason, "error", rerr)
		created = h.fallbackRoomRouteToLeader(workCtx, room, trigger, requester)
		return created, nil
	}
	created, fellBack := h.applyRoomRouteDecision(workCtx, room, trigger, requester, infos, decision)
	if fellBack {
		slog.Warn("chat room route: decision could not be applied, falling back to leader",
			"room_id", uuidToString(room.ID), "action", decision.Action)
	}
	return created, nil
}

// dutyRouteRPCSupported requires the runtime's advertised capability for the
// lightweight route request. Old runtimes (including 0.13.0) do not advertise
// it and therefore go straight to the leader fallback without waiting.
func dutyRouteRPCSupported(duty chatRoomDutyAgentState) bool {
	return duty.HasRuntime && runtimeSupportsChatRoomRouteRPC(duty.Runtime.Metadata)
}

// fallbackRoomRouteToLeader always creates a visible leader root task,
// records fallback metadata, and emits the list-changed signal so "XX 正在输入…"
// appears. It is the single safety net for every routing failure path.
func (h *Handler) fallbackRoomRouteToLeader(ctx context.Context, room db.ChatRoom, triggerMsg db.ChatRoomMessage, requestedBy pgtype.UUID) []db.ChatRoomTask {
	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return nil
	}
	route := h.roomLeaderFallbackRoute(ctx, room, members)
	if len(route.Targets) == 0 {
		return nil
	}
	created := h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, route.Targets, "leader_fallback", false)
	if len(created) > 0 {
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	return created
}

// applyRoomRouteDecision materializes a strict route decision. Reminder
// decisions keep the DAWE-97 unified flow (ChatWakeupService + confirmation
// card). Unknown members, empty targets, unsupported actions, or dispatch
// failures fall back to the leader; fellBack reports whether that happened.
func (h *Handler) applyRoomRouteDecision(
	ctx context.Context,
	room db.ChatRoom,
	triggerMsg db.ChatRoomMessage,
	requestedBy pgtype.UUID,
	infos []roomMemberInfo,
	decision roomRouteDecision,
) (created []db.ChatRoomTask, fellBack bool) {
	publish := func() {
		h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID),
		})
	}
	fallback := func() ([]db.ChatRoomTask, bool) {
		return h.fallbackRoomRouteToLeader(ctx, room, triggerMsg, requestedBy), true
	}
	switch decision.Action {
	case "remind":
		if decision.Reminder == nil {
			return fallback()
		}
		if _, _, _, err := h.createRoomReminderFromRoute(ctx, room, triggerMsg, requestedBy, *decision.Reminder); err != nil {
			slog.Warn("chat room route: create reminder failed", "room_id", uuidToString(room.ID), "error", err)
			return fallback()
		}
		publish()
		return nil, false
	case "continue":
		if owner, ok := roomLatestTaskOwner(ctx, h, room, infos); ok {
			created = h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{owner}, "route_continue", false)
			if len(created) > 0 {
				publish()
				return created, false
			}
		}
		return fallback()
	case "leader":
		if info, ok := roomLeaderInfo(infos, room); ok {
			created = h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, []roomMemberInfo{info}, "route_leader", false)
			if len(created) > 0 {
				publish()
				return created, false
			}
		}
		return fallback()
	case "reply":
		var targets []roomMemberInfo
		seen := map[string]bool{}
		for _, token := range decision.Agents {
			info, ok := resolveRoomRouteAgent(token, infos)
			if !ok {
				return fallback()
			}
			key := uuidToString(info.Member.AgentID)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, info)
		}
		if len(targets) == 0 || len(targets) > chatRoomRouteMaxTargets {
			return fallback()
		}
		created = h.dispatchRoomMessageTargets(ctx, room, triggerMsg, requestedBy, targets, "route_auto", false)
		if len(created) == 0 {
			return fallback()
		}
		publish()
		return created, false
	default:
		return fallback()
	}
}
