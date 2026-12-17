package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/usagestats"
)

// executeModelCall runs the model-call phase of the turn lifecycle and applies
// the assistant response to the conversation state. It owns:
//   - ModelCallStarted event emission
//   - completeModelCall invocation
//   - cancellation and error handling
//   - token accounting and ModelCallFinished event
//   - AssistantMessage event
//   - assistant transcript and state mutation
//   - StopReason event emission for assistant-only turns
//
// When the response contains tool calls, it returns the response as a local
// value so turnProgressor.advance can pass it to executeToolCalls.
func (p *turnProgressor) executeModelCall(ctx context.Context, state RunState, assembly prompt.Assembly, chatRequest provider.ChatRequest, fit prompt.RequestTokenBudget) (turnOutcome, *provider.ChatResponse) {
	turn := state.TurnCount + 1

	emitEvent(p.request.Events, output.NewModelCallStartedEvent(turn, p.request.ResolvedModel.BackendModelID, len(assembly.Messages)))

	// Pin the issuing generation so its backend state is sent with the request
	// and any state the response returns is written back to this generation.
	issuedGenerationID := state.Lineage.latestGenerationID()
	chatRequest.BackendState = state.Lineage.latestBackendState()

	// Performance timing stays on the real clock. requestAt is the
	// request-clock start recorded in LastMainRequest.
	startTime := time.Now()
	requestAt := requestNow(p.request)
	response, firstChunkTime, err := completeModelCallWithOptions(ctx, p.request, turn, chatRequest, assembly.Blocks, p.request.ModelBudget, &p.skipNonStream, chatExecOptions{prefit: &fit})
	if err != nil {
		// Check for vision capability discovery error; translate to turn-level retry.
		if errors.Is(err, errRetryTurnForVision) {
			return turnOutcome{State: state, Retry: true}, nil
		}
		if p.request.imageDeliveryRequired && errors.Is(err, ErrImagesRequired) {
			// The model rejected a required user image, or was known to drop it:
			// fail closed instead of reporting a delivery that lost the images.
			return p.quarantineImageDelivery(ctx, state, err), nil
		}
		// Hold the text streamed before the failure. The runner does not know yet
		// whether it will retry this turn, so nothing is emitted or committed here.
		// Rule: a later attempt overwrites the pending partial only when it streams
		// text of its own, so text the user already saw survives a retry that
		// fails before streaming anything.
		if content := strings.TrimSpace(response.Message.Content); content != "" {
			state.PendingAssistant = PendingAssistant{Content: response.Message.Content, Turn: turn}
		}
		return p.handleModelCallError(ctx, state, turn, err), nil
	}
	// A successful normal call keeps the signal, so agent-level retries carry it.
	p.historyCompacted = false

	// The delivery this call carried reached the provider: resolve exactly that
	// pending marker, keeping the delivered content unchanged.
	state = p.resolveImageDelivery(state)

	// A successful attempt replaces any pending partial with its own message.
	state.PendingAssistant = PendingAssistant{}

	endTime := time.Now()

	state.LastMainRequest = LastMainRequest{
		At:             requestAt,
		ProviderAlias:  p.request.ResolvedModel.ProviderAlias,
		BackendModelID: p.request.ResolvedModel.BackendModelID,
		PromptCacheKey: p.request.PromptCacheKey,
	}

	response = p.normalizeModelResponse(turn, response)
	p.lastUsage = response.Usage
	p.observeStatefulUsage(response.Usage)
	state.ParentUsage = newParentUsage(p.request, response.Usage)
	if state.ParentUsage != nil {
		state.ParentUsage.StatefulFloor = p.statefulFloor
	}
	state, turnTokens := p.finalizeModelCallState(state, turn, response)
	state.Lineage = state.Lineage.withBackendState(issuedGenerationID, response.BackendState, response.ClearBackendState)
	state.Lineage = state.Lineage.WithCurrentMessages(stripDeferredReadImages(state.Lineage.SummaryPrefixStrippedMessages(), p.visionSubAgentAvailable()))
	state.Conversation = state.Lineage.FullMessages()

	timing := modelCallTiming(startTime, endTime, firstChunkTime, requestAt, turnTokens, p.request.PromptCacheTTL)
	emitEvent(p.request.Events, output.NewModelCallFinishedEvent(p.modelCallFinishedParams(turn, &response, turnTokens, timing, nil)))
	if content := strings.TrimSpace(response.Message.Content); content != "" || len(response.Message.ToolCalls) > 0 {
		emitEvent(p.request.Events, output.NewAssistantMessageEvent(turn, string(response.Message.Role), response.Message.Content))
	}
	commitAssistantTurn(&state, turn, response)

	if len(response.Message.ToolCalls) == 0 {
		return p.finishAssistantOnlyTurn(state), nil
	}

	return turnOutcome{State: state}, &response
}

// modelCallMetrics holds the timing values reported on a model call's finished
// event.
type modelCallMetrics struct {
	durationMs  int64
	ttftMs      int64
	outputTPS   float64
	cacheColdAt time.Time
}

// modelCallTiming derives a call's duration, time to first token, output rate
// and cache expiry from the real-clock samples taken around the provider call.
func modelCallTiming(startTime, endTime, firstChunkTime, requestAt time.Time, turnTokens int, cacheTTL time.Duration) modelCallMetrics {
	metrics := modelCallMetrics{durationMs: endTime.Sub(startTime).Milliseconds()}
	metrics.ttftMs = metrics.durationMs
	if !firstChunkTime.IsZero() {
		metrics.ttftMs = firstChunkTime.Sub(startTime).Milliseconds()
	}
	if metrics.durationMs > 0 && turnTokens > 0 {
		metrics.outputTPS = float64(turnTokens) / (float64(metrics.durationMs) / 1000.0)
	}
	// A positive prompt cache TTL enables the cache expiry estimate: the cache
	// is cold once the TTL has passed since this request. Zero disables it.
	if cacheTTL > 0 {
		metrics.cacheColdAt = requestAt.Add(cacheTTL)
	}
	return metrics
}

// modelCallFinishedParams builds the payload shared by the success, cancellation
// and error paths. A nil response leaves the success metrics zero, as the
// cancellation and error paths report them.
func (p *turnProgressor) modelCallFinishedParams(turn int, response *provider.ChatResponse, turnTokens int, timing modelCallMetrics, err error) output.ModelCallFinishedParams {
	params := output.ModelCallFinishedParams{
		Turn:    turn,
		Model:   p.request.ResolvedModel.BackendModelID,
		Err:     err,
		Success: response != nil && err == nil,
	}
	if response == nil {
		return params
	}
	params.FinishReason = response.FinishReason
	params.ToolCalls = len(response.Message.ToolCalls)
	params.CompletionTokens = turnTokens
	params.PromptTokens = promptUsageTokens(response.Usage)
	params.CacheReadTokens = cacheReadUsageTokens(response.Usage)
	params.CacheCreateTokens = cacheCreateUsageTokens(response.Usage)
	params.CacheReportedInputTokens = cacheReportedInputTokens(response.Usage)
	params.DurationMs = timing.durationMs
	params.TTFTMs = timing.ttftMs
	params.OutputTPS = timing.outputTPS
	params.CacheColdAt = timing.cacheColdAt
	return params
}

// commitAssistantTurn appends a non-empty assistant turn to the conversation
// and lineage.
func commitAssistantTurn(state *RunState, turn int, response provider.ChatResponse) {
	assistant := fromProviderMessage(response.Message)
	assistant.Turn = turn
	assistant = stampMessageTimestamp(assistant)
	if !isStrictlyEmptyAssistant(assistant) {
		state.Conversation = append(state.Conversation, assistant)
		state.Lineage = state.Lineage.WithAppendedMessages([]Message{assistant})
	}
}

func (p *turnProgressor) handleModelCallError(ctx context.Context, state RunState, turn int, err error) turnOutcome {
	if cancelled, ok := contextCancellationState(ctx, state); ok {
		emitEvent(p.request.Events, output.NewModelCallFinishedEvent(p.modelCallFinishedParams(turn, nil, 0, modelCallMetrics{}, nil)))
		emitStop(p.request.Events, cancelled, nil)
		return turnOutcome{State: cancelled, Stop: true}
	}
	if isLimitTimeout(ctx) {
		err = limitTimeoutError(ctx, p.limitTimeout(ctx))
	}
	state.StopReason = StopReasonError
	emitEvent(p.request.Events, output.NewModelCallFinishedEvent(p.modelCallFinishedParams(turn, nil, 0, modelCallMetrics{}, err)))

	return turnOutcome{State: state, Stop: true, Error: err}
}

func (p *turnProgressor) normalizeModelResponse(turn int, response provider.ChatResponse) provider.ChatResponse {
	if response.Message.Role == "" {
		response.Message.Role = provider.MessageRoleAssistant
	}
	response.Message.ToolCalls = withToolCallIDs(response.Message.ToolCalls)
	if response.Message.Content == "" {
		return response
	}
	sanitized, note := processAssistantResponseForContextManager(p.request.ContextManager, turn, response.Message.Content)
	response.Message.Content = sanitized
	if note != "" {
		emitEvent(p.request.Events, output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Turn:     turn,
			Notes:    []string{note},
		}))
	}
	return response
}

func promptUsageTokens(usage *provider.UsageStats) int {
	if usage == nil {
		return 0
	}
	return usage.PromptTokens
}

func cacheReadUsageTokens(usage *provider.UsageStats) int {
	if usage == nil {
		return 0
	}
	return usage.CacheReadInputTokens
}

func cacheCreateUsageTokens(usage *provider.UsageStats) int {
	if usage == nil {
		return 0
	}
	return usage.CacheCreationInputTokens
}

// cacheReportedInputTokens returns usage's prompt-side input total when its
// provider reported cache data, and zero otherwise. Summing it over calls keeps
// calls that reported nothing out of a hit rate's denominator.
func cacheReportedInputTokens(usage *provider.UsageStats) int {
	if usage == nil {
		return 0
	}
	tokens, _ := usagestats.CacheReportedInput(usage.PromptTokens, usage.CacheReadInputTokens, usage.CacheCreationInputTokens, usage.CacheReported)
	return tokens
}

func (p *turnProgressor) finalizeModelCallState(state RunState, turn int, response provider.ChatResponse) (RunState, int) {
	state.TurnCount = turn
	turnTokens := tokenCount(response.Usage)
	state.TokenCount += turnTokens
	if response.Usage != nil {
		nonCached := response.Usage.NonCachedPromptTokens()
		state.InputTokens += nonCached
		state.CacheReadTokens += response.Usage.CacheReadInputTokens
		state.CacheCreateTokens += response.Usage.CacheCreationInputTokens
		state.CacheReportedInputTokens += cacheReportedInputTokens(response.Usage)
	}
	return state, turnTokens
}

func (p *turnProgressor) finishAssistantOnlyTurn(state RunState) turnOutcome {
	state.StopReason = StopReasonComplete
	state.Conversation = stripImagesFromMessages(state.Conversation, p.visionSubAgentAvailable())
	state.Lineage = state.Lineage.WithCurrentMessages(stripImagesFromMessages(state.Lineage.SummaryPrefixStrippedMessages(), p.visionSubAgentAvailable()))
	return turnOutcome{State: state, Stop: true}
}
