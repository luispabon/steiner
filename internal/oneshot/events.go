package oneshot

import (
	"github.com/luispabon/steiner/internal/evt"
)

const (
	phaseTransitionStarting  = "starting"
	phaseTransitionCompleted = "completed"
	phaseTransitionFailed    = "failed"
	phaseIndicatorStarting   = "starting"
	phaseIndicatorRunning    = "running"
	phaseIndicatorCompleted  = "completed"
	phaseIndicatorBoundary   = "boundary"
	phaseIndicatorCancelled  = "cancelled"
	phaseIndicatorOrphaned   = "orphaned"
)

func emitPhaseTransition(sink evt.EventSink, runID string, from, to Phase, status, model, sessionID string) {
	if sink == nil {
		return
	}
	sink.Emit(evt.NewPhaseTransitionEvent(evt.PhaseTransitionEventParams{
		RunID:     runID,
		From:      string(from),
		To:        string(to),
		Status:    status,
		Model:     model,
		SessionID: sessionID,
	}))
}

func emitPhaseIndicator(sink evt.EventSink, runID string, phase Phase, state, message string) {
	if sink == nil {
		return
	}
	sink.Emit(evt.NewPhaseIndicatorEvent(runID, string(phase), state, message))
}
