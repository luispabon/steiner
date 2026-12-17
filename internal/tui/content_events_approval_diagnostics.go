package tui

import (
	"strings"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/output"
)

func (b *contentBuffer) appendApprovalRequestedEvent(event evt.Event) {
	b.finishStreaming()
	if payload, ok := event.Payload.(evt.ApprovalEvent); ok {
		// An event without a request ID can never be matched to a decision, so
		// it is not rendered as an approval control that could never resolve.
		if payload.RequestID == "" {
			return
		}
		identity := payload.RequestID
		// Parent approvals embed into the tool call that raised them. A scoped
		// child approval renders as a standalone pill: its call ID may equal a
		// parent call's, so embedding could attribute it to the wrong segment.
		if event.Scope.AgentID == "" && b.embedApprovalRequest(payload, identity) {
			return
		}
		// Fallback: no tool segment found — render as standalone pill.
		b.segments = append(b.segments, contentSegment{
			kind: segmentApprovalPill,
			approvalData: &approvalPillData{
				tool:       payload.Tool,
				agentID:    event.Scope.AgentID,
				queueDepth: 0,
				approvalRequest: approvalRequest{
					mode:            payload.Mode,
					preview:         payload.Preview,
					kind:            payload.Kind,
					server:          payload.Server,
					mcpToolName:     payload.ToolName,
					identity:        identity,
					noPersist:       payload.NoPersist,
					deniedPaths:     payload.DeniedPaths,
					deniedPathCount: payload.DeniedPathCount,
				},
			},
			renderDirty: true,
		})
		b.recomputeApprovalQueueDepths()
		return
	}
	b.appendStyled(formatApprovalEvent(event), segmentApproval)
}

// embedApprovalRequest marks the parent tool call that raised an unscoped
// approval request. It reports false when no eligible segment matches.
func (b *contentBuffer) embedApprovalRequest(payload evt.ApprovalEvent, identity string) bool {
	for i := len(b.segments) - 1; i >= 0; i-- {
		seg := &b.segments[i]
		switch seg.kind {
		case segmentToolCall:
			if seg.toolData == nil || seg.toolData.approvalPending || !callIDsMatch(seg.toolData.callID, payload.CallID) || !strings.EqualFold(normalizeToolName(seg.toolData.tool), normalizeToolName(payload.Tool)) {
				continue
			}
			seg.toolData.approvalPending = true
			seg.toolData.approvalQueueDepth = 0
			seg.toolData.approvalSelectedAction = 0
			seg.toolData.approvalRequest = approvalRequest{
				mode:            payload.Mode,
				preview:         payload.Preview,
				kind:            payload.Kind,
				server:          payload.Server,
				mcpToolName:     payload.ToolName,
				identity:        identity,
				noPersist:       payload.NoPersist,
				deniedPaths:     payload.DeniedPaths,
				deniedPathCount: payload.DeniedPathCount,
			}
			seg.toolData.collapsed = false
			seg.renderDirty = true
			b.gen++
			b.recomputeApprovalQueueDepths()
			return true
		case segmentToolCallGroup:
			if seg.toolGroupData == nil {
				continue
			}
			for j := len(seg.toolGroupData.entries) - 1; j >= 0; j-- {
				entry := seg.toolGroupData.entries[j]
				if entry == nil || entry.approvalPending || !callIDsMatch(entry.callID, payload.CallID) || !strings.EqualFold(normalizeToolName(entry.tool), normalizeToolName(payload.Tool)) {
					continue
				}
				entry.approvalRequest = approvalRequest{
					mode:            payload.Mode,
					preview:         payload.Preview,
					kind:            payload.Kind,
					server:          payload.Server,
					mcpToolName:     payload.ToolName,
					identity:        identity,
					noPersist:       payload.NoPersist,
					deniedPaths:     payload.DeniedPaths,
					deniedPathCount: payload.DeniedPathCount,
				}
				entry.approvalQueueDepth = 0
				entry.approvalPending = true
				entry.approvalSelectedAction = 0
				entry.collapsed = false
				seg.renderDirty = true
				b.recomputeApprovalQueueDepths()
				b.gen++
				return true
			}
		}
	}
	return false
}

func (b *contentBuffer) appendApprovalDecisionEvent(event evt.Event) {
	b.finishStreaming()
	accepted := event.Type == evt.EventTypeApprovalAccepted
	var identity string
	if payload, ok := event.Payload.(evt.ApprovalEvent); ok {
		identity = payload.RequestID
	}
	// A decision without a request ID cannot name a rendered request, so it
	// leaves the transcript untouched.
	if identity == "" {
		return
	}
	if b.resolveEmbeddedApproval(accepted, identity) {
		b.recomputeApprovalQueueDepths()
		return
	}
	// Fallback: resolve a standalone approval pill.
	for i := range b.segments {
		if b.segments[i].kind != segmentApprovalPill || b.segments[i].approvalData == nil || b.segments[i].approvalData.resolved || b.segments[i].approvalData.identity != identity {
			continue
		}
		b.segments[i].approvalData.resolved = true
		b.segments[i].approvalData.accepted = accepted
		b.segments[i].renderDirty = true
		b.gen++
		b.recomputeApprovalQueueDepths()
		return
	}
	b.appendStyled(formatApprovalEvent(event), segmentApproval)
}

func (b *contentBuffer) resolveEmbeddedApproval(accepted bool, identity string) bool {
	for i := len(b.segments) - 1; i >= 0; i-- {
		seg := &b.segments[i]
		switch seg.kind {
		case segmentToolCall:
			if seg.toolData != nil && seg.toolData.approvalPending && !seg.toolData.approvalResolved && seg.toolData.identity == identity {
				seg.toolData.approvalResolved = true
				seg.toolData.approvalAccepted = accepted
				seg.renderDirty = true
				b.gen++
				return true
			}

		case segmentToolCallGroup:
			if seg.toolGroupData == nil {
				continue
			}
			for j := len(seg.toolGroupData.entries) - 1; j >= 0; j-- {
				entry := seg.toolGroupData.entries[j]
				if entry != nil && entry.approvalPending && !entry.approvalResolved && entry.identity == identity {
					entry.approvalResolved = true
					entry.approvalAccepted = accepted
					seg.renderDirty = true
					b.gen++
					return true
				}
			}
		}
	}
	return false
}

func (b *contentBuffer) appendContextReportEvent(event evt.Event) {
	if payload, ok := event.Payload.(evt.ContextReportEvent); ok && strings.TrimSpace(payload.Content) != "" {
		b.finishStreaming()
		b.appendMarkdownBlock(payload.Content)
	}
}

func (b *contentBuffer) appendProviderDiagnosticEvent(event evt.Event) {
	payload, ok := event.Payload.(evt.ProviderDiagnosticEvent)
	if !ok || (payload.Severity == "info" && payload.Suppressible && payload.Kind == evt.ProviderDiagnosticKindTransportOverride) {
		return
	}
	switch {
	case payload.Kind == evt.DiagnosticKindRetry:
		// Retry attempts show on the activity row, not in the transcript. A
		// reset that discarded a partially streamed attempt also drops that
		// attempt's visible output, for the root call only: a child retry must
		// not touch the concurrently streaming root response.
		if payload.RetryReset && event.Scope.AgentID == "" {
			b.discardInFlightStream()
		}
		return
	case payload.Kind == evt.DiagnosticKindToolPanic:
		b.AppendNotice(noticeError, "internal error: a tool panicked; full stack in the dev log", event.Scope.AgentID)
	case payload.Severity == "error":
		b.AppendNotice(noticeError, payload.Message, event.Scope.AgentID)
	case payload.Severity == "warning":
		b.AppendNotice(noticeWarn, payload.Message, event.Scope.AgentID)
	default:
		b.finishStreaming()
		b.appendLine(output.FormatEvent(event))
	}
}

func (b *contentBuffer) appendModelCallDiagnosticsEvent(event evt.Event) {
	b.finishStreaming()
	// A scoped event that reaches this point has no delegation binding. It must
	// not update the orchestrator banner.
	if event.Scope.AgentID != "" {
		return
	}
	payload, ok := evt.AsContextCompactionEvent(event.Payload)
	if ok {
		b.handleCompactionDiagnostics(payload)
	}
}
