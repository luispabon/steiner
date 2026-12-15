package acp

import (
	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

// processScopedEvent sends the tracker's updates for a child-scoped event, then
// hands the event to onScopedEvent. Child-scoped events skip replay suppression.
func (s *updateSink) processScopedEvent(event output.Event) {
	s.releaseActiveCall(event)
	s.sendSubagentUpdates(s.delegations.Handle(event))
	if s.onScopedEvent != nil {
		s.onScopedEvent(event)
	}
}

// sendSubagentUpdates sends tracker updates in order, each to its own session.
// Diff content is tracked per session, so a child's completed tool call keeps
// the diffs sent to that child.
func (s *updateSink) sendSubagentUpdates(updates []subagentUpdate) {
	for _, update := range updates {
		sessionID := sdk.SessionId(update.sessionID)
		s.sendUpdateTo(sessionID, s.attachDiffContent(sessionID, update.update))
	}
}

// toolFinishSuppressed reports whether the tracker replaces the ordinary
// completed update of event. Call it after Handle has seen event.
func (s *updateSink) toolFinishSuppressed(event output.Event) bool {
	if event.Type != output.EventTypeToolCallFinished {
		return false
	}
	payload, ok := event.Payload.(output.ToolCallFinishedEvent)
	return ok && s.delegations.suppressToolFinished(payload.CallID)
}
