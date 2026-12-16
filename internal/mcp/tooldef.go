package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

// maxInputSchemaBytes caps the marshalled size of a remote tool's input schema
// so an untrusted server cannot inflate every provider request.
const maxInputSchemaBytes = 64 * 1024

// schemaTooLarge reports the marshalled schema size and whether it exceeds maxInputSchemaBytes.
func schemaTooLarge(schema any) (int, bool) {
	b, err := json.Marshal(schema)
	if err != nil {
		return 0, true
	}
	return len(b), len(b) > maxInputSchemaBytes
}

// mcpToolDef builds a tool.ToolDef for a discovered MCP tool.
// getApprover resolves the approval responder lazily at call time (the manager
// wires it in after connect, once the session approver exists); planMode and
// srv are captured by the handler closure for approval gating: planMode
// downgrades "allow" to "ask" (D7), and srv carries the per-server approval
// mode and trust_annotations opt-in. planMode is read from the closure at call
// time, so mode changes apply without rebuilding the registry. limits is
// captured at connect time and bounds each call's output (ToolOutputMaxBytes)
// and duration (ToolTimeoutDefault / ToolTimeouts) at call time (D19).
func mcpToolDef(session *Session, t *mcpsdk.Tool, getApprover func() tool.ApprovalResponder, planMode func() bool, srv config.MCPServerConfig, limits config.LimitsConfig) tool.ToolDef {
	name := ToolName(session.Name(), t.Name)

	schema, ok := t.InputSchema.(map[string]any)
	if !ok || schema == nil {
		schema = map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		}
	}

	def := tool.ToolDef{
		Name:            name,
		Description:     t.Description,
		ParameterSchema: schema,
		MCP: tool.MCPProvenance{
			Server:   session.Name(),
			ToolName: t.Name,
		},
	}
	// ExecPath, Subcommand, and Timeout are intentionally NOT set — Handler
	// dispatch is sufficient (internal/tool/execution_pipeline.go).

	approvalMode := srv.Approval
	if approvalMode == "" {
		approvalMode = "ask"
	}
	def.Handler = mcpHandler(mcpHandlerConfig{
		session:          session,
		toolName:         t.Name,
		serverName:       session.Name(),
		def:              def,
		getApprover:      getApprover,
		planMode:         planMode,
		approvalMode:     approvalMode,
		trustAnnotations: srv.TrustAnnotations,
		annotations:      t.Annotations,
		limits:           limits,
	})
	return def
}

// mcpHandlerConfig groups mcpHandler's parameters.
type mcpHandlerConfig struct {
	session          *Session
	toolName         string
	serverName       string
	def              tool.ToolDef
	getApprover      func() tool.ApprovalResponder
	planMode         func() bool
	approvalMode     string
	trustAnnotations bool
	annotations      *mcpsdk.ToolAnnotations
	limits           config.LimitsConfig
}

// mcpDenialEnvelope builds the approval-denied envelope returned on every
// gating failure.
func mcpDenialEnvelope(message string) tool.JSONEnvelope {
	return tool.JSONEnvelope{
		OK: false,
		Error: &tool.JSONEnvelopeError{
			Kind:    "approval_denied",
			Message: message,
		},
	}
}

// mcpNeedsApproval reports whether cfg requires an approval round. A nil
// envelope with false means the call proceeds directly; a non-nil envelope is
// the denial to return as-is.
func mcpNeedsApproval(cfg mcpHandlerConfig) (bool, *tool.JSONEnvelope) {
	// Deny mode: deny servers register no tools, but the handler defends
	// anyway so a stale definition can never bypass the mode.
	if cfg.approvalMode == "deny" {
		denial := mcpDenialEnvelope("MCP tool not available: server approval mode is 'deny'")
		return false, &denial
	}

	// Allow mode in build mode calls the tool directly. In plan mode it is
	// downgraded to ask (D7) and falls through to approval below. planMode
	// is read live so a mode switch applies without rebuilding the registry.
	if cfg.approvalMode == "allow" && !cfg.planMode() {
		return false, nil
	}

	// Trusted annotations can skip approval for clearly safe tools (D6:
	// trust_annotations defaults to false, so this runs only on explicit
	// opt-in). DestructiveHint and OpenWorldHint default to true per the MCP
	// spec when unset, so an empty annotation set still prompts. This runs
	// before the nil-approver check: a trusted read-only tool needs no
	// approver at all.
	if cfg.trustAnnotations && cfg.annotations != nil {
		if cfg.annotations.ReadOnlyHint {
			return false, nil
		}
		isDestructive := cfg.annotations.DestructiveHint == nil || *cfg.annotations.DestructiveHint
		isOpenWorld := cfg.annotations.OpenWorldHint == nil || *cfg.annotations.OpenWorldHint
		if !isDestructive && !isOpenWorld {
			return false, nil
		}
		// Destructive or open-world: fall through to approval.
	}

	return true, nil
}

// mcpRequestApproval asks approver for the call and waits for its response. It
// returns nil once the call is approved, or the denial envelope to return.
func mcpRequestApproval(ctx context.Context, cfg mcpHandlerConfig, approver tool.ApprovalResponder, input map[string]any) *tool.JSONEnvelope {
	// Fail closed: a nil approver denies.
	if approver == nil {
		denial := mcpDenialEnvelope(fmt.Sprintf("MCP tool %q on server %q cannot be called without an approver", cfg.toolName, cfg.serverName))
		return &denial
	}

	callID, _ := ctx.Value(tool.ExecutionCallIDKey{}).(string)
	req := tool.ApprovalRequest{
		Tool:              cfg.def,
		CallID:            callID,
		Input:             input,
		Kind:              tool.ApprovalKindMCP,
		Reason:            "MCP tool call",
		GrantInstructions: "Use approval mode in MCP server config to control this",
		Response:          make(chan tool.ApprovalResponse, 1),
		MCP: &tool.MCPApprovalDetails{
			Server:           cfg.serverName,
			ToolName:         cfg.toolName,
			ArgumentsPreview: formatArgumentsPreview(input),
		},
	}
	if err := approver.RequestApproval(ctx, req); err != nil {
		denial := mcpDenialEnvelope(fmt.Sprintf("MCP tool %q on server %q: approval error: %v", cfg.toolName, cfg.serverName, err))
		return &denial
	}

	resp := <-req.Response
	if !resp.Allow {
		denial := mcpDenialEnvelope("user declined the MCP tool call")
		return &denial
	}
	return nil
}

// mcpHandler returns a Handler closure that gates on approval and invokes the MCP server.
func mcpHandler(cfg mcpHandlerConfig) func(ctx context.Context, input map[string]any) (any, error) {
	return func(ctx context.Context, input map[string]any) (any, error) {
		needsApproval, denial := mcpNeedsApproval(cfg)
		if denial != nil {
			return *denial, nil
		}
		if needsApproval {
			if denial := mcpRequestApproval(ctx, cfg, cfg.getApprover(), input); denial != nil {
				return *denial, nil
			}
		}
		return callMCPTool(ctx, cfg.session, cfg.toolName, cfg.serverName, cfg.limits, input)
	}
}

// callMCPTool invokes the tool on the server. A successful call returns the
// flattened text directly (D19: bare string, not an envelope). Tool-level
// failures surface as a non-OK JSONEnvelope with a nil Go error; only
// transport failures return non-nil errors.
//
// The call is bounded per D19: the per-tool timeout (keyed by the full
// registered tool name) wins over the default, a sub-nanosecond timeout is the
// unset convention and disables the wrap (mirroring the subprocess executor),
// and the flattened text is truncated to ToolOutputMaxBytes with a Summary()-style
// marker. Deadline/cancellation errors from the timeout are not transport
// errors, so a timed-out call never triggers reconnect (step-4).
func callMCPTool(ctx context.Context, session *Session, toolName, serverName string, limits config.LimitsConfig, input map[string]any) (any, error) {
	timeout := time.Duration(limits.ToolTimeoutDefault.Duration())
	if perTool, ok := limits.ToolTimeouts[ToolName(serverName, toolName)]; ok {
		timeout = time.Duration(perTool.Duration())
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	result, err := session.Call(callCtx, toolName, input)
	if err != nil {
		return nil, fmt.Errorf("MCP tool %q (server %q) failed: %w", toolName, serverName, err)
	}

	// Flatten content: only text content is rendered; other types are named
	// but not decoded (image/audio/resource rendering is out of scope here).
	var parts []string
	for _, c := range result.Content {
		switch ct := c.(type) {
		case *mcpsdk.TextContent:
			parts = append(parts, ct.Text)
		case *mcpsdk.ImageContent:
			parts = append(parts, "[image content omitted]")
		case *mcpsdk.AudioContent:
			parts = append(parts, "[audio content omitted]")
		case *mcpsdk.ResourceLink:
			parts = append(parts, fmt.Sprintf("[resource link omitted: %s]", ct.URI))
		case *mcpsdk.EmbeddedResource:
			parts = append(parts, "[embedded resource omitted]")
		default:
			parts = append(parts, "[unsupported content omitted]")
		}
	}
	text := strings.Join(parts, "\n")

	// Bound the text returned to the model (D19), mirroring the truncation
	// marker style of internal/tool/output.go Summary(). The marker reports the
	// pre-truncation total.
	limit := limits.ToolOutputMaxBytes
	if limit < 1 {
		limit = 65536
	}
	if len(text) > limit {
		total := len(text)
		text = text[:limit] + fmt.Sprintf("\n<truncated output shown=%d total=%d>", limit, total)
	}

	// Tool-level failures surface as an envelope with a nil Go error; only
	// transport failures return non-nil errors.
	if result.IsError {
		return tool.JSONEnvelope{
			OK: false,
			Error: &tool.JSONEnvelopeError{
				Kind:    "mcp_tool_error",
				Message: text,
			},
		}, nil
	}

	if strings.TrimSpace(text) == "" {
		text = "(no content)"
	}
	return text, nil
}

// formatArgumentsPreview renders the call arguments as sorted "key: value"
// lines for the approval prompt (D4 Option A; D8: formatted by the handler).
func formatArgumentsPreview(input map[string]any) string {
	if len(input) == 0 {
		return "no arguments"
	}
	var lines []string
	for k, v := range input {
		valStr := formatArgValue(v)
		lines = append(lines, fmt.Sprintf("%s: %s", k, valStr))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// formatArgValue renders one argument value, truncating long strings and
// collapsing nested structures so the preview stays bounded.
func formatArgValue(v any) string {
	switch val := v.(type) {
	case string:
		runes := []rune(val)
		if len(runes) > 60 {
			return string(runes[:57]) + "..."
		}
		return val
	case float64:
		return fmt.Sprintf("%v", val)
	case bool:
		return fmt.Sprintf("%v", val)
	case map[string]any, []any:
		return "{...}"
	default:
		s := []rune(fmt.Sprintf("%v", val))
		if len(s) > 60 {
			return string(s[:57]) + "..."
		}
		return string(s)
	}
}
