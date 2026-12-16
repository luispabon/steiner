package agent

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

// compactConversationFn is the compaction operation decoupled from *Runner.
// It matches the signature of Runner.compactConversationForBudget. attempted
// reports whether a candidate was processed; applied reports whether its
// compaction changed the conversation; fallbackReason explains an attempt that
// applied nothing. A candidate that was attempted but not applied is marked in
// skipped, so the caller's retry moves to the next one.
type compactConversationFn func(ctx context.Context, req RunRequest, state *RunState, turn int, beforeFit *prompt.RequestTokenBudget, skipped map[string]bool, compactionCount *int) (attempted, applied bool, fallbackReason string, err error)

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

	options, err := requestAssemblyOptions(p.basePrompt, state)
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
