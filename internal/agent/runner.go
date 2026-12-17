package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

const (
	maxRunnerRetries          = 3
	maxRunnerRateLimitRetries = 10
)

// Runner executes the main turn loop for an agent run.
type Runner struct{}

// NewRunner creates a new agent runner with default limits and state.
func NewRunner() *Runner {
	return &Runner{}
}

// Run executes req until the loop completes, stops, or fails. The returned
// state never carries image payloads: whatever exit path the run takes, every
// remaining image is stripped before Run returns.
func (r *Runner) Run(ctx context.Context, req RunRequest) (RunState, error) {
	req = normalizeRunRequest(req)
	state, err := r.run(ctx, req)
	state = commitInterruptedAssistant(req, state)
	return finalizeImagesAtRunExitForRequest(req, state), err
}

func (r *Runner) run(ctx context.Context, req RunRequest) (RunState, error) {
	state := initializeRunState(req)
	if validated, done, err := validateRunRequest(ctx, req, state); err != nil {
		return validated, err
	} else if done {
		return validated, nil
	}

	var err error
	state, err = postIngestionState(ctx, req, state)
	if err != nil {
		state.StopReason = StopReasonError
		return state, fmt.Errorf("post ingestion: %w", err)
	}

	basePrompt := prepareBasePrompt(req)
	p := newTurnProgressor(req, basePrompt, r.compactConversationForBudget)
	seedProgressorUsage(p, state)
	runnerRetries := 0

	for {
		if stopped, done := stopRunBeforeTurn(ctx, req, state); done {
			return stopped, nil
		}

		state = injectTurnBudgetNoticeIfDue(state, req)

		turnCtx, cancel := ctx, func() {}
		if req.Limits.TurnTimeout > 0 {
			turnCtx, cancel = context.WithTimeoutCause(ctx, req.Limits.TurnTimeout, errTurnTimeout)
		}
		outcome := p.advance(turnCtx, state)
		cancel()
		state = outcome.State
		wake, drainDone, drainErr := drainTurnBoundary(req, p, &state)
		if drainDone {
			return state, drainErr
		}
		var retry bool
		state, retry, err = resolveTurnOutcome(ctx, req, state, outcome, &runnerRetries)
		if retry {
			continue
		}
		if err != nil || outcome.Error != nil {
			return state, err
		}
		if outcome.Stop {
			// If a wake delivery arrived during an assistant-only completion,
			// continue so it is actually sent.
			if wake && state.StopReason == StopReasonComplete {
				continue
			}
			if state.StopReason == StopReasonComplete {
				emitStop(req.Events, state, nil)
			}
			return state, nil
		}
	}
}

// seedProgressorUsage carries a resumed run's parent usage into the turn
// progressor so its compaction triggers start from the carried state.
func seedProgressorUsage(p *turnProgressor, state RunState) {
	if state.ParentUsage == nil {
		return
	}
	p.lastUsage = state.ParentUsage.Usage
	p.statefulFloor = state.ParentUsage.StatefulFloor
}

// drainTurnBoundary drains the inbox once at a turn boundary. done reports that
// the run must return immediately, carrying err as its run error.
func drainTurnBoundary(req RunRequest, p *turnProgressor, state *RunState) (wake, done bool, err error) {
	if req.DrainInbox == nil {
		return false, false, nil
	}
	drain := req.DrainInbox()
	wake = drain.Wake
	if drain.Message != nil {
		// A delivery is an answer the orchestrator was waiting for, so
		// the next lookup starts a fresh streak.
		p.resetLookupStreak()
		delivered := stampMessageTimestamp(*drain.Message)
		state.Conversation = append(state.Conversation, delivered)
		state.Lineage = state.Lineage.WithAppendedMessages([]Message{delivered})
		if delivered.PendingImageDelivery() != nil && req.PersistPendingImageDelivery != nil {
			if err := req.PersistPendingImageDelivery(state.Lineage); err != nil {
				state.StopReason = StopReasonError
				emitStop(req.Events, *state, err)
				return wake, true, &ReportedError{Err: fmt.Errorf("persist image delivery: %w", err)}
			}
		}
	}
	if drain.UserText != "" || len(drain.SubmissionIDs) > 0 {
		emitEvent(req.Events, output.NewSteerReceivedEventWithSubmissions(drain.UserText, outputImageBlocks(drain.Images), drain.SubmissionIDs))
	}
	return wake, false, nil
}

// resolveTurnOutcome interprets a turn's error outcome: transient retries,
// usage-limit classification and stop emission. retry reports that the loop
// must run another turn. A nil error with an error outcome is a cancellation
// reported during retry backoff whose stop is already emitted.
func resolveTurnOutcome(ctx context.Context, req RunRequest, state RunState, outcome turnOutcome, retries *int) (RunState, bool, error) {
	if outcome.Error == nil {
		*retries = 0
		return state, false, nil
	}
	if shouldRetry, retryErr := handleTransientProviderRetry(ctx, req.Events, state.TurnCount, outcome.Error, retries); shouldRetry {
		if retryErr != nil {
			if ctx.Err() != nil {
				// Cancelled during backoff: report like any other cancellation.
				state.StopReason = StopReasonCancelled
				emitStop(req.Events, state, nil)
				return state, false, nil
			}
			emitStop(req.Events, state, outcome.Error)
			return state, false, &ReportedError{Err: outcome.Error}
		}
		return state, true, nil
	}
	if ule, ok := provider.AsUsageLimit(outcome.Error); ok {
		if ule.Model == "" {
			ule.Model = req.ResolvedModel.DisplayRef()
		}
		if state.StopReason == StopReasonError {
			state.StopReason = StopReasonUsageLimit
		}
	}
	emitStop(req.Events, state, outcome.Error)
	return state, false, &ReportedError{Err: outcome.Error}
}

func normalizeRunRequest(req RunRequest) RunRequest {
	if req.ContextManager == nil {
		req.ContextManager = NewContextStateManager()
	}
	req.ContextManager.SetEventSink(req.Events)
	return req
}

func initializeRunState(req RunRequest) RunState {
	var conversation []Message
	if len(req.SourceConversation) > 0 {
		conversation = cloneMessages(req.SourceConversation)
	} else {
		conversation = fromProviderMessages(req.Prompt.Conversation)
	}
	lineage := seedRunLineage(req.SeedLineage, conversation)
	state := RunState{
		Conversation:    lineage.FullMessages(),
		Lineage:         lineage,
		ParentUsage:     seedParentUsage(req.SeedParentUsage, req),
		LastMainRequest: seedLastMainRequest(req.SeedLastMainRequest, req),
	}
	state.TurnCount = HighestTurn(conversation)
	state.BudgetStartTurn = state.TurnCount
	return state
}

// seedRunLineage returns the run's single flat generation over conversation.
// It carries the seed's latest backend state only when the seed's latest
// generation matches conversation; otherwise the run starts with no backend
// state and the provider reseeds from the conversation.
func seedRunLineage(seed ConversationLineage, conversation []Message) ConversationLineage {
	lineage := newConversationLineage(conversation)
	latest, ok := seed.Latest()
	lineage.ImageRecoveries = cloneImageRecoveryRecords(seed.ImageRecoveries)
	// A marker drained into the live session (Fresh) may still be delivered; any
	// other pending marker was persisted or left by a finished attempt and is
	// quarantined as unconfirmed before the run can project it.
	lineage = normalizePendingImageDeliveries(lineage, true)
	if !ok || !sameMessages(latest.FullMessages(), lineage.FullMessages()) {
		return lineage
	}
	return lineage.withBackendState(lineage.latestGenerationID(), latest.BackendState, false)
}

// seedLastMainRequest returns seed only when its provider alias, backend model
// ID and prompt cache key all match req. Otherwise the run starts with no
// recorded main request.
func seedLastMainRequest(seed LastMainRequest, req RunRequest) LastMainRequest {
	if seed.ProviderAlias != req.ResolvedModel.ProviderAlias ||
		seed.BackendModelID != req.ResolvedModel.BackendModelID ||
		seed.PromptCacheKey != req.PromptCacheKey {
		return LastMainRequest{}
	}
	return seed
}

func validateRunRequest(ctx context.Context, req RunRequest, state RunState) (RunState, bool, error) {
	if req.Provider == nil {
		state.StopReason = StopReasonError
		return state, false, errors.New("provider is required")
	}
	if req.Executor == nil {
		state.StopReason = StopReasonError
		return state, false, errors.New("tool executor is required")
	}
	if err := ctx.Err(); err != nil {
		state.StopReason = StopReasonCancelled
		emitStop(req.Events, state, nil)
		return state, true, nil
	}
	return state, false, nil
}

func postIngestionState(ctx context.Context, req RunRequest, state RunState) (RunState, error) {
	// PostIngestion rebuilds the lineage without backend state. It leaves the
	// messages unchanged, so the run's backend state still applies.
	backend := state.Lineage.latestBackendState()
	next, err := req.ContextManager.PostIngestion(ctx, state)
	next.Lineage = next.Lineage.withBackendState(next.Lineage.latestGenerationID(), backend, false)
	return next, err
}

func prepareBasePrompt(req RunRequest) prompt.AssemblyOptions {
	basePrompt := req.Prompt
	basePrompt.Conversation = nil
	// Cache the system preamble once per session so every turn sends the
	// byte-identical string, preventing KV cache busting on local servers.
	manager := req.ContextManager
	if manager == nil {
		manager = NewContextStateManager()
	}
	basePrompt.CachedPreamble = manager.CachedSystemPreamble(
		basePrompt.PromptOverrides.System,
		basePrompt.DelegationEnabled,
		basePrompt.AsyncSubAgents,
		basePrompt.OrchestrationLevel,
		basePrompt.AdvisorEnabled,
		basePrompt.LSPEnabled,
		basePrompt.WorkflowMode,
		basePrompt.PromptOverrides.SystemSuffix,
		basePrompt.SandboxEnabled,
		basePrompt.SandboxWritableMounts,
	)
	return basePrompt
}

func stopRunBeforeTurn(ctx context.Context, req RunRequest, state RunState) (RunState, bool) {
	if err := ctx.Err(); err != nil {
		state.StopReason = StopReasonCancelled
		emitStop(req.Events, state, nil)
		return state, true
	}
	if req.Limits.MaxTurns > 0 && state.TurnCount >= req.Limits.MaxTurns {
		state.StopReason = StopReasonMaxTurns
		emitStop(req.Events, state, nil)
		return state, true
	}
	if req.Limits.MaxTokens > 0 && state.TokenCount >= req.Limits.MaxTokens {
		state.StopReason = StopReasonMaxTokens
		emitStop(req.Events, state, nil)
		return state, true
	}
	return state, false
}

// HighestTurn returns the highest turn stamped in messages, or zero when no
// message carries one. The runner seeds a resumed run's turn counter from it,
// and delegation uses the same value to separate one run's messages from an
// earlier run's. Compaction stores summarized messages without a turn and
// replay preserves the stamps, so the marker survives both.
func HighestTurn(messages []Message) int {
	maxTurn := 0
	for _, message := range messages {
		if message.Turn > maxTurn {
			maxTurn = message.Turn
		}
	}
	return maxTurn
}

func handleTransientProviderRetry(ctx context.Context, events output.EventSink, turn int, err error, retries *int) (shouldRetry bool, sleepErr error) {
	delay, ok := provider.RetryableProviderError(err)
	if !ok {
		return false, nil
	}
	limit := maxRunnerRetries
	if provider.IsRateLimitError(err) {
		limit = maxRunnerRateLimitRetries
	}
	if *retries >= limit {
		return false, nil
	}
	*retries++
	if delay < 5*time.Second {
		delay = 5 * time.Second
	}
	emitEvent(events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
		Kind:        output.DiagnosticKindRetry,
		Turn:        turn,
		Severity:    "warning",
		Message:     fmt.Sprintf("provider returned transient error, retrying turn in %s (attempt %d/%d): %s", delay, *retries, limit, err),
		Attempt:     *retries,
		MaxAttempts: limit,
		Delay:       delay.String(),
	}))
	return true, runnerRetrySleep(ctx, delay)
}

var runnerRetrySleepFn = runnerRetrySleepDefault

func runnerRetrySleep(ctx context.Context, delay time.Duration) error {
	return runnerRetrySleepFn(ctx, delay)
}

func runnerRetrySleepDefault(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
