package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// seedChatModelSettingsAgent creates an agent bound to a claude-shaped runtime
// so thinking_level validation accepts real effort tokens. The shared handler
// test runtime uses a placeholder provider that intentionally has no thinking
// control, which cannot exercise the picker path.
func seedChatModelSettingsAgent(t *testing.T, name string) (agentID, runtimeID string) {
	t.Helper()
	runtimeID = dbfx.Runtime(t, name+" Runtime", testutil.Cols{"provider": "claude"})
	agentID = dbfx.Agent(t, name, runtimeID, testutil.Cols{
		"visibility":      "workspace",
		"permission_mode": "public_to",
		"instructions":    "",
		"custom_env":      testutil.Raw("'{}'::jsonb"),
		"custom_args":     testutil.Raw("'[]'::jsonb"),
	})
	dbfx.Exec(t, `
		INSERT INTO agent_invocation_target (agent_id, target_type, target_id)
		VALUES ($1, 'workspace', $2)
		ON CONFLICT (agent_id, target_type, target_id) DO NOTHING
	`, agentID, testWorkspaceID)
	return agentID, runtimeID
}

func callChatSessionHandler(t *testing.T, method, path, sessionID string, body map[string]any, fn func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == nil {
		req = newRequest(method, path, nil)
	} else {
		req = newRequest(method, path, body)
	}
	if sessionID != "" {
		req = withURLParam(req, "sessionId", sessionID)
	}
	req = withChatTestWorkspaceCtx(t, req)
	w := httptest.NewRecorder()
	fn(w, req)
	return w
}

func TestCreateChatSession_ModelSettings(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	agentID, _ := seedChatModelSettingsAgent(t, "ChatModelCreateAgent")

	// Default: both overrides are null (inherit the agent's settings).
	w := callChatSessionHandler(t, "POST", "/api/chat/sessions", "", map[string]any{
		"agent_id": agentID,
	}, testHandler.CreateChatSession)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateChatSession default: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var defaultSession ChatSessionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &defaultSession); err != nil {
		t.Fatalf("decode default session: %v", err)
	}
	if defaultSession.Model != nil || defaultSession.ThinkingLevel != nil {
		t.Fatalf("default session overrides: model=%v thinking=%v, want nil/nil", defaultSession.Model, defaultSession.ThinkingLevel)
	}

	// Explicit selection captured on the create path for a brand-new chat.
	w = callChatSessionHandler(t, "POST", "/api/chat/sessions", "", map[string]any{
		"agent_id":       agentID,
		"model":          "claude-sonnet-4-6",
		"thinking_level": "high",
	}, testHandler.CreateChatSession)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateChatSession with settings: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var created ChatSessionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created session: %v", err)
	}
	if created.Model == nil || *created.Model != "claude-sonnet-4-6" {
		t.Fatalf("created model = %v, want claude-sonnet-4-6", created.Model)
	}
	if created.ThinkingLevel == nil || *created.ThinkingLevel != "high" {
		t.Fatalf("created thinking_level = %v, want high", created.ThinkingLevel)
	}
	// List payloads carry the same per-chat settings so reopening a session
	// restores the picker without an extra round trip.
	session, err := testHandler.Queries.GetChatSession(context.Background(), parseUUID(created.ID))
	if err != nil {
		t.Fatalf("GetChatSession: %v", err)
	}
	if !session.Model.Valid || session.Model.String != "claude-sonnet-4-6" ||
		!session.ThinkingLevel.Valid || session.ThinkingLevel.String != "high" {
		t.Fatalf("persisted settings = model=%v thinking=%v", session.Model, session.ThinkingLevel)
	}
}

func TestUpdateChatSession_ModelSettings(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	agentID, _ := seedChatModelSettingsAgent(t, "ChatModelUpdateAgent")
	sessionID := createHandlerTestChatSession(t, agentID)

	patch := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return callChatSessionHandler(t, "PATCH", "/api/chat/sessions/"+sessionID, sessionID, body, testHandler.UpdateChatSession)
	}

	// Set model + reasoning effort in one request.
	w := patch(map[string]any{"model": "claude-opus-5", "thinking_level": "high"})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH settings: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var updated ChatSessionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated session: %v", err)
	}
	if updated.Model == nil || *updated.Model != "claude-opus-5" ||
		updated.ThinkingLevel == nil || *updated.ThinkingLevel != "high" {
		t.Fatalf("updated settings = model=%v thinking=%v", updated.Model, updated.ThinkingLevel)
	}

	// Explicit "" thinking_level means "follow the CLI's own config" and must
	// stay distinct from null (inherit the agent's level).
	w = patch(map[string]any{"thinking_level": ""})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH empty thinking_level: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var clearedLevel ChatSessionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &clearedLevel); err != nil {
		t.Fatalf("decode cleared level: %v", err)
	}
	if clearedLevel.ThinkingLevel == nil || *clearedLevel.ThinkingLevel != "" {
		t.Fatalf("explicit empty thinking_level = %v, want pointer to empty string", clearedLevel.ThinkingLevel)
	}
	if clearedLevel.Model == nil || *clearedLevel.Model != "claude-opus-5" {
		t.Fatalf("model should be preserved when only thinking_level changes, got %v", clearedLevel.Model)
	}

	// JSON null clears the override: the session inherits the agent again.
	w = patch(map[string]any{"model": nil})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH null model: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var inherited ChatSessionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &inherited); err != nil {
		t.Fatalf("decode inherited session: %v", err)
	}
	if inherited.Model != nil {
		t.Fatalf("null model should inherit agent, got %v", *inherited.Model)
	}
	if inherited.ThinkingLevel == nil || *inherited.ThinkingLevel != "" {
		t.Fatalf("thinking_level should remain explicit empty, got %v", inherited.ThinkingLevel)
	}

	// Invalid effort token is rejected before anything is written.
	w = patch(map[string]any{"thinking_level": "definitely-not-a-level"})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PATCH invalid thinking_level: expected 400, got %d: %s", w.Code, w.Body.String())
	}

	// Mixed field groups are rejected just like the existing title/project check.
	w = patch(map[string]any{"title": "Renamed", "model": "claude-sonnet-4-6"})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PATCH mixed fields: expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

// TestClaimTaskByRuntime_ChatModelSettingsOverridesAgent pins the web-chat
// execution path: a session-scoped model/thinking override must reach the
// daemon claim payload without mutating the bound agent's row.
func TestClaimTaskByRuntime_ChatModelSettingsOverridesAgent(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	agentID, runtimeID := seedChatModelSettingsAgent(t, "ChatModelClaimAgent")
	sessionID := createHandlerTestChatSession(t, agentID)

	if _, err := testPool.Exec(ctx, `
		UPDATE chat_session SET model = 'claude-opus-5', thinking_level = 'high'
		WHERE id = $1
	`, sessionID); err != nil {
		t.Fatalf("seed chat_session settings: %v", err)
	}
	var taskID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, status, priority, chat_session_id
		) VALUES ($1, $2, 'queued', 1000, $3)
		RETURNING id
	`, agentID, runtimeID, sessionID).Scan(&taskID); err != nil {
		t.Fatalf("create chat task: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, taskID)
	})

	w := httptest.NewRecorder()
	req := newOwnerDaemonRequest(
		http.MethodPost,
		"/api/daemon/runtimes/"+runtimeID+"/claim",
		nil,
	)
	req = withURLParam(req, "runtimeId", runtimeID)
	testHandler.ClaimTaskByRuntime(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ClaimTaskByRuntime: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		Task *struct {
			ID    string `json:"id"`
			Agent *struct {
				Model         string `json:"model"`
				ThinkingLevel string `json:"thinking_level"`
			} `json:"agent"`
		} `json:"task"`
	}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("decode claim response: %v", err)
	}
	if response.Task == nil || response.Task.ID != taskID || response.Task.Agent == nil {
		t.Fatalf("claimed task = %+v, want task %s with agent payload", response.Task, taskID)
	}
	if response.Task.Agent.Model != "claude-opus-5" {
		t.Fatalf("claim agent model = %q, want session override claude-opus-5", response.Task.Agent.Model)
	}
	if response.Task.Agent.ThinkingLevel != "high" {
		t.Fatalf("claim agent thinking_level = %q, want session override high", response.Task.Agent.ThinkingLevel)
	}
	// The bound agent's persisted row stays untouched by the chat override.
	var agentModel, agentThinking *string
	if err := testPool.QueryRow(ctx, `SELECT model, thinking_level FROM agent WHERE id = $1`, agentID).Scan(&agentModel, &agentThinking); err != nil {
		t.Fatalf("read agent defaults: %v", err)
	}
	if agentModel != nil || agentThinking != nil {
		t.Fatalf("agent defaults mutated by chat override: model=%v thinking=%v", agentModel, agentThinking)
	}
}
