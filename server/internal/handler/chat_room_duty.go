package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	chatRoomDutyAgentSettingKey = "chat_room_duty_agent_id"
	chatRoomDutyEnabledKey      = "chat_room_duty_agent_enabled"
)

// chatRoomDutyConfig is stored inside workspace.settings. Only the dedicated
// duty-agent endpoint writes these keys; the generic workspace update path
// leaves them untouched unless a client explicitly includes them.
type chatRoomDutyConfig struct {
	AgentID string `json:"agent_id"`
	Enabled bool   `json:"enabled"`
}

type chatRoomDutyAgentState struct {
	Config        chatRoomDutyConfig
	WorkspaceID   pgtype.UUID
	HasAgent      bool
	HasRuntime    bool
	Agent         db.Agent
	Runtime       db.AgentRuntime
	RuntimeOnline bool
	SupportsDuty  bool
	Available     bool
	Reason        string
}

type ChatRoomDutyBindingResponse struct {
	AgentID       string `json:"agent_id"`
	AgentName     string `json:"agent_name"`
	RuntimeID     string `json:"runtime_id"`
	RuntimeName   string `json:"runtime_name"`
	RuntimeStatus string `json:"runtime_status"`
	RuntimeOnline bool   `json:"runtime_online"`
	RuntimeBusy   bool   `json:"runtime_busy"`
	SupportsDuty  bool   `json:"supports_duty"`
	Available     bool   `json:"available"`
	Selected      bool   `json:"selected"`
}

type ChatRoomDutyAgentResponse struct {
	AgentID            string                        `json:"agent_id"`
	AgentName          string                        `json:"agent_name"`
	IsDutyAgent        bool                          `json:"is_duty_agent"`
	Enabled            bool                          `json:"enabled"`
	RuntimeID          string                        `json:"runtime_id"`
	RuntimeName        string                        `json:"runtime_name"`
	RuntimeStatus      string                        `json:"runtime_status"`
	RuntimeOnline      bool                          `json:"runtime_online"`
	RuntimeBusy        bool                          `json:"runtime_busy"`
	AgentActiveTasks   int64                         `json:"agent_active_tasks"`
	RuntimeActiveTasks int64                         `json:"runtime_active_tasks"`
	SupportsDuty       bool                          `json:"supports_duty"`
	Available          bool                          `json:"available"`
	FallbackReason     string                        `json:"fallback_reason,omitempty"`
	Bindings           []ChatRoomDutyBindingResponse `json:"bindings"`
}

func parseChatRoomDutyConfig(raw []byte) chatRoomDutyConfig {
	if len(raw) == 0 {
		return chatRoomDutyConfig{}
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		return chatRoomDutyConfig{}
	}
	agentID, _ := settings[chatRoomDutyAgentSettingKey].(string)
	enabled, _ := settings[chatRoomDutyEnabledKey].(bool)
	return chatRoomDutyConfig{AgentID: strings.TrimSpace(agentID), Enabled: enabled}
}

// preserveChatRoomDutySettings keeps the dedicated duty-agent keys owned by
// the duty-agent endpoint when the generic workspace settings endpoint
// rewrites the settings object. Incoming copies of those keys are ignored so
// this path can neither silently clear nor bypass validation.
func preserveChatRoomDutySettings(incoming map[string]any, stored map[string]any) {
	delete(incoming, chatRoomDutyAgentSettingKey)
	delete(incoming, chatRoomDutyEnabledKey)
	if stored == nil {
		return
	}
	if v, ok := stored[chatRoomDutyAgentSettingKey]; ok {
		incoming[chatRoomDutyAgentSettingKey] = v
	}
	if v, ok := stored[chatRoomDutyEnabledKey]; ok {
		incoming[chatRoomDutyEnabledKey] = v
	}
}

// resolveChatRoomDutyAgent resolves the workspace duty agent and the current
// availability of the runtime that must execute its hidden tasks. It never
// errors for a disabled/unset config; only a database read failure does.
func (h *Handler) resolveChatRoomDutyAgent(ctx context.Context, workspaceID pgtype.UUID) (chatRoomDutyAgentState, error) {
	state := chatRoomDutyAgentState{WorkspaceID: workspaceID}
	if !workspaceID.Valid {
		state.Reason = "no_agent"
		return state, nil
	}
	ws, err := h.Queries.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return state, err
	}
	state.Config = parseChatRoomDutyConfig(ws.Settings)
	if state.Config.AgentID == "" {
		state.Reason = "no_agent"
		return state, nil
	}
	agentUUID, err := util.ParseUUID(state.Config.AgentID)
	if err != nil {
		state.Reason = "agent_unavailable"
		return state, nil
	}
	agent, err := h.Queries.GetAgent(ctx, agentUUID)
	if err != nil || agent.WorkspaceID != workspaceID || agent.ArchivedAt.Valid {
		state.Reason = "agent_unavailable"
		return state, nil
	}
	state.Agent = agent
	state.HasAgent = true
	if !agent.RuntimeID.Valid {
		state.Reason = "no_runtime"
		return state, nil
	}
	binding, berr := h.Queries.GetDutyAgentBinding(ctx, agent.ID)
	if berr != nil || binding.WorkspaceID != workspaceID || binding.RuntimeID != agent.RuntimeID {
		state.Reason = "agent_unavailable"
		return state, nil
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, agent.RuntimeID)
	if err != nil || runtime.WorkspaceID != workspaceID {
		state.Reason = "no_runtime"
		return state, nil
	}
	state.Runtime = runtime
	state.HasRuntime = true
	state.RuntimeOnline = runtime.Status == "online"
	state.SupportsDuty = runtimeSupportsChatRoomDuty(runtime.Metadata) && dutyProviderSupported(runtime.Provider)
	switch {
	case !state.Config.Enabled:
		state.Reason = "disabled"
	case !state.SupportsDuty:
		state.Reason = "unsupported_runtime"
	case !state.RuntimeOnline:
		state.Reason = "offline"
	default:
		state.Reason = ""
		state.Available = true
	}
	return state, nil
}

func (h *Handler) chatRoomDutyStatusResponse(ctx context.Context, state chatRoomDutyAgentState) ChatRoomDutyAgentResponse {
	resp := ChatRoomDutyAgentResponse{
		AgentID:        state.Config.AgentID,
		IsDutyAgent:    state.HasAgent,
		Enabled:        state.Config.Enabled,
		SupportsDuty:   state.SupportsDuty,
		Available:      state.Available,
		FallbackReason: state.Reason,
		RuntimeOnline:  state.RuntimeOnline,
		Bindings:       []ChatRoomDutyBindingResponse{},
	}
	if state.HasAgent {
		resp.AgentName = state.Agent.Name
		if active, err := h.Queries.CountRunningTasks(ctx, state.Agent.ID); err == nil {
			resp.AgentActiveTasks = active
			resp.RuntimeBusy = active > 0
		}
	}
	if state.HasRuntime {
		resp.RuntimeID = uuidToString(state.Runtime.ID)
		resp.RuntimeName = state.Runtime.Name
		if strings.TrimSpace(state.Runtime.CustomName.String) != "" {
			resp.RuntimeName = state.Runtime.CustomName.String
		}
		resp.RuntimeStatus = state.Runtime.Status
		if active, err := h.Queries.CountActiveTasksByRuntime(ctx, state.Runtime.ID); err == nil {
			resp.RuntimeActiveTasks = active
			if active > 0 {
				resp.RuntimeBusy = true
			}
		}
	}
	if state.WorkspaceID.Valid {
		if bindings, berr := h.Queries.ListDutyAgentBindingsByWorkspace(ctx, state.WorkspaceID); berr == nil {
			for _, b := range bindings {
				item := ChatRoomDutyBindingResponse{
					AgentID:   uuidToString(b.AgentID),
					RuntimeID: uuidToString(b.RuntimeID),
					Selected:  state.HasAgent && b.AgentID == state.Agent.ID,
				}
				if agent, aerr := h.Queries.GetAgent(ctx, b.AgentID); aerr == nil {
					item.AgentName = agent.Name
				}
				if runtime, rerr := h.Queries.GetAgentRuntime(ctx, b.RuntimeID); rerr == nil {
					item.RuntimeStatus = runtime.Status
					item.RuntimeOnline = runtime.Status == "online"
					item.RuntimeName = runtime.Name
					if strings.TrimSpace(runtime.CustomName.String) != "" {
						item.RuntimeName = runtime.CustomName.String
					}
					item.SupportsDuty = runtimeSupportsChatRoomDuty(runtime.Metadata) && dutyProviderSupported(runtime.Provider)
					item.Available = item.RuntimeOnline && item.SupportsDuty
					if active, cerr := h.Queries.CountActiveTasksByRuntime(ctx, runtime.ID); cerr == nil && active > 0 {
						item.RuntimeBusy = true
					}
				}
				resp.Bindings = append(resp.Bindings, item)
			}
		}
	}
	return resp
}

// GetChatRoomDutyAgent returns the workspace duty-agent configuration and live
// runtime status. Readable by any workspace member (the settings page shows
// current status); writes are owner/admin only.
func (h *Handler) GetChatRoomDutyAgent(w http.ResponseWriter, r *http.Request) {
	wsID := workspaceIDFromURL(r, "id")
	if wsID == "" {
		wsID = chi.URLParam(r, "id")
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, wsID, "workspace id")
	if !ok {
		return
	}
	if _, ok := h.requireWorkspaceMember(w, r, wsID, "workspace not found"); !ok {
		return
	}
	state, err := h.resolveChatRoomDutyAgent(r.Context(), wsUUID)
	if err != nil {
		slog.Warn("get chat room duty agent failed", "workspace_id", wsID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load chat room duty agent")
		return
	}
	writeJSON(w, http.StatusOK, h.chatRoomDutyStatusResponse(r.Context(), state))
}

type UpdateChatRoomDutyAgentRequest struct {
	AgentID string `json:"agent_id"`
	Enabled *bool  `json:"enabled"`
}

// UpdateChatRoomDutyAgent saves the workspace duty-agent selection. The agent
// must belong to this workspace, be active, and be bound to a runtime that
// advertises chat-room-duty-v1. Offline runtimes may be saved (with a visible
// fallback warning in the UI); the server still falls back to the leader while
// the runtime is offline.
func (h *Handler) UpdateChatRoomDutyAgent(w http.ResponseWriter, r *http.Request) {
	wsID := workspaceIDFromURL(r, "id")
	if wsID == "" {
		wsID = chi.URLParam(r, "id")
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, wsID, "workspace id")
	if !ok {
		return
	}
	if _, ok := h.requireWorkspaceRole(w, r, wsID, "workspace not found", "owner", "admin"); !ok {
		return
	}
	var req UpdateChatRoomDutyAgentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	agentID := strings.TrimSpace(req.AgentID)
	enabled := req.Enabled != nil && *req.Enabled
	if agentID == "" {
		enabled = false
	}
	if agentID != "" {
		agentUUID, err := util.ParseUUID(agentID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid agent_id")
			return
		}
		agent, err := h.Queries.GetAgent(r.Context(), agentUUID)
		if err != nil || agent.WorkspaceID != wsUUID || agent.ArchivedAt.Valid {
			writeError(w, http.StatusBadRequest, "agent must be an active agent in this workspace")
			return
		}
		if !agent.RuntimeID.Valid {
			writeError(w, http.StatusBadRequest, "agent must be bound to a runtime")
			return
		}
		runtime, err := h.Queries.GetAgentRuntime(r.Context(), agent.RuntimeID)
		if err != nil || runtime.WorkspaceID != wsUUID {
			writeError(w, http.StatusBadRequest, "agent runtime is not available in this workspace")
			return
		}
		if !runtimeSupportsChatRoomDuty(runtime.Metadata) || !dutyProviderSupported(runtime.Provider) {
			writeError(w, http.StatusBadRequest, "agent runtime does not support chat-room-duty-isolated-v1; update the runtime first")
			return
		}
		agentID = uuidToString(agent.ID)
	}
	if err := func() error {
		tx, err := h.TxStarter.Begin(r.Context())
		if err != nil {
			return err
		}
		defer tx.Rollback(r.Context())
		qtx := h.Queries.WithTx(tx)
		if err := qtx.SetWorkspaceChatRoomDutyAgent(r.Context(), wsUUID, agentID, enabled); err != nil {
			return err
		}
		return tx.Commit(r.Context())
	}(); err != nil {
		if isUniqueViolation(err) {
			writeError(w, http.StatusConflict, "this runtime is already bound to another duty agent")
			return
		}
		slog.Warn("update chat room duty agent failed", "workspace_id", wsID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to update chat room duty agent")
		return
	}
	if ws, err := h.Queries.GetWorkspace(r.Context(), wsUUID); err == nil {
		h.publish(protocol.EventWorkspaceUpdated, uuidToString(ws.ID), "member", requestUserID(r), map[string]any{"workspace": h.workspaceToResponse(ws)})
	}
	state, err := h.resolveChatRoomDutyAgent(r.Context(), wsUUID)
	if err != nil {
		slog.Warn("reload chat room duty agent failed", "workspace_id", wsID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to reload chat room duty agent")
		return
	}
	writeJSON(w, http.StatusOK, h.chatRoomDutyStatusResponse(r.Context(), state))
}
