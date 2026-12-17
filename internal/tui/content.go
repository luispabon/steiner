package tui

import (
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/evt"
)

const markdownRenderPadding = 4

func shouldSuppressLine(line string) bool {
	line = strings.TrimSpace(strings.ToLower(line))
	if line == "" {
		return true
	}
	if strings.HasPrefix(line, "status: run") {
		return true
	}
	if strings.HasPrefix(line, "api:") {
		return true
	}
	if strings.HasPrefix(line, "turn ") {
		return true
	}
	return false
}

func formatStopReasonEvent(event evt.Event) string {
	payload, ok := event.Payload.(evt.StopReasonEvent)
	if !ok {
		return ""
	}
	if payload.Error != "" {
		return "error: " + payload.Error
	}
	if payload.Reason != "" && payload.Reason != "complete" && payload.Reason != "max_turns" && payload.Reason != "max_tokens" {
		return "status: " + payload.Reason
	}
	return ""
}

func formatApprovalEvent(event evt.Event) string {
	if payload, ok := event.Payload.(evt.ApprovalEvent); ok {
		parts := []string{"approval"}
		if payload.Tool != "" {
			parts = append(parts, payload.Tool)
		}
		if payload.Mode != "" {
			parts = append(parts, payload.Mode)
		}
		switch event.Type {
		case evt.EventTypeApprovalRequested:
			parts = append(parts, "(yes/no)")
		case evt.EventTypeApprovalAccepted:
			parts = append(parts, "accepted")
		case evt.EventTypeApprovalDenied:
			parts = append(parts, "denied")
		}
		return strings.Join(parts, " ")
	}
	return "approval requested"
}

func formatDelegationEvent(event evt.Event) string {
	switch event.Type {
	case evt.EventTypeDelegationStarted:
		if payload, ok := event.Payload.(evt.DelegationStartedEvent); ok {
			return "delegate: starting " + payload.AgentID
		}
		return "delegate: starting"
	case evt.EventTypeDelegationComplete:
		if payload, ok := event.Payload.(evt.DelegationCompleteEvent); ok {
			summary := "delegate: complete " + payload.AgentID + " (" + pluralTurns(payload.TurnCount)
			if payload.ToolCallCount > 0 {
				summary += ", " + pluralToolCalls(payload.ToolCallCount)
			}
			summary += ")"
			return summary
		}
		return "delegate: complete"
	case evt.EventTypeDelegationFailed:
		if payload, ok := event.Payload.(evt.DelegationFailedEvent); ok {
			return "delegate: failed " + payload.AgentID
		}
		return "delegate: failed"
	default:
		return "delegate: " + event.Type
	}
}

func pluralTurns(count int) string {
	if count == 1 {
		return "1 turn"
	}
	return fmt.Sprintf("%d turns", count)
}

func pluralToolCalls(count int) string {
	if count == 1 {
		return "1 tool call"
	}
	return fmt.Sprintf("%d tool calls", count)
}

func (b *contentBuffer) appendLine(line string) {
	if shouldSuppressLine(line) {
		return
	}
	if rest, ok := strings.CutPrefix(line, statusLinePrefix); ok {
		b.segments = append(b.segments, contentSegment{kind: segmentStatus, text: rest, renderDirty: true})
		return
	}
	b.segments = append(b.segments, contentSegment{kind: segmentPlain, text: line, renderDirty: true})
}

func (b *contentBuffer) appendStyled(line string, kind contentSegmentKind) {
	if shouldSuppressLine(line) {
		return
	}
	if rest, ok := strings.CutPrefix(line, statusLinePrefix); ok {
		b.segments = append(b.segments, contentSegment{kind: segmentStatus, text: rest, renderDirty: true})
		return
	}
	b.segments = append(b.segments, contentSegment{kind: kind, text: line, renderDirty: true})
}
