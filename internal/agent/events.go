package agent

import (
	"fmt"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

func emitEvent(sink output.EventSink, event output.Event) {
	if sink != nil {
		sink.Emit(event)
	}
}

func emitStop(sink output.EventSink, state RunState, err error) {
	// A pending partial is committed at run exit under its attempted turn, which
	// the run has not counted yet, so the stop event must name the same turn.
	turn := state.TurnCount
	if state.PendingAssistant.Turn > turn {
		turn = state.PendingAssistant.Turn
	}
	emitEvent(sink, output.NewStopReasonEvent(turn, string(state.StopReason), err))
}

// ReportedError is a run error whose stop-reason event the runner has already
// emitted, so callers must not report it again. Unwrap keeps the underlying
// error reachable through errors.Is and errors.As.
type ReportedError struct {
	Err error
}

// Error returns the underlying error's message.
func (e *ReportedError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *ReportedError) Unwrap() error {
	return e.Err
}

func emitRequestTokenDiagnostic(sink output.EventSink, turn int, fit prompt.RequestTokenBudget, truncated bool) {
	if sink == nil {
		return
	}
	status := requestTokenBudgetStatus(fit)
	notes := []string{
		fmt.Sprintf("prompt_tokens=%d", fit.EstimatedPromptTokens),
		fmt.Sprintf("context_usage_percent=%.0f%%", fit.PromptUsage*100),
		fmt.Sprintf("compaction_threshold=%.0f%%", fit.CompactionThreshold*100),
		fmt.Sprintf("estimator_pad_tokens=%d", fit.SafetyMarginTokens),
		fmt.Sprintf("status=%s", status),
	}
	if fit.CompactionThresholdTokens > 0 {
		notes = append(notes, fmt.Sprintf("compaction_threshold_tokens=%d", fit.CompactionThresholdTokens))
	}
	if truncated {
		notes = append(notes, fmt.Sprintf("request exceeds context window: %s", fit.String()))
	}
	emitEvent(sink, output.NewContextTokenBudgetEventWithThreshold(
		string(prompt.ContextSourceConversation),
		turn,
		fit.EstimatedPromptTokens,
		fit.RawEstimatedPromptTokens,
		fit.ContextSize,
		fit.PromptUsage*100,
		fit.CompactionThreshold*100,
		fit.CompactionThresholdTokens,
		fit.SafetyMarginTokens,
		fit.TotalTokens,
		status,
		truncated,
		notes...,
	))
}

func emitCompactionStartedEvent(sink output.EventSink, turn int) {
	if sink == nil {
		return
	}
	emitEvent(sink, output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:     "compaction",
		Scope:    "conversation",
		Turn:     turn,
		Severity: "compacting",
		Notes:    []string{"starting compaction"},
	}))
	emitEvent(sink, output.NewContextSessionHealthEvent(output.ContextSessionHealthParams{
		Scope:           "conversation",
		Turn:            turn,
		Severity:        "compacting",
		SessionState:    "compacting",
		RestartGuidance: "compacting in progress",
		Notes:           []string{"starting compaction"},
	}))
}

// emitCompactionSkippedEvent closes a started compaction when no stage applied,
// so consumers clear the compacting state without reporting a compaction. model
// and alias name the main model that holds the conversation, with alias empty
// for a raw reference. fallbackReason explains a discarded fallback and is empty
// otherwise. A non-empty fallbackReason reports the fallback as skipped.
func emitCompactionSkippedEvent(sink output.EventSink, turn int, model, alias, fallbackReason string) {
	payload := output.ContextDiagnosticsEvent{
		Kind:                 "compaction",
		Scope:                "conversation",
		Turn:                 turn,
		Severity:             "skipped",
		CompactionModel:      model,
		CompactionModelAlias: alias,
		Notes:                []string{"compaction skipped: no stage applied"},
	}
	if fallbackReason != "" {
		payload.FallbackStatus = output.CompactionFallbackSkipped
		payload.FallbackReason = fallbackReason
	}
	emitEvent(sink, output.NewContextDiagnosticsEvent(payload))
}

// emitCompactionFallbackSelectedEvent announces the fallback model a compaction
// operation will run on, before its summary calls. model is canonical
// ProviderAlias/BackendModelID and alias is the configured reference, empty for
// a raw one. No session health event is emitted: the compacting state belongs to
// the start and finish events.
func emitCompactionFallbackSelectedEvent(sink output.EventSink, turn int, model, alias, reason string) {
	if sink == nil {
		return
	}
	emitEvent(sink, output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:                 "compaction",
		Scope:                "conversation",
		Turn:                 turn,
		Severity:             "compacting",
		CompactionModel:      model,
		CompactionModelAlias: alias,
		FallbackStatus:       output.CompactionFallbackUsed,
		FallbackReason:       reason,
		Notes:                []string{"compacting on fallback model"},
	}))
}

type compactionDiagnosticsParams struct {
	turn               int
	compactionCount    int
	beforeFit          prompt.RequestTokenBudget
	afterFit           prompt.RequestTokenBudget
	mode               prompt.CompactionMode
	summaryTokenBudget int
	summarizedMessages int
	retainedMessages   []Message
	requestBlock       string
	requestBlockBytes  int
	candidate          ConversationCandidate
	summaryText        string
	summaryTruncated   bool
	summaryCondensed   bool
	promptText         string
	usage              *provider.UsageStats
	// cacheReportedInputTokens is the summed prompt-side input total of the
	// summary calls whose provider reported cache data.
	cacheReportedInputTokens int
	compactionModel          string
	compactionModelAlias     string
	fallbackStatus           string
	fallbackReason           string
	stages                   []output.ContextCompactionStage
}

// compactionDiagnosticsValues holds the values derived once for both the
// compaction diagnostics event and its session health event.
type compactionDiagnosticsValues struct {
	escalation              compactionEscalation
	retainedUserMessages    int
	retainedSubAgentResults int
	retainedUnits           int
	summaryBody             string
	cacheReadTokens         int
	inputTokens             int
	cacheCreateTokens       int
	notes                   []string
}

func emitCompactionDiagnostics(sink output.EventSink, params compactionDiagnosticsParams) {
	if sink == nil {
		return
	}
	values := compactionDiagnosticsSummary(params)
	emitEvent(sink, output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:                      "compaction",
		Scope:                     "conversation",
		Turn:                      params.turn,
		Severity:                  values.escalation.Severity,
		SessionState:              values.escalation.SessionState,
		CompactionCount:           params.compactionCount,
		RestartGuidance:           values.escalation.RestartGuidance,
		SummarizedMessages:        params.summarizedMessages,
		RetainedMessages:          len(params.retainedMessages),
		RetainedUnits:             values.retainedUnits,
		RetainedUserMessages:      values.retainedUserMessages,
		RetainedSubAgentResults:   values.retainedSubAgentResults,
		RequestBlock:              params.requestBlock,
		RequestBlockBytes:         params.requestBlockBytes,
		SummaryTitle:              "compacted conversation history",
		SummaryPreview:            summarizeTextPreview(params.summaryText, 120),
		SummaryText:               params.summaryText,
		SummaryTruncated:          params.summaryTruncated,
		SummaryCondensed:          params.summaryCondensed,
		SummaryBytes:              len(values.summaryBody),
		CacheReadTokens:           values.cacheReadTokens,
		InputTokens:               values.inputTokens,
		CacheCreateTokens:         values.cacheCreateTokens,
		CacheReportedInputTokens:  params.cacheReportedInputTokens,
		Mode:                      string(params.mode),
		BeforePromptTokens:        params.beforeFit.EstimatedPromptTokens,
		BeforeRawPromptTokens:     params.beforeFit.RawEstimatedPromptTokens,
		BeforeUsagePercent:        params.beforeFit.PromptUsage * 100,
		AfterPromptTokens:         params.afterFit.EstimatedPromptTokens,
		AfterRawPromptTokens:      params.afterFit.RawEstimatedPromptTokens,
		AfterUsagePercent:         params.afterFit.PromptUsage * 100,
		SummaryTokenBudget:        params.summaryTokenBudget,
		ThresholdAchieved:         compactionThresholdAchieved(params.afterFit),
		PromptTokens:              params.afterFit.EstimatedPromptTokens,
		RawPromptTokens:           params.afterFit.RawEstimatedPromptTokens,
		ContextWindow:             params.afterFit.ContextSize,
		ContextUsagePercent:       params.afterFit.PromptUsage * 100,
		CompactionThreshold:       params.afterFit.CompactionThreshold * 100,
		CompactionThresholdTokens: params.afterFit.CompactionThresholdTokens,
		EstimatorPadTokens:        params.afterFit.SafetyMarginTokens,
		Status:                    requestTokenBudgetStatus(params.afterFit),
		Truncated:                 params.afterFit.ContextSize > 0 && params.afterFit.TotalTokens > params.afterFit.ContextSize,
		CompactionModel:           params.compactionModel,
		CompactionModelAlias:      params.compactionModelAlias,
		FallbackStatus:            params.fallbackStatus,
		FallbackReason:            params.fallbackReason,
		Stages:                    params.stages,
		Notes:                     values.notes,
	}))
	emitSessionHealthForCompaction(sink, params, values)
}

// compactionDiagnosticsSummary derives the escalation, retained counts, cache
// tokens and notes shared by the compaction diagnostics and session health
// events.
func compactionDiagnosticsSummary(params compactionDiagnosticsParams) compactionDiagnosticsValues {
	var values compactionDiagnosticsValues
	if params.usage != nil {
		values.cacheReadTokens = params.usage.CacheReadInputTokens
		values.inputTokens = params.usage.NonCachedPromptTokens()
		values.cacheCreateTokens = params.usage.CacheCreationInputTokens
	}

	values.escalation = compactionEscalationForFit(params.compactionCount, params.afterFit)
	values.retainedUserMessages, values.retainedSubAgentResults = countRetainedUserMessages(params.retainedMessages)
	values.retainedUnits = len(splitCompactionTurns(params.retainedMessages))
	// SummaryBytes measures the summary text alone. The verbatim request block
	// has its own reported size, whether the block was kept or dropped.
	values.summaryBody, _, _ = SplitRequestBlock(params.summaryText)
	values.notes = []string{
		fmt.Sprintf("source generation=%d view=%s", params.candidate.GenerationID, params.candidate.View),
		fmt.Sprintf("mode=%s", params.mode),
		fmt.Sprintf("before prompt_tokens=%d context_usage_percent=%.0f%%", params.beforeFit.EstimatedPromptTokens, params.beforeFit.PromptUsage*100),
		fmt.Sprintf("after prompt_tokens=%d context_usage_percent=%.0f%%", params.afterFit.EstimatedPromptTokens, params.afterFit.PromptUsage*100),
		fmt.Sprintf("retained_units=%d", values.retainedUnits),
		fmt.Sprintf("request_block=%s", params.requestBlock),
		fmt.Sprintf("summary_token_budget=%d", params.summaryTokenBudget),
		fmt.Sprintf("threshold_achieved=%t", compactionThresholdAchieved(params.afterFit)),
	}
	if params.promptText != "" {
		values.notes = append(values.notes, "prompt="+params.promptText)
	}
	return values
}

// emitSessionHealthForCompaction emits the session health event that follows a
// compaction diagnostics event.
func emitSessionHealthForCompaction(sink output.EventSink, params compactionDiagnosticsParams, values compactionDiagnosticsValues) {
	emitEvent(sink, output.NewContextSessionHealthEvent(output.ContextSessionHealthParams{
		Scope:           "conversation",
		Turn:            params.turn,
		CompactionCount: params.compactionCount,
		Severity:        values.escalation.Severity,
		SessionState:    values.escalation.SessionState,
		RestartGuidance: values.escalation.RestartGuidance,
		Notes:           values.notes,
	}))
}

// countRetainedUserMessages splits retained user-role messages into genuine
// user messages and synthetic sub-agent result deliveries.
func countRetainedUserMessages(messages []Message) (user, subAgentResults int) {
	for _, message := range messages {
		switch {
		case IsRealUserMessage(message):
			user++
		case message.Role == MessageRoleUser && message.Source == MessageSourceSubAgentResult:
			subAgentResults++
		}
	}
	return user, subAgentResults
}

func requestTokenBudgetStatus(fit prompt.RequestTokenBudget) string {
	switch {
	case fit.ContextSize <= 0:
		return "unknown_context"
	case fit.EstimatedPromptTokens > fit.HardLimitTokens:
		return "hard_limit"
	case fit.ShouldCompact:
		return "compact"
	default:
		return "ok"
	}
}

func compactionThresholdAchieved(fit prompt.RequestTokenBudget) bool {
	if fit.ContextSize <= 0 {
		return false
	}
	if fit.CompactionThresholdTokens > 0 {
		return fit.EstimatedPromptTokens <= fit.CompactionThresholdTokens
	}
	return fit.PromptUsage <= fit.CompactionThreshold
}

func emitAssemblyDiagnostics(sink output.EventSink, opts prompt.AssemblyOptions, turn int, assembly prompt.Assembly) {
	if sink == nil {
		return
	}

	budgets := diagnosticBudgets(opts)
	for _, block := range assembly.Blocks {
		if !block.Truncated {
			continue
		}

		notes := make([]string, 0, 2)
		if block.Path != "" {
			notes = append(notes, "path="+block.Path)
		}

		emitEvent(sink, output.NewContextBudgetEvent(
			string(block.Source),
			turn,
			block.ByteSize,
			budgetForSource(budgets, block.Source),
			true,
			notes...,
		))
	}
}

func diagnosticBudgets(opts prompt.AssemblyOptions) prompt.SourceBudgetModel {
	defaults := prompt.DefaultAssemblyPolicy().Budgets
	budgets := opts.Policy.Budgets

	if opts.ProjectContextBudgetBytes > 0 {
		budgets.ProjectContextBytes = opts.ProjectContextBudgetBytes
	} else if budgets.ProjectContextBytes == 0 {
		budgets.ProjectContextBytes = defaults.ProjectContextBytes
	}
	if budgets.SkillBytes == 0 {
		budgets.SkillBytes = defaults.SkillBytes
	}

	return budgets
}

func budgetForSource(budgets prompt.SourceBudgetModel, source prompt.ContextSource) int {
	switch source {
	case prompt.ContextSourceProjectContext:
		return budgets.ProjectContextBytes
	case prompt.ContextSourceSkill:
		return budgets.SkillBytes
	default:
		return 0
	}
}
