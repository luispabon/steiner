package output

import "time"

func (payload ContextDiagnosticsEvent) toLegacyContextDiagnostics() ContextDiagnosticsEvent {
	if payload.Kind == "" {
		payload.Kind = "diagnostic"
	}
	payload.Notes = append([]string(nil), payload.Notes...)
	payload.Stages = append([]ContextCompactionStage(nil), payload.Stages...)
	payload.SummaryAttemptDetails = append([]CompactionSummaryAttempt(nil), payload.SummaryAttemptDetails...)
	return payload
}

func (payload ContextCompactionEvent) toLegacyContextDiagnostics() ContextDiagnosticsEvent {
	return ContextDiagnosticsEvent{
		Kind:                      "compaction",
		Scope:                     payload.Scope,
		Turn:                      payload.Turn,
		Severity:                  payload.Severity,
		SessionState:              payload.SessionState,
		CompactionCount:           payload.CompactionCount,
		RestartGuidance:           payload.RestartGuidance,
		SummarizedMessages:        payload.SummarizedMessages,
		RetainedMessages:          payload.RetainedMessages,
		RetainedUnits:             payload.RetainedUnits,
		RetainedUserMessages:      payload.RetainedUserMessages,
		RetainedSubAgentResults:   payload.RetainedSubAgentResults,
		RequestBlock:              payload.RequestBlock,
		RequestBlockBytes:         payload.RequestBlockBytes,
		SummaryTitle:              payload.SummaryTitle,
		SummaryPreview:            payload.SummaryPreview,
		SummaryText:               payload.SummaryText,
		SummaryBytes:              payload.SummaryBytes,
		CacheReadTokens:           payload.CacheReadTokens,
		InputTokens:               payload.InputTokens,
		CacheCreateTokens:         payload.CacheCreateTokens,
		CacheReportedInputTokens:  payload.CacheReportedInputTokens,
		PromptTokens:              payload.PromptTokens,
		RawPromptTokens:           payload.RawPromptTokens,
		ContextTokens:             payload.ContextTokens,
		TotalTokens:               payload.TotalTokens,
		Truncated:                 payload.Truncated,
		ContextWindow:             payload.ContextWindow,
		ContextUsagePercent:       payload.ContextUsagePercent,
		CompactionThreshold:       payload.CompactionThreshold,
		CompactionThresholdTokens: payload.CompactionThresholdTokens,
		EstimatorPadTokens:        payload.EstimatorPadTokens,
		Status:                    payload.Status,
		Mode:                      payload.Mode,
		BeforePromptTokens:        payload.BeforePromptTokens,
		BeforeRawPromptTokens:     payload.BeforeRawPromptTokens,
		BeforeUsagePercent:        payload.BeforeUsagePercent,
		AfterPromptTokens:         payload.AfterPromptTokens,
		AfterRawPromptTokens:      payload.AfterRawPromptTokens,
		AfterUsagePercent:         payload.AfterUsagePercent,
		SummaryTokenBudget:        payload.SummaryTokenBudget,
		ThresholdAchieved:         payload.ThresholdAchieved,
		CompactionModel:           payload.CompactionModel,
		CompactionModelAlias:      payload.CompactionModelAlias,
		FallbackStatus:            payload.FallbackStatus,
		FallbackReason:            payload.FallbackReason,
		CompactionResult:          payload.CompactionResult,
		SummaryAttempts:           payload.SummaryAttempts,
		SummaryFailureReason:      payload.SummaryFailureReason,
		SummaryTruncated:          payload.SummaryTruncated,
		SummaryCondensed:          payload.SummaryCondensed,
		ProviderErrorClass:        payload.ProviderErrorClass,
		HTTPStatus:                payload.HTTPStatus,
		SummaryToolCalls:          payload.SummaryToolCalls,
		SummaryAttemptDetails:     append([]CompactionSummaryAttempt(nil), payload.SummaryAttemptDetails...),
		Stages:                    append([]ContextCompactionStage(nil), payload.Stages...),
		Notes:                     append([]string(nil), payload.Notes...),
	}
}

func (payload ContextSessionHealthEvent) toLegacyContextDiagnostics() ContextDiagnosticsEvent {
	return ContextDiagnosticsEvent{
		Kind:            "session_health",
		Scope:           payload.Scope,
		Turn:            payload.Turn,
		Severity:        payload.Severity,
		SessionState:    payload.SessionState,
		CompactionCount: payload.CompactionCount,
		RestartGuidance: payload.RestartGuidance,
		Notes:           append([]string(nil), payload.Notes...),
	}
}

func (payload ContextBudgetEvent) toLegacyContextDiagnostics() ContextDiagnosticsEvent {
	kind := "budget"
	if payload.legacyKind != "" {
		kind = payload.legacyKind
	}
	return ContextDiagnosticsEvent{
		Kind:                      kind,
		Scope:                     payload.Scope,
		Turn:                      payload.Turn,
		BudgetBytes:               payload.BudgetBytes,
		UsedBytes:                 payload.UsedBytes,
		PromptTokens:              payload.PromptTokens,
		RawPromptTokens:           payload.RawPromptTokens,
		ContextTokens:             payload.ContextTokens,
		TotalTokens:               payload.TotalTokens,
		Truncated:                 payload.Truncated,
		ContextWindow:             payload.ContextWindow,
		ContextUsagePercent:       payload.ContextUsagePercent,
		CompactionThreshold:       payload.CompactionThreshold,
		CompactionThresholdTokens: payload.CompactionThresholdTokens,
		EstimatorPadTokens:        payload.EstimatorPadTokens,
		Status:                    payload.Status,
		Notes:                     append([]string(nil), payload.Notes...),
	}
}

func (payload ContextFileAnnotationEvent) toLegacyContextDiagnostics() ContextDiagnosticsEvent {
	return ContextDiagnosticsEvent{
		Kind:     "file_annotation",
		Scope:    payload.Scope,
		Turn:     payload.Turn,
		Severity: payload.Severity,
		Action:   payload.Action,
		Reason:   payload.Reason,
		Path:     payload.Path,
		Notes:    append([]string(nil), payload.Notes...),
	}
}

func contextDiagnosticEvent(payload contextDiagnosticPayload) Event {
	return Event{
		Type:      EventTypeContextDiagnostics,
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	}
}

func contextDiagnosticPayloadForJSON(payload any) any {
	diagnostic, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return payload
	}
	return diagnostic.toLegacyContextDiagnostics()
}

func contextDiagnosticFromLegacy(payload ContextDiagnosticsEvent) contextDiagnosticPayload {
	payload = payload.toLegacyContextDiagnostics()
	switch payload.Kind {
	case "compaction":
		return contextCompactionFromLegacy(payload)
	case "session_health":
		return contextSessionHealthFromLegacy(payload)
	case "budget", "session_loaded":
		return contextBudgetFromLegacy(payload)
	case "file_annotation":
		return contextFileAnnotationFromLegacy(payload)
	default:
		return payload
	}
}

func contextCompactionFromLegacy(payload ContextDiagnosticsEvent) ContextCompactionEvent {
	return ContextCompactionEvent{
		Scope:                     payload.Scope,
		Turn:                      payload.Turn,
		Severity:                  payload.Severity,
		SessionState:              payload.SessionState,
		CompactionCount:           payload.CompactionCount,
		RestartGuidance:           payload.RestartGuidance,
		SummarizedMessages:        payload.SummarizedMessages,
		RetainedMessages:          payload.RetainedMessages,
		RetainedUnits:             payload.RetainedUnits,
		RetainedUserMessages:      payload.RetainedUserMessages,
		RetainedSubAgentResults:   payload.RetainedSubAgentResults,
		RequestBlock:              payload.RequestBlock,
		RequestBlockBytes:         payload.RequestBlockBytes,
		SummaryTitle:              payload.SummaryTitle,
		SummaryPreview:            payload.SummaryPreview,
		SummaryText:               payload.SummaryText,
		SummaryBytes:              payload.SummaryBytes,
		CacheReadTokens:           payload.CacheReadTokens,
		InputTokens:               payload.InputTokens,
		CacheCreateTokens:         payload.CacheCreateTokens,
		CacheReportedInputTokens:  payload.CacheReportedInputTokens,
		PromptTokens:              payload.PromptTokens,
		RawPromptTokens:           payload.RawPromptTokens,
		ContextTokens:             payload.ContextTokens,
		TotalTokens:               payload.TotalTokens,
		Truncated:                 payload.Truncated,
		ContextWindow:             payload.ContextWindow,
		ContextUsagePercent:       payload.ContextUsagePercent,
		CompactionThreshold:       payload.CompactionThreshold,
		CompactionThresholdTokens: payload.CompactionThresholdTokens,
		EstimatorPadTokens:        payload.EstimatorPadTokens,
		Status:                    payload.Status,
		Mode:                      payload.Mode,
		BeforePromptTokens:        payload.BeforePromptTokens,
		BeforeRawPromptTokens:     payload.BeforeRawPromptTokens,
		BeforeUsagePercent:        payload.BeforeUsagePercent,
		AfterPromptTokens:         payload.AfterPromptTokens,
		AfterRawPromptTokens:      payload.AfterRawPromptTokens,
		AfterUsagePercent:         payload.AfterUsagePercent,
		SummaryTokenBudget:        payload.SummaryTokenBudget,
		ThresholdAchieved:         payload.ThresholdAchieved,
		CompactionModel:           payload.CompactionModel,
		CompactionModelAlias:      payload.CompactionModelAlias,
		FallbackStatus:            payload.FallbackStatus,
		FallbackReason:            payload.FallbackReason,
		CompactionResult:          payload.CompactionResult,
		SummaryAttempts:           payload.SummaryAttempts,
		SummaryFailureReason:      payload.SummaryFailureReason,
		SummaryTruncated:          payload.SummaryTruncated,
		SummaryCondensed:          payload.SummaryCondensed,
		ProviderErrorClass:        payload.ProviderErrorClass,
		HTTPStatus:                payload.HTTPStatus,
		SummaryToolCalls:          payload.SummaryToolCalls,
		SummaryAttemptDetails:     append([]CompactionSummaryAttempt(nil), payload.SummaryAttemptDetails...),
		Stages:                    append([]ContextCompactionStage(nil), payload.Stages...),
		Notes:                     append([]string(nil), payload.Notes...),
	}
}

func contextSessionHealthFromLegacy(payload ContextDiagnosticsEvent) ContextSessionHealthEvent {
	return ContextSessionHealthEvent{
		Scope:           payload.Scope,
		Turn:            payload.Turn,
		Severity:        payload.Severity,
		SessionState:    payload.SessionState,
		CompactionCount: payload.CompactionCount,
		RestartGuidance: payload.RestartGuidance,
		Notes:           append([]string(nil), payload.Notes...),
	}
}

func contextBudgetFromLegacy(payload ContextDiagnosticsEvent) ContextBudgetEvent {
	budget := ContextBudgetEvent{
		Scope:                     payload.Scope,
		Turn:                      payload.Turn,
		UsedBytes:                 payload.UsedBytes,
		BudgetBytes:               payload.BudgetBytes,
		PromptTokens:              payload.PromptTokens,
		RawPromptTokens:           payload.RawPromptTokens,
		ContextTokens:             payload.ContextTokens,
		TotalTokens:               payload.TotalTokens,
		Truncated:                 payload.Truncated,
		ContextWindow:             payload.ContextWindow,
		ContextUsagePercent:       payload.ContextUsagePercent,
		CompactionThreshold:       payload.CompactionThreshold,
		CompactionThresholdTokens: payload.CompactionThresholdTokens,
		EstimatorPadTokens:        payload.EstimatorPadTokens,
		Status:                    payload.Status,
		Notes:                     append([]string(nil), payload.Notes...),
	}
	if payload.Kind == "session_loaded" {
		budget.legacyKind = payload.Kind
	}
	return budget
}

func contextFileAnnotationFromLegacy(payload ContextDiagnosticsEvent) ContextFileAnnotationEvent {
	return ContextFileAnnotationEvent{
		Scope:    payload.Scope,
		Turn:     payload.Turn,
		Severity: payload.Severity,
		Action:   payload.Action,
		Reason:   payload.Reason,
		Path:     payload.Path,
		Notes:    append([]string(nil), payload.Notes...),
	}
}

// CloneContextDiagnosticPayload returns a deep-enough clone for diagnostic
// payloads that carry slices.
func CloneContextDiagnosticPayload(payload any) (any, bool) {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return nil, false
	}
	return contextDiagnosticFromLegacy(diag.toLegacyContextDiagnostics()), true
}

// AsContextCompactionEvent converts typed or legacy payloads into a compaction
// diagnostic event when applicable.
func AsContextCompactionEvent(payload any) (ContextCompactionEvent, bool) {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ContextCompactionEvent{}, false
	}
	legacy := diag.toLegacyContextDiagnostics()
	if legacy.Kind != "compaction" {
		return ContextCompactionEvent{}, false
	}
	typed, ok := contextDiagnosticFromLegacy(legacy).(ContextCompactionEvent)
	return typed, ok
}

// AsContextSessionHealthEvent converts typed or legacy payloads into a session
// health diagnostic event when applicable.
func AsContextSessionHealthEvent(payload any) (ContextSessionHealthEvent, bool) {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ContextSessionHealthEvent{}, false
	}
	legacy := diag.toLegacyContextDiagnostics()
	if legacy.Kind != "session_health" {
		return ContextSessionHealthEvent{}, false
	}
	typed, ok := contextDiagnosticFromLegacy(legacy).(ContextSessionHealthEvent)
	return typed, ok
}

// AsContextBudgetEvent converts typed or legacy payloads into a budget
// diagnostic event when applicable.
func AsContextBudgetEvent(payload any) (ContextBudgetEvent, bool) {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ContextBudgetEvent{}, false
	}
	legacy := diag.toLegacyContextDiagnostics()
	if legacy.Kind != "budget" && legacy.Kind != "session_loaded" {
		return ContextBudgetEvent{}, false
	}
	typed, ok := contextDiagnosticFromLegacy(legacy).(ContextBudgetEvent)
	return typed, ok
}

// AsContextFileAnnotationEvent converts typed or legacy payloads into a file
// annotation diagnostic event when applicable.
func AsContextFileAnnotationEvent(payload any) (ContextFileAnnotationEvent, bool) {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ContextFileAnnotationEvent{}, false
	}
	legacy := diag.toLegacyContextDiagnostics()
	if legacy.Kind != "file_annotation" {
		return ContextFileAnnotationEvent{}, false
	}
	typed, ok := contextDiagnosticFromLegacy(legacy).(ContextFileAnnotationEvent)
	return typed, ok
}
