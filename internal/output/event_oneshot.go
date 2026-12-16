package output

import "strings"

// OneshotFinishedEvent records the terminal outcome of a oneshot run.
type OneshotFinishedEvent struct {
	RunID string `json:"run_id,omitempty"`
	Err   string `json:"err,omitempty"`
}

// PhaseTransitionEvent records a oneshot phase handoff.
type PhaseTransitionEvent struct {
	RunID     string `json:"run_id,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Status    string `json:"status,omitempty"`
	Model     string `json:"model,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// PhaseIndicatorEvent records a oneshot phase state update.
type PhaseIndicatorEvent struct {
	RunID   string `json:"run_id,omitempty"`
	Phase   string `json:"phase,omitempty"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
}

// NewOneshotFinishedEvent creates a new oneshot finished event.
func NewOneshotFinishedEvent(runID string, err error) Event {
	payload := OneshotFinishedEvent{
		RunID: runID,
	}
	if err != nil {
		payload.Err = err.Error()
	}
	return newEvent(EventTypeOneshotFinished, payload)
}

// PhaseTransitionEventParams holds the arguments for NewPhaseTransitionEvent.
type PhaseTransitionEventParams struct {
	RunID     string
	From      string
	To        string
	Status    string
	Model     string
	SessionID string
}

// NewPhaseTransitionEvent creates a phase_transition event. Each string field
// is trimmed of surrounding whitespace.
func NewPhaseTransitionEvent(p PhaseTransitionEventParams) Event {
	return newEvent(EventTypePhaseTransition, PhaseTransitionEvent{
		RunID:     strings.TrimSpace(p.RunID),
		From:      strings.TrimSpace(p.From),
		To:        strings.TrimSpace(p.To),
		Status:    strings.TrimSpace(p.Status),
		Model:     strings.TrimSpace(p.Model),
		SessionID: strings.TrimSpace(p.SessionID),
	})
}

// NewPhaseIndicatorEvent creates a phase_indicator event.
func NewPhaseIndicatorEvent(runID, phase, state, message string) Event {
	return newEvent(EventTypePhaseIndicator, PhaseIndicatorEvent{
		RunID:   strings.TrimSpace(runID),
		Phase:   strings.TrimSpace(phase),
		State:   strings.TrimSpace(state),
		Message: strings.TrimSpace(message),
	})
}
