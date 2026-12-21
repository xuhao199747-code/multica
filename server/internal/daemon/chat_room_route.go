package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const defaultChatRoomRouteTimeout = 4 * time.Second

// handleChatRoomRouteRequest answers one server→daemon lightweight routing
// request. It runs the one-shot model call in the caller's goroutine and
// sends exactly one correlated response; no task-row, queue entry, or local
// directory lock is created. Failures return an Error in the response so the
// server can fall back to the room leader.
func (d *Daemon) handleChatRoomRouteRequest(req protocol.ChatRoomRouteRequestPayload, send func([]byte) bool) {
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultChatRoomRouteTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	resp := protocol.ChatRoomRouteResponsePayload{
		RequestID: req.RequestID,
		RuntimeID: req.RuntimeID,
	}
	output, err := d.executeChatRoomRoute(ctx, req)
	if err != nil {
		resp.Error = err.Error()
	} else {
		resp.Output = output
	}
	frame, merr := json.Marshal(protocol.Message{
		Type:    protocol.EventDaemonChatRoomRouteResponse,
		Payload: marshalRaw(resp),
	})
	if merr != nil {
		d.logger.Debug("chat room route response marshal failed", "error", merr)
		return
	}
	if !send(frame) {
		d.logger.Warn("chat room route response dropped: websocket writer unavailable",
			"request_id", req.RequestID, "runtime_id", req.RuntimeID)
	}
}

func (d *Daemon) executeChatRoomRoute(ctx context.Context, req protocol.ChatRoomRouteRequestPayload) (string, error) {
	if d.chatRoomRouteFn != nil {
		return d.chatRoomRouteFn(ctx, req)
	}
	return d.runChatRoomRouteModel(ctx, req)
}

// runChatRoomRouteModel invokes the runtime's configured provider once with
// the server-built strict routing prompt. It deliberately skips all task
// preparation: a temporary working directory, tools disabled, no MCP/CLI
// environment, and no session resume. This keeps the hop lightweight enough
// to fit the server's short wait budget.
func (d *Daemon) runChatRoomRouteModel(ctx context.Context, req protocol.ChatRoomRouteRequestPayload) (string, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return "", errors.New("route prompt is empty")
	}
	d.mu.Lock()
	rt, tracked := d.runtimeIndex[req.RuntimeID]
	d.mu.Unlock()
	if !tracked {
		return "", fmt.Errorf("runtime %s is not tracked", req.RuntimeID)
	}
	provider := rt.Provider
	if !supportsInternalDutyProvider(provider) {
		return "", fmt.Errorf("provider %q does not support lightweight routing", provider)
	}
	entry, ok := d.agents()[provider]
	var profileFixedArgs []string
	var resolvedVersion string
	usesCustomProfile := false
	if customSpec, isCustom := d.customProfileLaunchForRuntime(req.RuntimeID); isCustom {
		entry.Path = customSpec.path
		profileFixedArgs = append([]string(nil), customSpec.fixedArgs...)
		resolvedVersion = customSpec.version
		usesCustomProfile = true
	} else if !ok {
		return "", fmt.Errorf("no agent configured for provider %q", provider)
	} else {
		resolvedVersion = d.agentVersion(provider)
	}
	if strings.TrimSpace(entry.Path) == "" {
		return "", fmt.Errorf("provider %q executable is unavailable", provider)
	}
	workDir, err := os.MkdirTemp("", "multica-room-route-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(workDir)

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = strings.TrimSpace(entry.Model)
	}
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultChatRoomRouteTimeout
	}
	backendConfig := agent.Config{
		ExecutablePath: entry.Path,
		LaunchPrefix:   profileFixedArgs,
		CLIVersion:     resolvedVersion,
		Logger:         d.logger,
		RuntimeID:      req.RuntimeID,
		DaemonVersion:  d.cfg.CLIVersion,
		BuiltinRuntime: !usesCustomProfile,
	}
	backend, err := agent.ResolveBackend(provider, backendConfig)
	if err != nil {
		return "", fmt.Errorf("create route backend: %w", err)
	}
	opts := agent.ExecOptions{
		Cwd:          workDir,
		Model:        model,
		Timeout:      timeout,
		MaxTurns:     1,
		DisableTools: true,
	}
	session, err := backend.Execute(ctx, prompt, opts)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case msg, ok := <-session.Messages:
			if !ok {
				session.Messages = nil
				continue
			}
			if msg.Type == agent.MessageText {
				text.WriteString(msg.Content)
			}
		case res, ok := <-session.Result:
			if !ok {
				return "", errors.New("route backend ended without a result")
			}
			if out := strings.TrimSpace(res.Output); out != "" {
				return out, nil
			}
			if res.Error != "" {
				return "", errors.New(res.Error)
			}
			if out := strings.TrimSpace(text.String()); out != "" {
				return out, nil
			}
			return "", fmt.Errorf("route backend returned empty output (status=%s)", res.Status)
		}
	}
}
