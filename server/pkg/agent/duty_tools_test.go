package agent

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestBuildClaudeArgsDisableToolsForDuty(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	args := buildClaudeArgs(ExecOptions{DisableTools: true}, logger)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--tools  --strict-mcp-config --mcp-config") {
		t.Fatalf("claude duty args do not disable tools/MCP: %v", args)
	}
	if !strings.Contains(joined, `{"mcpServers":{}}`) {
		t.Fatalf("claude duty args missing empty MCP config: %v", args)
	}
}
