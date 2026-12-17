package evt

import "fmt"

// NewContextDiagnosticsEvent creates a new context diagnostics event from the
// legacy compatibility payload, emitting the appropriate typed sub-event.
func NewContextDiagnosticsEvent(payload ContextDiagnosticsEvent) Event {
	return contextDiagnosticEvent(contextDiagnosticFromLegacy(payload))
}

// ContextSessionHealthParams holds the arguments for
// NewContextSessionHealthEvent.
type ContextSessionHealthParams struct {
	Scope           string
	Severity        string
	SessionState    string
	RestartGuidance string
	Turn            int
	CompactionCount int
	Notes           []string
}

// NewContextSessionHealthEvent creates a new context session health event.
// Notes are copied into the payload.
func NewContextSessionHealthEvent(p ContextSessionHealthParams) Event {
	return contextDiagnosticEvent(ContextSessionHealthEvent{
		Scope:           p.Scope,
		Turn:            p.Turn,
		Severity:        p.Severity,
		SessionState:    p.SessionState,
		CompactionCount: p.CompactionCount,
		RestartGuidance: p.RestartGuidance,
		Notes:           append([]string(nil), p.Notes...),
	})
}

// NewContextBudgetEvent creates a new context budget event.
func NewContextBudgetEvent(scope string, turn, usedBytes, budgetBytes int, truncated bool, notes ...string) Event {
	return contextDiagnosticEvent(ContextBudgetEvent{
		Scope:       scope,
		Turn:        turn,
		UsedBytes:   usedBytes,
		BudgetBytes: budgetBytes,
		Truncated:   truncated,
		Notes:       append([]string(nil), notes...),
	})
}

type contextTokenBudgetParams struct {
	scope                     string
	turn                      int
	promptTokens              int
	rawPromptTokens           int
	contextWindow             int
	contextUsagePercent       float64
	compactionThreshold       float64
	compactionThresholdTokens int
	estimatorPadTokens        int
	totalTokens               int
	status                    string
	truncated                 bool
	notes                     []string
}

func newContextTokenBudgetEvent(params contextTokenBudgetParams) Event {
	return contextDiagnosticEvent(ContextBudgetEvent{
		Scope:                     params.scope,
		Turn:                      params.turn,
		PromptTokens:              params.promptTokens,
		RawPromptTokens:           params.rawPromptTokens,
		ContextWindow:             params.contextWindow,
		ContextUsagePercent:       params.contextUsagePercent,
		CompactionThreshold:       params.compactionThreshold,
		CompactionThresholdTokens: params.compactionThresholdTokens,
		EstimatorPadTokens:        params.estimatorPadTokens,
		ContextTokens:             params.contextWindow,
		TotalTokens:               params.totalTokens,
		Status:                    params.status,
		Truncated:                 params.truncated,
		Notes:                     append([]string(nil), params.notes...),
	})
}

// NewContextTokenBudgetEvent creates a new context token budget event. The
// positional form remains as a compatibility shim for internal callers.
func NewContextTokenBudgetEvent(scope string, turn, promptTokens, rawPromptTokens, contextWindow int, contextUsagePercent, compactionThreshold float64, estimatorPadTokens, totalTokens int, status string, truncated bool, notes ...string) Event {
	return NewContextTokenBudgetEventWithThreshold(scope, turn, promptTokens, rawPromptTokens, contextWindow, contextUsagePercent, compactionThreshold, 0, estimatorPadTokens, totalTokens, status, truncated, notes...)
}

// NewContextTokenBudgetEventWithThreshold creates a context token budget event
// with the effective absolute compaction threshold.
func NewContextTokenBudgetEventWithThreshold(scope string, turn, promptTokens, rawPromptTokens, contextWindow int, contextUsagePercent, compactionThreshold float64, compactionThresholdTokens, estimatorPadTokens, totalTokens int, status string, truncated bool, notes ...string) Event {
	return newContextTokenBudgetEvent(contextTokenBudgetParams{
		scope:                     scope,
		turn:                      turn,
		promptTokens:              promptTokens,
		rawPromptTokens:           rawPromptTokens,
		contextWindow:             contextWindow,
		contextUsagePercent:       contextUsagePercent,
		compactionThreshold:       compactionThreshold,
		compactionThresholdTokens: compactionThresholdTokens,
		estimatorPadTokens:        estimatorPadTokens,
		totalTokens:               totalTokens,
		status:                    status,
		truncated:                 truncated,
		notes:                     notes,
	})
}

// NewFileAnnotationEvent creates a new file annotation diagnostic event.
func NewFileAnnotationEvent(turn int, path, action, reason string, previousTurn int, notes ...string) Event {
	eventNotes := append([]string(nil), notes...)
	if previousTurn > 0 {
		eventNotes = append(eventNotes, fmt.Sprintf("previous_turn=%d", previousTurn))
	}
	return contextDiagnosticEvent(ContextFileAnnotationEvent{
		Scope:    "read",
		Turn:     turn,
		Severity: "info",
		Action:   action,
		Reason:   reason,
		Path:     path,
		Notes:    eventNotes,
	})
}
