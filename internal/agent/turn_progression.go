package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/usagestats"
)

// compactConversationFn is the compaction operation decoupled from *Runner.
// It matches the signature of Runner.compactConversationForBudget. attempted
// reports whether a candidate was processed; applied reports whether its
// compaction changed the conversation; fallbackReason explains an attempt that
// applied nothing. A candidate that was attempted but not applied is marked in
// skipped, so the caller's retry moves to the next one.
type compactConversationFn func(ctx context.Context, req RunRequest, state *RunState, turn int, beforeFit *prompt.RequestTokenBudget, skipped map[string]bool, compactionCount *int) (attempted, applied bool, fallbackReason string, err error)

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
	durationMs := endTime.Sub(startTime).Milliseconds()

	state.LastMainRequest = LastMainRequest{
		At:             requestAt,
		ProviderAlias:  p.request.ResolvedModel.ProviderAlias,
		BackendModelID: p.request.ResolvedModel.BackendModelID,
		PromptCacheKey: p.request.PromptCacheKey,
	}

	response = p.normalizeModelResponse(state, turn, response)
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

	ttftMs := durationMs
	if !firstChunkTime.IsZero() {
		ttftMs = firstChunkTime.Sub(startTime).Milliseconds()
	}
	var outputTPS float64
	if durationMs > 0 && turnTokens > 0 {
		outputTPS = float64(turnTokens) / (float64(durationMs) / 1000.0)
	}

	// A positive prompt cache TTL enables the cache expiry estimate: the cache
	// is cold once the TTL has passed since this request. Zero disables it.
	var cacheColdAt time.Time
	if p.request.PromptCacheTTL > 0 {
		cacheColdAt = requestAt.Add(p.request.PromptCacheTTL)
	}

	emitEvent(p.request.Events, output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{
		Turn:                     turn,
		Model:                    p.request.ResolvedModel.BackendModelID,
		FinishReason:             response.FinishReason,
		ToolCalls:                len(response.Message.ToolCalls),
		CompletionTokens:         turnTokens,
		PromptTokens:             promptUsageTokens(response.Usage),
		CacheReadTokens:          cacheReadUsageTokens(response.Usage),
		CacheCreateTokens:        cacheCreateUsageTokens(response.Usage),
		CacheReportedInputTokens: cacheReportedInputTokens(response.Usage),
		DurationMs:               durationMs,
		TTFTMs:                   ttftMs,
		OutputTPS:                outputTPS,
		Success:                  true,
		CacheColdAt:              cacheColdAt,
	}))
	if content := strings.TrimSpace(response.Message.Content); content != "" || len(response.Message.ToolCalls) > 0 {
		emitEvent(p.request.Events, output.NewAssistantMessageEvent(turn, string(response.Message.Role), response.Message.Content))
	}
	assistant := fromProviderMessage(response.Message)
	assistant.Turn = turn
	assistant = stampMessageTimestamp(assistant)
	if !isStrictlyEmptyAssistant(assistant) {
		state.Conversation = append(state.Conversation, assistant)
		state.Lineage = state.Lineage.WithAppendedMessages([]Message{assistant})
	}

	if len(response.Message.ToolCalls) == 0 {
		return p.finishAssistantOnlyTurn(ctx, state, turn, response), nil
	}

	return turnOutcome{State: state}, &response
}

func (p *turnProgressor) handleModelCallError(ctx context.Context, state RunState, turn int, err error) turnOutcome {
	if cancelled, ok := contextCancellationState(ctx, state); ok {
		emitEvent(p.request.Events, output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{
			Turn:  turn,
			Model: p.request.ResolvedModel.BackendModelID,
		}))
		emitStop(p.request.Events, cancelled, nil)
		return turnOutcome{State: cancelled, Stop: true}
	}
	if isLimitTimeout(ctx) {
		err = limitTimeoutError(ctx, p.limitTimeout(ctx))
	}
	state.StopReason = StopReasonError
	emitEvent(p.request.Events, output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{
		Turn:  turn,
		Model: p.request.ResolvedModel.BackendModelID,
		Err:   err,
	}))

	return turnOutcome{State: state, Stop: true, Error: err}
}

func (p *turnProgressor) normalizeModelResponse(_ RunState, turn int, response provider.ChatResponse) provider.ChatResponse {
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

func (p *turnProgressor) finishAssistantOnlyTurn(_ context.Context, state RunState, _ int, _ provider.ChatResponse) turnOutcome {
	state.StopReason = StopReasonComplete
	state.Conversation = stripImagesFromMessages(state.Conversation, p.visionSubAgentAvailable())
	state.Lineage = state.Lineage.WithCurrentMessages(stripImagesFromMessages(state.Lineage.SummaryPrefixStrippedMessages(), p.visionSubAgentAvailable()))
	return turnOutcome{State: state, Stop: true}
}

// finalizeImagesAtRunExitForRequest strips every remaining image payload from
// the state a run is about to return. It applies to every exit path, so the
// caller never receives image bytes regardless of how the run stopped. When the
// lineage is empty the raw conversation is stripped directly; otherwise the
// latest generation's messages are stripped and the conversation is rebuilt
// from the lineage.
//
// A marker that survives to a run exit was never delivered: the run either
// never reached its turn or the call that carried it failed without a classified
// image error. It is quarantined as delivery_unconfirmed before the bytes go,
// keeping its retained context and refs, because a stripped marker could never
// be delivered again and the next run would fail it instead.
func finalizeImagesAtRunExitForRequest(req RunRequest, state RunState) RunState {
	visionAvailable := visionSubAgentAvailableForRequest(req)
	if state.Lineage.Empty() {
		state.Conversation = stripImagesFromMessages(state.Conversation, visionAvailable)
		return state
	}
	state.Lineage = NormalizePendingImageDeliveries(state.Lineage)
	state.Lineage = state.Lineage.WithCurrentMessages(stripImagesFromMessages(state.Lineage.SummaryPrefixStrippedMessages(), visionAvailable))
	state.Conversation = state.Lineage.FullMessages()
	return state
}

// turnProgressor owns the per-turn progression lifecycle and its per-run state.
type turnProgressor struct {
	request           RunRequest
	basePrompt        prompt.AssemblyOptions
	compactFn         compactConversationFn
	compactionHistory map[string]bool
	// compactionCount tracks the number of applied compaction stages in this run.
	compactionCount int
	// historyCompacted reports that an accepted compaction rewrote the messages
	// since the last successful normal call. It is set by an accepted compaction
	// (or seeded by the run request after an external one) and cleared by the
	// first normal call that succeeds, so a provider that must replay history can
	// treat that replay as expected.
	historyCompacted bool
	// skipNonStream signals that non-streaming requests should be skipped.
	// Set to true after detecting a "stream required" error, so subsequent
	// turns go straight to streaming.
	skipNonStream bool
	// imageDeliveryIndex is the raw index of the live user image delivery this
	// turn permitted for projection, or -1 when the turn carries none.
	imageDeliveryIndex int

	// lastBudget holds a copy of the most recent request token budget.
	// It is updated after each tool result is appended so the context
	// meter reflects mid-turn prompt growth.
	lastBudget *prompt.RequestTokenBudget

	// lastUsage is the usage of the most recent model response, seeded from the
	// run's ParentUsage. A stateful compaction provider triggers compaction from
	// it (see compactionDue). It is cleared once a compaction applies.
	lastUsage *provider.UsageStats

	// statefulFloor is the provider prompt floor, in prompt tokens, armed after a
	// stateful compaction. While set, the soft trigger waits for usage to reach
	// statefulReleaseTokens. Zero when unarmed. Seeded and carried through
	// ParentUsage.StatefulFloor.
	statefulFloor int
	// awaitingPostCompaction is set by a successful stateful compaction. The next
	// response decides whether statefulFloor is armed or statefulCapReached is set.
	awaitingPostCompaction bool
	// statefulCapReached is set when the first response after a stateful
	// compaction is at or above the cap. The run stops at its next compaction
	// decision. It is run-local and never carried.
	statefulCapReached bool

	// failureCounts maps each failure signature to the number of consecutive
	// completed model responses that reported it. tripped latches the
	// signature once a count reaches maxRepeatedFailureResponses and is never
	// cleared. responseFailures accumulates the response currently executing.
	// See observeToolOutcome and commitToolResponse.
	failureCounts    map[toolFailureSignature]int
	tripped          *toolFailureSignature
	responseFailures responseFailureLog
	lookupStreak     lookupStreakTracker

	// queuedDelegations holds the delegation calls announced via
	// tool_call_queued for the tool-execution phase currently running. Entries
	// are marked started as each call is dispatched; any left when the phase
	// ends never ran (cancellation or a limit ended the turn first) and are
	// terminated with a tool_call_finished error event so the UI can close them.
	// Nil when no delegation call was queued.
	queuedDelegations *queuedDelegationCalls
	// batchID is the id of the tool batch being executed, stamped on the
	// rejected admissions the loop synthesises so every delegation finish
	// carries its full occurrence identity.
	batchID string
	// delegationAgentIDs maps each spawning delegation call's ID to the child
	// agent ID reserved for it in call-emission order this turn. The ordered
	// queue phase fills it before any handler runs; invokeTool stamps the
	// matching ID onto the call's context so concurrent handlers consume their
	// own call's ID rather than racing the generator. Nil when reservation is
	// disabled or the turn has no spawning delegation calls.
	delegationAgentIDs map[string]string
}

func newTurnProgressor(req RunRequest, base prompt.AssemblyOptions, compactFn compactConversationFn) *turnProgressor {
	return &turnProgressor{
		request:            req,
		basePrompt:         base,
		compactFn:          compactFn,
		compactionHistory:  map[string]bool{},
		historyCompacted:   req.HistoryCompacted,
		imageDeliveryIndex: -1,
	}
}

// advance runs one complete turn: prepare, compaction if needed, model call,
// and tool calls if the response contains them. It returns the outcome which
// the Runner's outer loop interprets for stop/retry decisions. Echo-back
// detection is internal: when the model returns reasoning_content but
// ReasoningEchoBack was not configured, it enables it on the progressor's
// request so subsequent turns preserve reasoning.
func (p *turnProgressor) advance(ctx context.Context, state RunState) turnOutcome {
	state, deliveryIndex, stopped := p.prepareImageDelivery(ctx, state)
	if stopped != nil {
		return *stopped
	}

	assembly, chatRequest, fit, err := p.prepareTurn(ctx, state)
	if err != nil {
		p.clearImageDeliveryPermit(&state)
		if deliveryIndex >= 0 {
			return p.quarantineImageDelivery(ctx, state, p.imageDeliveryBuildError(state, deliveryIndex, err))
		}
		return p.handleError(ctx, state, err)
	}

	compacted, compactStop := p.compactIfDue(ctx, state, fit)
	if compactStop != nil {
		return *compactStop
	}
	state = compacted

	modelOutcome, response := p.runModelCall(ctx, state, assembly, chatRequest, fit)
	if modelOutcome.Error != nil || modelOutcome.Stop || modelOutcome.Retry {
		return modelOutcome
	}

	return p.executeToolCalls(ctx, modelOutcome.State, *response)
}

// prepareImageDelivery routes the turn's images and permits the pending
// delivery. It returns the state to continue with, the permitted delivery
// index, or a non-nil outcome when the turn must stop.
func (p *turnProgressor) prepareImageDelivery(ctx context.Context, state RunState) (RunState, int, *turnOutcome) {
	// The bool is unused: handleImagesForVision rewrites state in place through the
	// pointer, and the rest of the turn reads that state.
	if _, err := p.handleImagesForVision(ctx, &state); err != nil {
		outcome := p.quarantineImageDelivery(ctx, state, err)
		return state, -1, &outcome
	}
	// Freeze each image's placeholder into the text the provider is about to
	// receive, so cleanup after delivery removes only bytes.
	state = p.freezeImagesBeforeDelivery(state)
	// Stamp the run's applied compaction count so this turn's cache diagnostics
	// records report which context generation they were issued against.
	p.request.contextGeneration = p.compactionCount

	next, index, err := p.permitImageDelivery(state)
	if err != nil {
		outcome := p.quarantineImageDelivery(ctx, next, err)
		return next, -1, &outcome
	}
	return next, index, nil
}

// compactIfDue compacts the request when the fit demands it. It returns the
// state to continue with, or a non-nil outcome to return from the turn.
func (p *turnProgressor) compactIfDue(ctx context.Context, state RunState, fit prompt.RequestTokenBudget) (RunState, *turnOutcome) {
	if !p.compactionDue(fit) {
		return state, nil
	}
	outcome := p.handleCompaction(ctx, state, fit)
	if outcome.Error != nil {
		if p.request.imageDeliveryRequired {
			// Compaction failed before the provider could receive the pending
			// delivery. Fail it here so its permit and marker cannot outlive the
			// run and turn into a stripped delivery the next run cannot send.
			p.clearImageDeliveryPermit(&outcome.State)
			if failed, _, ok := p.failPendingImageDelivery(outcome.State, outcome.Error); ok {
				outcome.State = failed
			}
		}
		handled := p.handleError(ctx, outcome.State, outcome.Error)
		return state, &handled
	}
	if outcome.Stop || outcome.Retry {
		return state, &outcome
	}
	// Nothing left to compact but the request still fits the hard limit:
	// continue with the model call instead of aborting the run.
	return outcome.State, nil
}

// runModelCall performs the turn's model call under its timeout and clears the
// delivery permit afterwards.
func (p *turnProgressor) runModelCall(ctx context.Context, state RunState, assembly prompt.Assembly, chatRequest provider.ChatRequest, fit prompt.RequestTokenBudget) (turnOutcome, *provider.ChatResponse) {
	modelCtx := ctx
	if timeout := p.request.Limits.ModelCallTimeout; timeout > 0 {
		var cancelModel context.CancelFunc
		modelCtx, cancelModel = context.WithTimeoutCause(ctx, timeout, errModelCallTimeout)
		defer cancelModel()
	}
	modelOutcome, response := p.executeModelCall(modelCtx, state, assembly, chatRequest, fit)
	p.clearImageDeliveryPermit(&modelOutcome.State)
	p.detectReasoningEchoBack(modelOutcome)
	return modelOutcome, response
}

// detectReasoningEchoBack auto-detects interleaved reasoning: a response that
// carries reasoning_content while ReasoningEchoBack was not configured enables
// it on the progressor's request, so subsequent turns preserve reasoning.
func (p *turnProgressor) detectReasoningEchoBack(outcome turnOutcome) {
	if p.request.ResolvedModel.ReasoningEchoBack || outcome.Error != nil {
		return
	}
	msgs := outcome.State.Conversation
	if len(msgs) > 0 && msgs[len(msgs)-1].ReasoningContent != "" {
		p.request.ResolvedModel.ReasoningEchoBack = true
	}
}

// handleError converts an error into a turnOutcome, checking for cancellation
// first. Cancellation returns Stop with a nil error; everything else sets
// StopReasonError.
// permitImageDelivery marks the newest pending image delivery as projectable
// for this attempt when every image is deliverable, and fails closed when one
// is not. A model that cannot view images only delivers a pending marker after
// routing replaced its images with descriptions.
func (p *turnProgressor) permitImageDelivery(state RunState) (RunState, int, error) {
	index := PendingImageDeliveryIndex(state.Lineage)
	if index < 0 {
		// Nothing pending this turn: forget any earlier permit so a later image
		// rejection is not misread as a required delivery.
		p.imageDeliveryIndex = -1
		p.request.imageDeliveryRequired = false
		return state, -1, nil
	}
	message := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages[index]
	turn := state.TurnCount + 1
	fail := func(cause string) (RunState, int, error) {
		return state, index, p.imageDeliveryError(message, turn, cause)
	}
	if p.modelDeclinesImages() {
		if len(message.Images) > 0 {
			return fail("the images were not routed to the vision assistant")
		}
	} else {
		if len(message.Images) == 0 {
			return fail("the delivery no longer carries its images")
		}
		for _, image := range message.Images {
			if image.Data == "" {
				return fail("an attached image no longer carries its data")
			}
		}
	}
	next, ok := SetImageDeliveryPermit(state.Lineage, index, true)
	if !ok {
		return fail("the delivery could not be permitted")
	}
	state.Lineage = next
	state.Conversation = next.FullMessages()
	p.imageDeliveryIndex = index
	p.request.imageDeliveryRequired = true
	return state, index, nil
}

// clearImageDeliveryPermit removes the projection permit an attempt set and
// forgets its index.
func (p *turnProgressor) clearImageDeliveryPermit(state *RunState) {
	if state != nil {
		state.Lineage = clearImageDeliveryPermits(state.Lineage)
		state.Conversation = state.Lineage.FullMessages()
	}
	p.imageDeliveryIndex = -1
	p.request.imageDeliveryRequired = false
}

// resolveImageDelivery clears the marker of the exact delivery the successful
// call consumed, keeping the delivered content.
func (p *turnProgressor) resolveImageDelivery(state RunState) RunState {
	index := p.imageDeliveryIndex
	if index < 0 || !p.request.imageDeliveryRequired || len(state.Lineage.Generations) == 0 {
		return state
	}
	messages := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages
	resolved, ok := ResolveImageDelivery(messages, index)
	if !ok {
		return state
	}
	state.Lineage = state.Lineage.WithCurrentMessages(resolved)
	state.Conversation = state.Lineage.FullMessages()
	return state
}

// quarantineImageDelivery replaces the pending delivery with its retained
// context, records the failed recovery, emits the failure event once and stops
// the turn with a typed error.
func (p *turnProgressor) quarantineImageDelivery(ctx context.Context, state RunState, cause error) turnOutcome {
	failed, deliveryErr, ok := p.failPendingImageDelivery(state, cause)
	if !ok {
		return p.handleError(ctx, state, cause)
	}
	return turnOutcome{State: failed, Stop: true, Error: deliveryErr}
}

// failPendingImageDelivery quarantines the pending delivery as failed, records
// the failed recovery and emits the failure event once. It reports false when
// the state carries no pending delivery. The caller decides how to report the
// turn, so a failure that also has a provider cause keeps that cause.
func (p *turnProgressor) failPendingImageDelivery(state RunState, cause error) (RunState, *ImageDeliveryError, bool) {
	index := PendingImageDeliveryIndex(state.Lineage)
	if index < 0 {
		p.clearImageDeliveryPermit(nil)
		return state, nil, false
	}
	turn := state.TurnCount + 1
	pending := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages[index].PendingImageDelivery()
	attemptID := ImageDeliveryAttemptID(pending, turn)
	causeText := imageDeliveryCause(cause)
	conversation, lineage, ok := QuarantineImageDelivery(state.Lineage, index, ImageRecoveryFailed)
	if !ok {
		return state, nil, false
	}
	state.Lineage = lineage
	state.Conversation = conversation
	state.StopReason = StopReasonError
	records := cloneImageRecoveryRecords(pending.Records)
	for i := range records {
		records[i].Status = ImageRecoveryFailed
	}
	emitEvent(p.request.Events, imageDeliveryFailedEvent(attemptID, causeText, records))
	return state, &ImageDeliveryError{AttemptID: attemptID, ImageIDs: ImageDeliveryImageIDs(pending), Cause: causeText}, true
}

// imageDeliveryBuildError names the pending delivery a request-build failure
// stopped.
func (p *turnProgressor) imageDeliveryBuildError(state RunState, index int, err error) error {
	if len(state.Lineage.Generations) == 0 {
		return err
	}
	messages := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages
	if index < 0 || index >= len(messages) || messages[index].PendingImageDelivery() == nil {
		return err
	}
	return p.imageDeliveryError(messages[index], state.TurnCount+1, err.Error())
}

// imageDeliveryCause returns the underlying cause of a delivery error.
func imageDeliveryCause(err error) string {
	var delivery *ImageDeliveryError
	if errors.As(err, &delivery) {
		return delivery.Cause
	}
	return err.Error()
}

func (p *turnProgressor) handleError(ctx context.Context, state RunState, err error) turnOutcome {
	if cancelled, ok := contextCancellationState(ctx, state); ok {
		emitStop(p.request.Events, cancelled, nil)
		return turnOutcome{State: cancelled, Stop: true}
	}
	if isLimitTimeout(ctx) {
		err = limitTimeoutError(ctx, p.limitTimeout(ctx))
	}
	state.StopReason = StopReasonError
	return turnOutcome{State: state, Error: err, Stop: true}
}

// handleCompaction coordinates compaction when the request does not fit
// the model token budget. It returns a retry outcome on success (the caller
// should re-run the turn with the compacted state) or an error outcome on
// failure.
func (p *turnProgressor) handleCompaction(ctx context.Context, state RunState, fit prompt.RequestTokenBudget) turnOutcome {
	if provider.IsStatefulTranscript(p.request.Provider) && !provider.SupportsStatefulCompaction(p.request.Provider) {
		if fit.Fits {
			// Soft compaction threshold crossed, but the request fits the hard
			// limit: carry on without compacting a provider-owned transcript.
			return turnOutcome{State: state}
		}
		return turnOutcome{
			State: state,
			Error: fmt.Errorf("request exceeds context window: %s: %w", fit.String(), errStatefulCompaction),
			Stop:  true,
		}
	}
	if p.statefulCapReached {
		return p.statefulCapStop(state, fit)
	}
	turn := state.TurnCount + 1
	emitCompactionStartedEvent(p.request.Events, turn)
	attempted, applied, fallbackReason, err := p.compactFn(ctx, p.request, &state, turn, &fit, p.compactionHistory, &p.compactionCount)
	// An attempted compaction decides the history signal: an accepted one sets
	// it, a failed or rejected one clears it. No attempt leaves it unchanged.
	if err != nil || attempted {
		p.historyCompacted = err == nil && applied
	}
	if err != nil {
		return turnOutcome{State: state, Error: err, Stop: true}
	}
	if applied {
		p.lastUsage = nil
		state.ParentUsage = nil
		if provider.SupportsStatefulCompaction(p.request.Provider) {
			p.statefulFloor = 0
			p.awaitingPostCompaction = true
		}
	} else {
		emitCompactionSkippedEvent(p.request.Events, turn, compactionModelName(p.request.ResolvedModel), compactionModelAlias(p.request.ResolvedModel), fallbackReason)
	}
	if attempted {
		// Usage is kept on a not-applied attempt, so the retry re-checks the
		// compaction trigger and moves to the next candidate.
		return turnOutcome{State: state, Retry: true}
	}
	if fit.Fits {
		// Soft compaction threshold crossed, but no candidate is left and the
		// request fits the hard limit: proceed without compacting.
		return turnOutcome{State: state}
	}
	return turnOutcome{
		State: state,
		Error: fmt.Errorf("request exceeds context window: %s", fit.String()),
		Stop:  true,
	}
}

// prepareTurn assembles the prompt, constructs the chat request, and fits it
// against the model token budget. Diagnostics are emitted through the progressor's
// event sink.
func (p *turnProgressor) prepareTurn(ctx context.Context, state RunState) (prompt.Assembly, provider.ChatRequest, prompt.RequestTokenBudget, error) {
	turn := state.TurnCount + 1
	p.lastBudget = nil

	cm := p.request.ContextManager
	if cm == nil {
		cm = NewContextStateManager()
	}
	var err error
	state, err = cm.PrepareTurnState(ctx, state)
	if err != nil {
		return prompt.Assembly{}, provider.ChatRequest{}, prompt.RequestTokenBudget{}, fmt.Errorf("pre assembly: %w", err)
	}

	options, err := requestAssemblyOptions(p.basePrompt, state, p.request.SegmentedCompaction.Enabled)
	if err != nil {
		return prompt.Assembly{}, provider.ChatRequest{}, prompt.RequestTokenBudget{}, err
	}
	assembly, err := prompt.Assemble(ctx, options)
	if err != nil {
		return prompt.Assembly{}, provider.ChatRequest{}, prompt.RequestTokenBudget{}, err
	}
	emitAssemblyDiagnostics(p.request.Events, p.request.Prompt, turn, assembly)

	// Debug log: byte sizes per prompt zone to aid KV-cache tuning.
	systemBytes, conversationBytes := 0, 0
	for _, block := range assembly.Blocks {
		if block.Source.IsSystemZone() {
			systemBytes += block.ByteSize
		} else {
			conversationBytes += block.ByteSize
		}
	}
	slog.Debug("prompt zones", "turn", turn, "system_bytes", systemBytes, "conversation_bytes", conversationBytes)

	chatRequest := provider.ChatRequest{
		Model:                  p.request.ResolvedModel.BackendModelID,
		Messages:               assembly.Messages,
		Tools:                  provider.CloneTools(p.request.Tools),
		PromptCacheKey:         p.request.PromptCacheKey,
		TransportSession:       p.request.TransportSession,
		ParentTransportSession: p.request.ParentTransportSession,
		Reasoning:              resolvedReasoningRequest(p.request.ResolvedModel),
		HistoryCompacted:       p.historyCompacted,
		Params:                 p.request.ResolvedModel.Params,
		ExtraParams:            p.request.ResolvedModel.ExtraParams,
	}
	chatRequest = applyPromptSuffix(p.request.ResolvedModel.PromptSuffix, chatRequest)
	chatRequest.IncludeEmptyReasoning = p.request.ResolvedModel.ReasoningEchoBack
	if !p.request.ResolvedModel.ReasoningEchoBack {
		stripReasoningContent(chatRequest.Messages)
	}

	fit, err := p.request.ModelBudget.FitRequest(ctx, chatRequest)
	if err != nil {
		return prompt.Assembly{}, provider.ChatRequest{}, prompt.RequestTokenBudget{}, err
	}
	emitRequestTokenDiagnostic(p.request.Events, turn, fit, fit.ShouldCompact || !fit.Fits)
	// Store a copy so mid-turn tool result appends can incrementally
	// update the context meter without full re-assembly.
	budgetCopy := fit
	p.lastBudget = &budgetCopy
	return assembly, chatRequest, fit, nil
}

// freezeImagesBeforeDelivery appends each still-attached image's placeholder to
// the message text before the turn is assembled, so the prompt the provider
// receives already carries the text that will survive image cleanup. It runs on
// the latest generation so the assembled prompt and the state that survives
// delivery describe the same text.
func (p *turnProgressor) freezeImagesBeforeDelivery(state RunState) RunState {
	if state.Lineage.Empty() {
		state.Conversation = freezeImagePlaceholders(state.Conversation, p.visionSubAgentAvailable())
		return state
	}
	state.Lineage = state.Lineage.WithCurrentMessages(freezeImagePlaceholders(state.Lineage.SummaryPrefixStrippedMessages(), p.visionSubAgentAvailable()))
	state.Conversation = state.Lineage.FullMessages()
	return state
}

// visionSubAgentAvailable reports whether automatic image routing is currently
// usable: a vision sub-agent is available and its route is not known to reject
// images. It gates whether a placeholder advertises that route.
func (p *turnProgressor) visionSubAgentAvailable() bool {
	return visionSubAgentAvailableForRequest(p.request)
}

// visionSubAgentAvailableForRequest reports whether the request's own tracker
// allows vision routing, so a child with delegation disabled never advertises
// that route.
func visionSubAgentAvailableForRequest(req RunRequest) bool {
	if vc := req.VisionCapabilities; vc != nil {
		return vc.SubAgentConfigured()
	}
	return false
}

// isStrictlyEmptyAssistant reports whether m carries nothing at all: no
// content, tool calls, reasoning or provider metadata.
func isStrictlyEmptyAssistant(m Message) bool {
	return m.Content == "" && len(m.ToolCalls) == 0 && m.ReasoningContent == "" && m.ProviderMetadata == nil
}
