package provider

import (
	"log/slog"
	"net"
	"net/http"
)

// claudeSubMCPLogCallArrived logs one tools/call arrival with the tool-use id
// the CLI tagged it with, the tool name and the MCP session it arrived on.
func claudeSubMCPLogCallArrived(id, tool, sessionID string) {
	slog.Debug("claude_subscription mcp tools/call arrived", "tool_use_id", id, "tool", tool, "mcp_session_id", sessionID)
}

// claudeSubMCPLogCallExited logs how one tools/call handler ended. branch names
// the outcome the handler returned: result, cancelled-waiter, stale-gen,
// ctx-done, closed, replay, retired or missing-id.
func claudeSubMCPLogCallExited(id, branch string) {
	slog.Debug("claude_subscription mcp tools/call exited", "tool_use_id", id, "branch", branch)
}

// claudeSubMCPLogConnState logs HTTP connection state changes of the host's
// loopback server, so a client that drops its transport mid tool call shows in
// the debug timeline.
func claudeSubMCPLogConnState(conn net.Conn, state http.ConnState) {
	remote := ""
	if conn != nil && conn.RemoteAddr() != nil {
		remote = conn.RemoteAddr().String()
	}
	slog.Debug("claude_subscription mcp connection state", "remote", remote, "state", state.String())
}

// claudeSubMCPLogVerdict logs that the CLI recorded an error for a tool result
// the model never received, naming the kind of loss.
func claudeSubMCPLogVerdict(id, kind string) {
	slog.Warn("claude_subscription mcp tool result undelivered", "tool_use_id", id, "kind", kind)
}

// claudeSubMCPLogDiscarded logs a steiner tool result that resolve refused to
// store, so a late or foreign result is visible at warn level.
func claudeSubMCPLogDiscarded(id, reason string) {
	slog.Warn("claude_subscription mcp tool result discarded", "tool_use_id", id, "reason", reason)
}
