package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/tool"
)

type eventingApprover struct {
	inner tool.ApprovalResponder
	sink  evt.EventSink
}

// NewEventingApprover wraps an approver and emits approval lifecycle events.
func NewEventingApprover(sink evt.EventSink, inner tool.ApprovalResponder) tool.ApprovalResponder {
	if sink == nil {
		sink = evt.NoopSink{}
	}
	return eventingApprover{inner: inner, sink: sink}
}

func (a eventingApprover) RequestApproval(ctx context.Context, req tool.ApprovalRequest) error {
	if req.Response == nil {
		return errors.New("approval response channel is required")
	}
	// Every request carries a unique identity. The interactive responder sets
	// it before emitting the requested event so the coordinator registration
	// and both lifecycle events share one key; a bare approver still gets a
	// distinct key per request.
	if req.RequestID == "" {
		req.RequestID = tool.NewApprovalRequestID()
	}
	preview := approvalPreview(req)

	// Approval events emitted during a delegated child's tool execution carry
	// the child agent scope threaded through the execution context, so the TUI
	// can attribute the prompt to the child transcript.
	agentID := tool.ApprovalAgentScope(ctx)
	emitEvent(a.sink, evt.WithAgentScope(evt.NewApprovalRequestedEvent(approvalEventParams(req, preview, "")), agentID))
	if a.inner == nil {
		response := tool.ApprovalResponse{Allow: false, Message: "approval is required"}
		req.Response <- response
		a.emitDecision(agentID, req, preview, false, response.Message)
		return nil
	}
	bridge := make(chan tool.ApprovalResponse, 1)
	innerReq := req
	innerReq.Response = bridge
	if err := a.inner.RequestApproval(ctx, innerReq); err != nil {
		response := tool.ApprovalResponse{Allow: false, Message: err.Error()}
		req.Response <- response
		a.emitDecision(agentID, req, preview, false, response.Message)
		return err
	}
	go func() {
		var response tool.ApprovalResponse
		select {
		case response = <-bridge:
		case <-ctx.Done():
			response = tool.ApprovalResponse{Allow: false, Message: ctx.Err().Error()}
		}
		if response.Allow {
			a.emitDecision(agentID, req, preview, true, response.Message)
		} else {
			message := strings.TrimSpace(response.Message)
			if message == "" {
				message = "tool execution denied"
			}
			a.emitDecision(agentID, req, preview, false, message)
		}
		req.Response <- response
	}()
	return nil
}

// emitDecision emits the accepted or denied event for an approval decision. It
// does not send the response to the caller.
func (a eventingApprover) emitDecision(agentID string, req tool.ApprovalRequest, preview string, allowed bool, message string) {
	params := approvalEventParams(req, preview, message)
	if allowed {
		emitEvent(a.sink, evt.WithAgentScope(evt.NewApprovalAcceptedEvent(params), agentID))
		return
	}
	emitEvent(a.sink, evt.WithAgentScope(evt.NewApprovalDeniedEvent(params), agentID))
}

// approvalPreview returns the preview shown for an approval request.
func approvalPreview(req tool.ApprovalRequest) string {
	preview := ""
	if req.Kind == tool.ApprovalKindMCP && req.MCP != nil {
		preview = req.MCP.ArgumentsPreview
	}
	if preview == "" {
		preview = compactJSON(req.Input)
	}
	if req.Kind == tool.ApprovalKindPath && preview == "" && req.Path != nil && req.Path.Preview.Summary() != "" {
		preview = req.Path.Preview.Summary()
	}
	return preview
}

// compactJSON renders a value as a single-line JSON string for approval
// previews.
func compactJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}

// approvalOrigin returns the MCP server and tool name for an MCP approval.
func approvalOrigin(req tool.ApprovalRequest) (server, toolName string) {
	if req.Kind == tool.ApprovalKindMCP && req.MCP != nil {
		server = req.MCP.Server
		toolName = req.MCP.ToolName
	}
	return server, toolName
}

// approvalEventParams builds the payload shared by the requested, accepted and
// denied approval events.
func approvalEventParams(req tool.ApprovalRequest, preview, message string) evt.ApprovalEventParams {
	server, toolName := approvalOrigin(req)
	params := evt.ApprovalEventParams{
		Tool:      req.Tool.Name,
		CallID:    req.CallID,
		RequestID: req.RequestID,
		Mode:      req.Reason,
		Preview:   preview,
		Message:   message,
		Kind:      string(req.Kind),
		Server:    server,
		ToolName:  toolName,
		NoPersist: req.NoPersist,
	}
	// A path approval lists every outside path the whole call would authorize.
	if req.Kind == tool.ApprovalKindPath && req.Path != nil {
		params.DeniedPaths = req.Path.DeniedPaths
		params.DeniedPathCount = req.Path.DeniedPathCount
	}
	return params
}
