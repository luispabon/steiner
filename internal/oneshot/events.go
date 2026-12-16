package oneshot

import "github.com/luispabon/steiner/internal/output"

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

func emitPhaseTransition(sink output.EventSink, runID string, from, to Phase, status, model, sessionID string) {
	if sink == nil {
		return
	}
	sink.Emit(output.NewPhaseTransitionEvent(output.PhaseTransitionEventParams{
		RunID:     runID,
		From:      string(from),
		To:        string(to),
		Status:    status,
		Model:     model,
		SessionID: sessionID,
	}))
}

func emitPhaseIndicator(sink output.EventSink, runID string, phase Phase, state, message string) {
	if sink == nil {
		return
	}
	sink.Emit(output.NewPhaseIndicatorEvent(runID, string(phase), state, message))
}
