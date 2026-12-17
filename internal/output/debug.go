package output

import (
	"fmt"
	"strings"
)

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

func formatContextDiagnosticsEvent(payload ContextDiagnosticsEvent) string {
	switch payload.Kind {
	case "budget":
		return formatContextBudgetSummary(payload)
	case "file_annotation":
		return formatContextFileAnnotationSummary(payload)
	case "compaction":
		return formatContextCompactionSummary(payload)
	case "session_health":
		return formatContextSessionHealthSummary(payload)
	default:
		return formatGenericContextDiagnostics(payload)
	}
}

func formatAnyContextDiagnosticsEvent(payload any) string {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ""
	}
	return formatContextDiagnosticsEvent(diag.toLegacyContextDiagnostics())
}

func formatContextBudgetSummary(payload ContextDiagnosticsEvent) string {
	scope := humanizeDiagnosticScope(payload.Scope)
	if scope == "" {
		scope = "context"
	}

	parts := []string{}
	parts = append(parts, formatDiagnosticEscalation(payload)...)
	switch {
	case payload.ContextWindow > 0 || payload.PromptTokens > 0 || payload.ContextUsagePercent > 0 || payload.CompactionThreshold > 0 || payload.CompactionThresholdTokens > 0 || payload.EstimatorPadTokens > 0 || payload.Status != "":
		status := strings.TrimSpace(payload.Status)
		if status == "" {
			status = "unknown_context"
		}
		thresholdTokens := ""
		if payload.CompactionThresholdTokens > 0 {
			thresholdTokens = fmt.Sprintf(" compaction_threshold_tokens=%d", payload.CompactionThresholdTokens)
		}
		budget := fmt.Sprintf(
			"budget %s prompt_tokens=%d context_window=%d context_usage_percent=%s compaction_threshold=%s%s estimator_pad_tokens=%d status=%s",
			scope,
			payload.PromptTokens,
			payload.ContextWindow,
			formatPercent(payload.ContextUsagePercent),
			formatPercent(payload.CompactionThreshold),
			thresholdTokens,
			payload.EstimatorPadTokens,
			status,
		)
		parts = append(parts, budget)
	default:
		parts = append(parts, fmt.Sprintf("budget %s used %d/%d bytes", scope, payload.UsedBytes, payload.BudgetBytes))
	}
	if payload.Turn > 0 {
		parts = append(parts, fmt.Sprintf("turn %d", payload.Turn))
	}
	if payload.Truncated {
		parts = append(parts, "truncated")
	}
	if notes := joinDiagnosticNotes(payload.Notes); notes != "" {
		parts = append(parts, "notes "+notes)
	}
	return strings.Join(parts, "; ")
}

func formatContextFileAnnotationSummary(payload ContextDiagnosticsEvent) string {
	parts := []string{formatDiagnosticHeadline(payload, "file annotation")}
	if action := strings.TrimSpace(payload.Action); action != "" {
		parts = append(parts, action)
	}
	if payload.Path != "" {
		parts = append(parts, fmt.Sprintf("path=%s", payload.Path))
	}
	if reason := strings.TrimSpace(payload.Reason); reason != "" {
		parts = append(parts, fmt.Sprintf("reason=%s", reason))
	}
	if notes := joinDiagnosticNotes(payload.Notes); notes != "" {
		parts = append(parts, "notes "+notes)
	}
	return strings.Join(parts, "; ")
}

func formatContextCompactionSummary(payload ContextDiagnosticsEvent) string {
	parts := []string{formatDiagnosticHeadline(payload, "compaction")}
	parts = append(parts, formatDiagnosticEscalation(payload)...)
	parts = append(parts, formatCompactionMode(payload)...)
	parts = append(parts, formatCompactionUsage(payload)...)
	parts = append(parts, formatCompactionBudget(payload)...)
	parts = append(parts, formatCompactionSummaryDetails(payload)...)
	parts = append(parts, formatCompactionFallback(payload)...)
	parts = append(parts, formatCompactionFailure(payload)...)
	if notes := joinDiagnosticNotes(payload.Notes); notes != "" {
		parts = append(parts, "notes "+notes)
	}
	return strings.Join(parts, "; ")
}

func formatCompactionMode(payload ContextDiagnosticsEvent) []string {
	mode := strings.TrimSpace(payload.Mode)
	if mode == "" {
		return nil
	}
	return []string{fmt.Sprintf("mode=%s", mode)}
}

func formatCompactionUsage(payload ContextDiagnosticsEvent) []string {
	if payload.BeforePromptTokens <= 0 && payload.BeforeUsagePercent <= 0 && payload.AfterPromptTokens <= 0 && payload.AfterUsagePercent <= 0 {
		return nil
	}
	return []string{
		fmt.Sprintf(
			"before prompt_tokens=%d context_usage_percent=%s",
			payload.BeforePromptTokens,
			formatPercent(payload.BeforeUsagePercent),
		),
		fmt.Sprintf(
			"after prompt_tokens=%d context_usage_percent=%s",
			payload.AfterPromptTokens,
			formatPercent(payload.AfterUsagePercent),
		),
	}
}

func formatCompactionBudget(payload ContextDiagnosticsEvent) []string {
	parts := make([]string, 0, 3)
	if payload.RetainedUnits > 0 {
		parts = append(parts, fmt.Sprintf("retained units=%d", payload.RetainedUnits))
	}
	if payload.SummaryTokenBudget > 0 {
		parts = append(parts, fmt.Sprintf("summary token budget=%d", payload.SummaryTokenBudget))
	}
	if payload.Mode != "" || payload.SummaryTokenBudget > 0 || payload.ContextWindow > 0 || payload.CompactionThreshold > 0 {
		parts = append(parts, fmt.Sprintf("threshold achieved=%t", payload.ThresholdAchieved))
	}
	return parts
}

func formatCompactionSummaryDetails(payload ContextDiagnosticsEvent) []string {
	parts := make([]string, 0, 6)
	if summary := compactionSummaryPreview(payload); summary != "" {
		parts = append(parts, fmt.Sprintf("kept summary %q", TruncateWithEllipsis(summary, 160)))
	}
	if payload.SummaryBytes > 0 {
		parts = append(parts, fmt.Sprintf("summary %d bytes", payload.SummaryBytes))
	}
	switch status := strings.TrimSpace(payload.RequestBlock); status {
	case RequestBlockNew, RequestBlockCarried:
		parts = append(parts, fmt.Sprintf("latest request kept verbatim (%s)", status))
	case RequestBlockDropped:
		parts = append(parts, "latest request dropped to fit")
	}
	if payload.Truncated {
		parts = append(parts, "summary truncated")
	}
	if payload.SummaryTruncated {
		parts = append(parts, "summary_truncated=true")
	}
	if payload.SummaryCondensed {
		parts = append(parts, "summary_condensed=true")
	}
	return parts
}

func formatCompactionFallback(payload ContextDiagnosticsEvent) []string {
	parts := make([]string, 0, 3)
	if model := strings.TrimSpace(payload.CompactionModel); model != "" {
		parts = append(parts, fmt.Sprintf("compaction_model=%s", model))
	}
	if alias := strings.TrimSpace(payload.CompactionModelAlias); alias != "" {
		parts = append(parts, fmt.Sprintf("compaction_model_alias=%s", alias))
	}
	if status := strings.TrimSpace(payload.FallbackStatus); status != "" {
		parts = append(parts, fmt.Sprintf("fallback_status=%s", status))
	}
	if reason := strings.TrimSpace(payload.FallbackReason); reason != "" {
		parts = append(parts, fmt.Sprintf("fallback_reason=%s", reason))
	}
	return parts
}

// formatCompactionFailure renders the explicit result of a failed compaction and
// the summary attempts behind it. Zero and empty fields are omitted.
func formatCompactionFailure(payload ContextDiagnosticsEvent) []string {
	parts := make([]string, 0, 6)
	if result := strings.TrimSpace(payload.CompactionResult); result != "" {
		parts = append(parts, fmt.Sprintf("compaction_result=%s", result))
	}
	if payload.SummaryAttempts > 0 {
		parts = append(parts, fmt.Sprintf("summary_attempts=%d", payload.SummaryAttempts))
	}
	if reason := strings.TrimSpace(payload.SummaryFailureReason); reason != "" {
		parts = append(parts, fmt.Sprintf("summary_failure_reason=%s", reason))
	}
	if class := strings.TrimSpace(payload.ProviderErrorClass); class != "" {
		parts = append(parts, fmt.Sprintf("provider_error_class=%s", class))
	}
	if payload.HTTPStatus != 0 {
		parts = append(parts, fmt.Sprintf("http_status=%d", payload.HTTPStatus))
	}
	if payload.SummaryToolCalls > 0 {
		parts = append(parts, fmt.Sprintf("summary_tool_calls=%d", payload.SummaryToolCalls))
	}
	for _, attempt := range payload.SummaryAttemptDetails {
		parts = append(parts, "summary_attempt "+attempt.String())
	}
	return parts
}

func compactionSummaryPreview(payload ContextDiagnosticsEvent) string {
	summary := strings.TrimSpace(payload.SummaryTitle)
	preview := strings.TrimSpace(payload.SummaryPreview)
	switch {
	case summary != "" && preview != "":
		return summary + ": " + preview
	case summary != "":
		return summary
	default:
		return preview
	}
}

func formatContextSessionHealthSummary(payload ContextDiagnosticsEvent) string {
	parts := []string{formatDiagnosticHeadline(payload, "session health")}
	parts = append(parts, formatDiagnosticEscalation(payload)...)
	if payload.CompactionCount > 0 {
		parts = append(parts, fmt.Sprintf("after %d compaction%s", payload.CompactionCount, PluralSuffix(payload.CompactionCount, "", "s")))
	}
	if notes := joinDiagnosticNotes(payload.Notes); notes != "" {
		parts = append(parts, "notes "+notes)
	}
	return strings.Join(parts, "; ")
}

func formatGenericContextDiagnostics(payload ContextDiagnosticsEvent) string {
	parts := []string{fmt.Sprintf("context diagnostics kind=%s", payload.Kind)}
	if payload.Scope != "" {
		parts = append(parts, fmt.Sprintf("scope=%s", payload.Scope))
	}
	if payload.Turn > 0 {
		parts = append(parts, fmt.Sprintf("turn=%d", payload.Turn))
	}
	parts = append(parts, formatDiagnosticEscalation(payload)...)
	if payload.Truncated {
		parts = append(parts, "truncated=true")
	}
	if len(payload.Notes) > 0 {
		parts = append(parts, fmt.Sprintf("notes=%s", strings.Join(payload.Notes, ";")))
	}
	return strings.Join(parts, " ")
}

func humanizeDiagnosticScope(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return ""
	}
	return strings.ReplaceAll(scope, "_", " ")
}

func joinDiagnosticNotes(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	filtered := make([]string, 0, len(notes))
	for _, note := range notes {
		note = strings.TrimSpace(note)
		if note == "" {
			continue
		}
		filtered = append(filtered, strings.ReplaceAll(note, "=", " "))
	}
	return strings.Join(filtered, ", ")
}

func formatPercent(value float64) string {
	return fmt.Sprintf("%.0f%%", value)
}

func formatDiagnosticHeadline(payload ContextDiagnosticsEvent, subject string) string {
	parts := make([]string, 0, 5)
	if severity := strings.TrimSpace(payload.Severity); severity != "" {
		parts = append(parts, severity+":")
	}
	parts = append(parts, subject)
	if payload.CompactionCount > 0 {
		parts = append(parts, fmt.Sprintf("#%d", payload.CompactionCount))
	}
	if payload.Turn > 0 {
		parts = append(parts, fmt.Sprintf("turn %d", payload.Turn))
	}
	if subject == "compaction" && payload.Severity != "skipped" {
		parts = append(parts, strings.Join(formatCompactionCounts(payload), "; "))
	}
	return strings.Join(parts, " ")
}

// formatCompactionCounts reports what a compaction summarized and what it kept,
// splitting retained user messages into genuine ones and sub-agent results.
func formatCompactionCounts(payload ContextDiagnosticsEvent) []string {
	parts := make([]string, 0, 3)
	if payload.SummarizedMessages > 0 {
		parts = append(parts, fmt.Sprintf("%d messages summarized", payload.SummarizedMessages))
	}
	if payload.RetainedMessages > 0 {
		parts = append(parts, fmt.Sprintf("%d messages retained in %d units", payload.RetainedMessages, payload.RetainedUnits))
	}
	if payload.RetainedUserMessages > 0 || payload.RetainedSubAgentResults > 0 {
		parts = append(parts, fmt.Sprintf("%d user / %d sub-agent result messages retained", payload.RetainedUserMessages, payload.RetainedSubAgentResults))
	}
	return parts
}

func formatDiagnosticEscalation(payload ContextDiagnosticsEvent) []string {
	parts := make([]string, 0, 3)
	if state := strings.TrimSpace(payload.SessionState); state != "" {
		parts = append(parts, "state "+state)
	}
	if guidance := strings.TrimSpace(payload.RestartGuidance); guidance != "" {
		parts = append(parts, guidance)
	}
	if payload.Kind != "session_health" && payload.CompactionCount > 0 {
		parts = append(parts, fmt.Sprintf("compactions %d", payload.CompactionCount))
	}
	return parts
}
