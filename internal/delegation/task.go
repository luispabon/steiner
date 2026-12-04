package delegation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// AgentRunner defines the contract for executing an agent with a given request.
type AgentRunner interface {
	// Run executes the agent and returns the final state.
	Run(ctx context.Context, req agent.RunRequest) (agent.RunState, error)
}

// usageLimitDelegateNotice tells the parent how to proceed when a child hit a
// provider usage limit. It deliberately names neither times nor profiles.
const usageLimitDelegateNotice = "To continue now, delegate a fresh sub-agent; new sub-agents use the currently configured model. If that also reports a usage limit, stop delegating and tell the user."

// turnBudgetNoticeFunc builds an agent.RunRequest.TurnBudgetNotice closure.
func turnBudgetNoticeFunc() func(turnsUsed, maxTurns int) string {
	return func(turnsUsed, maxTurns int) string {
		return fmt.Sprintf("You have used %d of %d turns (%d remaining). Finish the highest-value remaining work now, then report status and what is left, rather than continuing to explore.",
			turnsUsed, maxTurns, maxTurns-turnsUsed)
	}
}

func truncateTaskPreview(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max < 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

func emitDelegateStarted(events output.EventSink, spec Spec, modelAlias string, agentType AgentType) {
	if events == nil {
		return
	}
	event := output.NewDelegationStartedEvent(specOccurrence(spec), truncateTaskPreview(spec.Task, 120), modelAlias, string(agentType))
	event = output.WithAgentScope(event, spec.AgentID)
	event = output.WithAgentTypeScope(event, string(agentType))
	events.Emit(event)
}

func emitDelegateStopped(events output.EventSink, spec Spec, agentType AgentType) {
	if events == nil {
		return
	}
	event := output.NewStopReasonEvent(0, "cancelled", nil)
	event = output.WithAgentScope(event, spec.AgentID)
	event = output.WithAgentTypeScope(event, string(agentType))
	events.Emit(event)
}

// emitDelegateCancelled emits the terminal completion event for a child
// cancelled before dispatch. That path never reaches SpawnDelegate, so without
// this event roster consumers keep the occurrence running. The child never ran,
// so usage counts stay zero.
func emitDelegateCancelled(events output.EventSink, spec Spec, agentType AgentType) {
	if events == nil {
		return
	}
	event := output.NewDelegationCompleteEvent(output.DelegationCompleteParams{
		DelegationOccurrence: specOccurrence(spec),
		AgentType:            string(agentType),
		Status:               string(StatusCancelled),
	})
	event = output.WithAgentScope(event, spec.AgentID)
	event = output.WithAgentTypeScope(event, string(agentType))
	events.Emit(event)
}

func emitDelegateFailed(events output.EventSink, spec Spec, agentType AgentType, errMsg string) {
	if events == nil {
		return
	}
	// Setup-failure sites call this before the child ever ran, so advisor usage
	// is always zero here; post-run failures set advisor fields directly (see
	// SpawnDelegate).
	event := output.NewDelegationFailedEvent(output.DelegationFailedParams{
		DelegationOccurrence: specOccurrence(spec),
		TaskPreview:          truncateTaskPreview(spec.Task, 120),
		Error:                errMsg,
	})
	event = output.WithAgentScope(event, spec.AgentID)
	event = output.WithAgentTypeScope(event, string(agentType))
	events.Emit(event)
}

// advisorFieldsOf extracts the advisor budget/uses/denied counters from a
// delegation Result carried in a tool.ExecutionResult, returning zeros when
// the value isn't a Result.
func advisorFieldsOf(result tool.ExecutionResult) (budget, uses, denied int) {
	if dr, ok := result.Value.(Result); ok {
		return dr.AdvisorBudget, dr.AdvisorUses, dr.AdvisorDenied
	}
	return 0, 0, 0
}

func cancelledBeforeDispatchResult(agentID string) tool.ExecutionResult {
	result := Result{
		AgentID:          agentID,
		Status:           StatusCancelled,
		SessionResumable: false,
		Reason:           "delegation cancelled before dispatch",
	}
	return tool.ExecutionResult{
		Value: result,
		Retention: &tool.ToolRetention{
			Kind:    tool.RetentionKindDelegateSummary,
			AgentID: result.AgentID,
			Status:  string(result.Status),
		},
	}
}

// SpawnDelegate executes a child agent with the given specification and runner.
//
//nolint:gocyclo // delegation lifecycle branches cover setup, execution, remediation, and retention.
func SpawnDelegate(ctx context.Context, spec Spec, req agent.RunRequest, runner AgentRunner, events output.EventSink, logger *TraceLogger, opts ...spawnOption) (tool.ExecutionResult, agent.RunState, TokenUsage, error) {
	var o spawnOptions
	for _, opt := range opts {
		opt(&o)
	}

	tc := newTraceCollector(spec.AgentID, spec.Task)

	childCtx := ctx
	var cancel context.CancelFunc
	if spec.Limits.Timeout > 0 {
		childCtx, cancel = context.WithTimeout(ctx, spec.Limits.Timeout)
		defer cancel()
		tc.add("setup", "timeout applied", map[string]any{"timeout": spec.Limits.Timeout.String()})
	}

	tc.add("start", "delegation started", map[string]any{
		"max_turns":   req.Limits.MaxTurns,
		"max_tokens":  req.Limits.MaxTokens,
		"has_timeout": spec.Limits.Timeout > 0,
	})

	req.TurnBudgetNotice = turnBudgetNoticeFunc()
	// A child's provider comes from the runtime factory and is not cache-owned, so
	// its WebSocket connection closes when the child's last run ends instead of
	// staying alive for the life of the process. Remediation reruns the same
	// request, so the release is deferred past it. An async child's job calls
	// SpawnDelegate on a supervisor worker, so the release still lands after that
	// worker's run rather than at dispatch.
	defer provider.ReleaseConnection(req.Provider)
	state, err := runner.Run(childCtx, req)
	// Snapshot the child context as the run returns, before the deferred
	// timeout cancel fires. A provider transport timeout (for example an HTTP
	// header timeout) wraps context.DeadlineExceeded while the child context is
	// still live, so classification must read the context, not the error.
	childCtxErr := childCtx.Err()

	runUsage := tokenUsageOf(state)
	tc.add("child_run_complete", "child run finished", runStateFields(err, childCtxErr, state))

	if err != nil {
		failedResult := finalizeDelegateFailure(spec, state, runUsage, err, childCtxErr, events, tc, logger)

		return failedResult, state, runUsage, nil
	}

	state, runUsage, result := applyRemediationResult(childCtx, spec, req, runner, state, runUsage, o.remediation, tc)
	result.AdvisorBudget = spec.AdvisorBudget

	tc.add("result", "status mapped", map[string]any{
		"status":      string(result.Status),
		"stop_reason": string(state.StopReason),
		"turns_used":  result.TurnCount,
		"tokens_used": result.TokenCount,
		"has_output":  strings.TrimSpace(result.Output) != "",
	})

	tc.add("result_final", "final result", map[string]any{"tokens_used": result.TokenCount, "status": string(result.Status)})
	if result.Status == StatusCancelled {
		// Cancellation: a reason that tells the parent the session can be
		// resumed with follow_up.
		result.Reason = cancelledDelegateReason(state, spec.PriorTurnCount)
		result.SessionResumable = true
	}
	result.Output = appendAdvisorSummaryLine(result.Output, result.AdvisorUses, result.AdvisorDenied)
	if events != nil {
		events.Emit(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{
			DelegationOccurrence:     specOccurrence(spec),
			Status:                   string(result.Status),
			TurnCount:                result.TurnCount,
			TokenCount:               result.TokenCount,
			ToolCallCount:            result.ToolCallCount,
			Output:                   result.Output,
			InputTokens:              result.InputTokens,
			CacheReadTokens:          result.CacheReadTokens,
			CacheCreateTokens:        result.CacheCreateTokens,
			CacheReportedInputTokens: result.CacheReportedInputTokens,
			AdvisorBudget:            result.AdvisorBudget,
			AdvisorUses:              result.AdvisorUses,
			AdvisorDenied:            result.AdvisorDenied,
		}))
	}
	if fields := toolCallTraceFields(spec.AgentID); fields != nil {
		tc.add("tool_calls", "per-tool-call trace recorded", fields)
	}

	logger.WriteTrace(tc)

	executionResult := tool.ExecutionResult{
		Value: result,
		Retention: &tool.ToolRetention{
			Kind:       tool.RetentionKindDelegateSummary,
			AgentID:    result.AgentID,
			Status:     string(result.Status),
			TurnCount:  result.TurnCount,
			TokenCount: result.TokenCount,
		},
	}

	return executionResult, state, runUsage, nil
}

func applyRemediationResult(
	ctx context.Context,
	spec Spec,
	req agent.RunRequest,
	runner AgentRunner,
	state agent.RunState,
	runUsage TokenUsage,
	remediation *RemediationConfig,
	tc *traceCollector,
) (agent.RunState, TokenUsage, Result) {
	var remediationResult Result
	if remediation != nil {
		state, runUsage, remediationResult, _, _ = applyRemediation(ctx, spec, req, runner, state, runUsage, remediation, tc)
	}

	total := spec.PriorTokenUsage.Add(runUsage)
	result := buildResultWithTrace(spec.AgentID, state, spec.PriorTurnCount, tc, total)
	if remediation != nil {
		result.Status = remediationResult.Status
		result.Output = remediationResult.Output
		result.Warnings = remediationResult.Warnings
		result.SessionResumable = remediationResult.SessionResumable
	}
	return state, runUsage, result
}

func finalizeDelegateFailure(spec Spec, state agent.RunState, runUsage TokenUsage, err, childCtxErr error, events output.EventSink, tc *traceCollector, logger *TraceLogger) tool.ExecutionResult {
	result := failedDelegateExecution(spec, state, runUsage, err, childCtxErr, tc, logger)
	if events != nil {
		budget, uses, denied := advisorFieldsOf(result)
		events.Emit(output.NewDelegationFailedEvent(output.DelegationFailedParams{
			DelegationOccurrence: specOccurrence(spec),
			TaskPreview:          truncateTaskPreview(spec.Task, 120),
			Error:                err.Error(),
			AdvisorBudget:        budget,
			AdvisorUses:          uses,
			AdvisorDenied:        denied,
		}))
	}
	return result
}

// failedDelegateExecution classifies a failed child run. childCtxErr is the
// child context's snapshot taken when the run returned; it decides cancellation
// and deadline outcomes so provider errors that wrap a context error (such as a
// transport header timeout on a live context) stay StatusFailed.
func failedDelegateExecution(spec Spec, state agent.RunState, runUsage TokenUsage, err, childCtxErr error, tc *traceCollector, logger *TraceLogger) tool.ExecutionResult {
	status := StatusFailed
	stopReason := ""
	ctxCancelled := errors.Is(childCtxErr, context.Canceled)
	ctxDeadline := errors.Is(childCtxErr, context.DeadlineExceeded)
	usefulActivity := delegateHasUsefulActivity(state, spec.PriorTurnCount)
	if ctxCancelled || ctxDeadline {
		if usefulActivity {
			status = StatusPartial
			if ctxCancelled {
				stopReason = "cancelled"
			} else {
				stopReason = "limit reached"
			}
		} else {
			status = StatusCancelled
			if ctxDeadline {
				stopReason = "limit reached"
			}
		}
	}

	tc.add("failed", "delegation failed", map[string]any{
		"error":             err.Error(),
		"status":            string(status),
		"context_cancelled": ctxCancelled,
		"context_deadline":  ctxDeadline,
		"child_stop_reason": string(state.StopReason),
		"child_turns":       state.TurnCount,
		"child_tokens":      runUsage.OutputTokens,
		"useful_activity":   usefulActivity,
	})

	advisorUses, advisorDenied := countAdvisorUsage(state.Conversation)
	total := spec.PriorTokenUsage.Add(runUsage)
	result := Result{
		AgentID:                  spec.AgentID,
		Status:                   status,
		TurnCount:                state.TurnCount,
		TokenCount:               total.OutputTokens,
		InputTokens:              total.InputTokens,
		CacheReadTokens:          total.CacheReadTokens,
		CacheCreateTokens:        total.CacheCreateTokens,
		CacheReportedInputTokens: total.CacheReportedInputTokens,
		ToolCallCount:            countToolCalls(state.Conversation),
		StopReason:               stopReason,
		SessionResumable:         ctxCancelled || ctxDeadline,
		AdvisorBudget:            spec.AdvisorBudget,
		AdvisorUses:              advisorUses,
		AdvisorDenied:            advisorDenied,
	}
	if msg, ok := lastRunAssistantMessage(state.Conversation, spec.PriorTurnCount); ok {
		result.Output = msg.Content
	}

	result.repeatedToolFailure = status == StatusFailed && repeatedToolFailureOf(err)
	result.Reason = failedDelegateReason(err, childCtxErr, state, spec.PriorTurnCount)
	result.truncationNotice = interruptedOutputNotice(state, spec.PriorTurnCount)

	if fields := toolCallTraceFields(spec.AgentID); fields != nil {
		tc.add("tool_calls", "per-tool-call trace recorded", fields)
	}

	logger.WriteTrace(tc)

	return tool.ExecutionResult{
		Value: result,
		Retention: &tool.ToolRetention{
			Kind:       tool.RetentionKindDelegateSummary,
			AgentID:    result.AgentID,
			Status:     string(result.Status),
			TurnCount:  result.TurnCount,
			TokenCount: result.TokenCount,
		},
	}
}

func delegateHasUsefulActivity(state agent.RunState, priorTurns int) bool {
	// A completed turn is activity even when compaction summarized the output
	// and tool calls that would otherwise show it.
	if runTurnCount(state, priorTurns) > 0 {
		return true
	}
	if msg, ok := lastRunAssistantMessage(state.Conversation, priorTurns); ok && strings.TrimSpace(msg.Content) != "" {
		return true
	}
	return countRunToolCalls(state.Conversation, priorTurns) > 0
}

// repeatedToolFailureOf reports whether err is the child runner's typed
// repeated-tool-failure stop. A usage limit and a child-context cancellation
// carry their own guidance, so neither is reported as a repeated failure.
func repeatedToolFailureOf(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := provider.AsUsageLimit(err); ok {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var repeated *agent.RepeatedToolFailureError
	return errors.As(err, &repeated)
}

// failedDelegateReason builds the failure explanation surfaced to the parent
// model, including the tool activity recorded before the failure and the
// preserved-session resume notice for child-context cancellation. childCtxErr is
// the child context snapshot, so a provider timeout does not claim the session
// is resumable.
func failedDelegateReason(err, childCtxErr error, state agent.RunState, priorTurns int) string {
	parts := []string{fmt.Sprintf("delegation failed: %s", err.Error())}
	if toolCount := countRunToolCalls(state.Conversation, priorTurns); toolCount > 0 {
		parts = append(parts, fmt.Sprintf("activity before failure: %d tool call(s)", toolCount))
	}
	// Cancellation preserves the child session; surface that to the parent so it
	// does not conclude the session is gone and start a new delegation.
	if errors.Is(childCtxErr, context.Canceled) || errors.Is(childCtxErr, context.DeadlineExceeded) {
		parts = append(parts, "the child session is preserved and can be resumed with follow_up using the same agent_id")
	}
	if _, ok := provider.AsUsageLimit(err); ok {
		parts = append(parts, usageLimitDelegateNotice)
	}
	if notice := interruptedOutputNotice(state, priorTurns); notice != "" {
		parts = append(parts, notice)
	}
	return strings.Join(parts, "\n")
}

// cancelledDelegateReason builds the deterministic cancellation explanation
// surfaced to the parent model. Turn and tool counts are run-local. A run that
// completed turns never claims to have done no work, even when compaction
// summarized the messages that recorded it. The last tool is named without
// previewing arguments, and the explanation always carries the resume notice.
func cancelledDelegateReason(state agent.RunState, priorTurns int) string {
	runTurns := runTurnCount(state, priorTurns)
	toolCount := countRunToolCalls(state.Conversation, priorTurns)
	if runTurns == 0 && toolCount == 0 {
		// No turn completed in this run, so it had no chance to act. The child
		// session is still preserved by SpawnDelegate, so the parent can resume
		// it with follow_up. Spell that out so the parent does not conclude the
		// session is gone. Scope the claim to this run: earlier runs may have
		// done work.
		return "cancelled before this run did any work; the child session is preserved and can be resumed with follow_up using the same agent_id"
	}
	if toolCount == 0 {
		// This run completed turns but no tool call is left in the retained
		// conversation. Compaction may have summarized them, so report the turns
		// instead of presenting the run as tool-free work.
		return fmt.Sprintf("cancelled after %d turns; no tool calls remain in the retained conversation; the child session is preserved and can be resumed with follow_up", runTurns)
	}
	msg, ok := lastRunAssistantMessage(state.Conversation, priorTurns)
	if !ok || len(msg.ToolCalls) == 0 {
		return fmt.Sprintf("cancelled after %d turns, %d tool call(s); the child session is preserved and can be resumed with follow_up", runTurns, toolCount)
	}
	last := msg.ToolCalls[len(msg.ToolCalls)-1]
	return fmt.Sprintf("cancelled after %d turns, %d tool call(s); last activity: %s; the child session is preserved and can be resumed with follow_up",
		runTurns, toolCount, last.Name)
}

// runStateFields builds trace fields from a child run's outcome. childCtxErr is
// the child context snapshot taken when the run returned, so the context flags
// describe the context rather than a provider error that wraps one.
func runStateFields(err, childCtxErr error, state agent.RunState) map[string]any {
	fields := map[string]any{
		"stop_reason": string(state.StopReason),
		"turns":       state.TurnCount,
		"tokens":      state.TokenCount,
	}
	if err != nil {
		fields["error"] = err.Error()
		fields["is_context_cancelled"] = errors.Is(childCtxErr, context.Canceled)
		fields["is_context_deadline"] = errors.Is(childCtxErr, context.DeadlineExceeded)
	}
	if childCtxErr != nil {
		fields["ctx_err"] = childCtxErr.Error()
	}
	fields["last_msg_has_tools"] = lastMessageHasTools(state)
	return fields
}

func lastMessageHasTools(state agent.RunState) bool {
	msg, ok := agent.LastAssistantMessage(state.Conversation)
	if !ok {
		return false
	}
	return len(msg.ToolCalls) > 0
}
