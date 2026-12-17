package advisor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/usagestats"
)

// ToolName is the registered provider-facing name of the advisor tool.
const ToolName = "advisor"

// BudgetExhaustedMessagePrefix is the stable prefix used to identify
// budget-exhausted messages in tool results, used for counting denials.
const BudgetExhaustedMessagePrefix = "advisor budget exhausted for this session"

// BudgetExhaustedMessage returns the exact model-visible message used when the
// per-session advisor cap is exhausted.
func BudgetExhaustedMessage(used, max int) string {
	return fmt.Sprintf("%s (%d/%d); proceed on your own judgment", BudgetExhaustedMessagePrefix, used, max)
}

// PendingInvestigationsMessagePrefix is the stable prefix of the result that
// refuses an advisor call while investigation sub-agents are pending. It is
// deliberately distinct from BudgetExhaustedMessagePrefix so advisor denial
// counting in internal/delegation is unaffected.
const PendingInvestigationsMessagePrefix = "advisor: investigation sub-agent(s) pending"

// PendingInvestigationsMessage returns the model-visible result for an advisor
// call refused because the labeled investigation sub-agents are still pending.
// labels read as agent type plus agent ID, such as "explore abc123".
func PendingInvestigationsMessage(labels []string) string {
	return fmt.Sprintf("%s (%s). End your turn; their results arrive automatically and you will be resumed. Call the advisor afterwards if still needed.", PendingInvestigationsMessagePrefix, strings.Join(labels, ", "))
}

// ToolDef returns the provider-facing advisor tool definition.
func ToolDef(handler func(context.Context, map[string]any) (any, error)) tool.ToolDef {
	return tool.ToolDef{
		Name:        ToolName,
		Description: "Ask a stronger-model steering advisor for concise strategic guidance. Advisory only: it does not mutate code, execute tools, or act as a sub-agent.",
		ParameterSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"question": map[string]any{
					"type":        "string",
					"description": "What you want the advisor to judge. Free text.",
				},
				"files": map[string]any{
					"type":        "array",
					"description": "Workspace paths to include verbatim in the advisor's context. Use only when their contents are not already present in the conversation; otherwise they will be duplicated.",
					"items":       map[string]any{"type": "string"},
				},
			},
			"additionalProperties": false,
		},
		Handler: handler,
	}
}

// HandlerDeps holds the runtime dependencies for one advisor tool instance.
type HandlerDeps struct {
	Provider      provider.Provider
	Model         provider.ResolvedModel
	Events        output.EventSink
	Config        Config
	UsageRecorder *usagestats.Recorder
	Diagnostics   *diagnostics.Writer
	// WorkDir is the working directory used to render workspace-relative
	// display paths for caller-supplied files.
	WorkDir string
	// PathPolicy resolves and constrains caller-supplied file paths using the
	// same policy the read tool enforces. Required only when a caller passes
	// files.
	PathPolicy *tool.PathPolicy
	// CacheKey is the prompt cache key used for every advisor call made
	// through this handler. When empty, NewHandler mints a fresh one so the
	// package keeps working standalone (e.g. in tests that construct
	// HandlerDeps directly).
	CacheKey string
	// TransportSession routes advisor requests within supported transports.
	TransportSession string
	// ParentTransportSession identifies the parent session for supported transports.
	ParentTransportSession string
	// SharedState carries the advisor use counter across every NewHandler
	// call it's passed to, so the budget in Config.MaxUsesPerRun is enforced
	// for the session (the handler's caller decides the shared state's
	// lifetime) instead of resetting each time a new handler is built. When
	// nil, NewHandler allocates a private one, so the package keeps working
	// standalone (e.g. in tests that construct HandlerDeps directly).
	SharedState *SharedState
	// PendingInvestigations reports the pending investigation sub-agents as
	// display labels ("explore abc123"). A non-empty report refuses the call
	// with PendingInvestigationsMessage before spending budget. Nil leaves the
	// handler unguarded.
	PendingInvestigations func() []string
}

// Config configures the per-session advisor handler.
type Config struct {
	MaxUsesPerRun int
	MaxTokens     *int
	// ContextReductionThresholdTokens is the soft input-token threshold for automatic
	// advisor context reduction. 0 disables reduction. The config layer
	// defaults it to 64000; a directly constructed Config keeps the current
	// prompt payload when it is left at zero.
	ContextReductionThresholdTokens int
}

// SharedState tracks the advisor use counter across every handler built from
// it. Callers that want Config.MaxUsesPerRun enforced across multiple
// NewHandler calls (e.g. one per conversation turn) must pass the same
// *SharedState to HandlerDeps.SharedState each time. Safe for concurrent use.
type SharedState struct {
	mu             sync.Mutex
	uses           int
	cacheMu        sync.Mutex
	previousPrefix []string
	reductionMu    sync.Mutex
	reductions     map[string]*reductionLedgerState
	reductionOrder []string
}

// NewSharedState returns a fresh, empty SharedState.
func NewSharedState() *SharedState {
	return &SharedState{}
}

// ResetUses zeroes the shared use counter so every handler built from this
// state afterwards starts a fresh Config.MaxUsesPerRun allowance. Only the use
// counter is cleared: cache-prefix and reduction-ledger state stay in place.
// The reset takes the same mutex the reservation in handlerState.handle uses,
// so it is safe against concurrent handlers sharing the state.
func (s *SharedState) ResetUses() {
	s.mu.Lock()
	s.uses = 0
	s.mu.Unlock()
}

// NewHandler returns a fresh advisor handler backed by deps.SharedState, or a
// private one when deps.SharedState is nil.
func NewHandler(deps HandlerDeps) func(context.Context, map[string]any) (any, error) {
	cacheKey := deps.CacheKey
	if cacheKey == "" {
		cacheKey, _ = provider.NewPromptCacheKey()
	}
	shared := deps.SharedState
	if shared == nil {
		shared = NewSharedState()
	}
	state := &handlerState{shared: shared, cacheKey: cacheKey}
	return func(ctx context.Context, input map[string]any) (any, error) {
		return state.handle(ctx, deps, input)
	}
}

type handlerState struct {
	shared   *SharedState
	cacheKey string
}

func (s *handlerState) handle(ctx context.Context, deps HandlerDeps, input map[string]any) (any, error) {
	in, err := decodeAdvisorInput(input)
	if err != nil {
		return nil, fmt.Errorf("advisor: %w", err)
	}
	// A refusal is a normal result, not an error: an error would trip the
	// repeat-failure guard and abort the run.
	if deps.PendingInvestigations != nil {
		if labels := deps.PendingInvestigations(); len(labels) > 0 {
			emitEvent(deps.Events, output.NewAdvisorPendingInvestigationsEvent(labels))
			return PendingInvestigationsMessage(labels), nil
		}
	}
	snapshot, ok := agent.ConversationSnapshotFromContext(ctx)
	if !ok {
		return nil, errors.New("advisor: live conversation snapshot missing from context")
	}

	files, err := loadAdvisorFiles(deps.WorkDir, deps.PathPolicy, in.Files)
	if err != nil {
		return nil, err
	}

	nextUse, maxUses, refusal := s.reserveUse(deps, in, files)
	if refusal != "" {
		return refusal, nil
	}

	// Keep the provider-visible tool list stable for the whole run so prompt/KV
	// cache prefixes stay reusable. The per-session cap lives in shared handler
	// state on purpose, even though Anthropic guidance often suggests removing
	// spent tools.
	emitEvent(deps.Events, output.NewAdvisorStartedEvent(deps.Model.BackendModelID, nextUse, maxUses, in.Question, advisorDisplayPaths(files)))
	reduction := s.reduceAdvisorMessages(ctx, deps, reductionRequest{snapshot: snapshot, files: files, question: in.Question})
	messages := reduction.messages
	diagnostic := &advisorDiagnosticContext{state: s, writer: deps.Diagnostics}
	response, err := adviseWithMessages(ctx, deps.Provider, deps.Model, messages, deps.Config.MaxTokens, deps.Events, s.cacheKey, diagnostic, deps.TransportSession, deps.ParentTransportSession)
	if err != nil {
		emitEvent(deps.Events, output.NewAdvisorCompleteEvent(output.AdvisorCompleteParams{
			Model:     deps.Model.BackendModelID,
			UseNumber: nextUse,
			MaxUses:   maxUses,
			Err:       err,
			Reduction: reductionParams(reduction.diagnostics),
		}))
		return nil, err
	}

	recordAdvisorUsage(deps.UsageRecorder, deps.Model, response.Usage)
	s.emitCacheDiagnosticWithContext(deps.Diagnostics, deps.Model, response, messages, diagnostic.fingerprint, diagnostic)

	return emitAdvisorCompletion(deps, response, nextUse, maxUses, reduction), nil
}

// reserveUse claims one advisor use from the shared counter. When the
// per-session cap is spent it emits the budget-exhausted event and returns the
// model-visible refusal message, which the caller returns as a normal result.
func (s *handlerState) reserveUse(deps HandlerDeps, in advisorInput, files []advisorFile) (use, maxUses int, refusal string) {
	s.shared.mu.Lock()
	nextUse := s.shared.uses + 1
	maxUses = deps.Config.MaxUsesPerRun
	if nextUse > maxUses {
		used := s.shared.uses
		s.shared.mu.Unlock()
		refusal = BudgetExhaustedMessage(used, maxUses)
		emitEvent(deps.Events, output.NewAdvisorBudgetExhaustedEvent(deps.Model.BackendModelID, used, maxUses, refusal, in.Question, advisorDisplayPaths(files)))
		return 0, maxUses, refusal
	}
	s.shared.uses = nextUse
	s.shared.mu.Unlock()
	return nextUse, maxUses, ""
}

// advisorUsageCounts returns the token accounting an advisor completion event
// reports for one response: the non-cached prompt input, cache read, cache
// create, the prompt-side input total the provider reported cache data for, and
// the completion token count.
func advisorUsageCounts(usage *provider.UsageStats) (input, read, create, reported, completion int) {
	input, read, create, reported = agent.UsageTokenCounts(usage)
	return input, read, create, reported, provider.UsageCompletionTokenCount(usage)
}

// emitAdvisorCompletion emits the successful advisor completion event and
// returns the model-visible answer note. A truncated answer carries the
// raise-max-tokens hint; an empty one reports that nothing came back.
func emitAdvisorCompletion(deps HandlerDeps, response provider.ChatResponse, useNumber, maxUses int, reduction reductionOutcome) string {
	note := strings.TrimSpace(response.Message.Content)
	truncated := response.FinishReason == "length"
	if truncated {
		note += "\n\n[advisor response truncated — raise advisor.max_tokens in config]"
	}
	if note == "" {
		note = "advisor returned no content"
	}

	inputTokens, cacheReadTokens, cacheCreateTokens, cacheReportedInputTokens, completionTokens := advisorUsageCounts(response.Usage)
	emitEvent(deps.Events, output.NewAdvisorCompleteEvent(output.AdvisorCompleteParams{
		Model:                    deps.Model.BackendModelID,
		UseNumber:                useNumber,
		MaxUses:                  maxUses,
		Note:                     note,
		Truncated:                truncated,
		CacheReadTokens:          cacheReadTokens,
		CacheCreateTokens:        cacheCreateTokens,
		InputTokens:              inputTokens,
		CacheReportedInputTokens: cacheReportedInputTokens,
		TokenCount:               completionTokens,
		Reduction:                reductionParams(reduction.diagnostics),
	}))
	return note
}

// recordAdvisorUsage records one observation for a usage-bearing advisor
// response. No-op when the recorder is unset or the response carried no
// usage, mirroring internal/agent's recordModelUsage.
func recordAdvisorUsage(recorder *usagestats.Recorder, model provider.ResolvedModel, usage *provider.UsageStats) {
	if recorder == nil || usage == nil {
		return
	}
	recorder.Record(usagestats.Observation{
		ProviderAlias:          model.ProviderAlias,
		ProviderType:           string(model.EffectiveProviderType),
		ConfiguredProviderType: string(model.ProviderConfig.Type),
		BackendModelID:         model.BackendModelID,
		PromptTokens:           usage.PromptTokens,
		CompletionTokens:       usage.CompletionTokens,
		CacheReadTokens:        usage.CacheReadInputTokens,
		CacheCreateTokens:      usage.CacheCreationInputTokens,
		ReasoningTokens:        usage.ReasoningTokens,
		CacheReported:          usage.CacheReported,
		ReportedCostUSD:        provider.RecordedCostUSD(usage, model.EffectiveProviderType),
		Source:                 usagestats.SourceAdvisor,
	})
}

func emitEvent(sink output.EventSink, event output.Event) {
	if sink != nil {
		sink.Emit(event)
	}
}

type advisorDiagnosticContext struct {
	state                *handlerState
	writer               *diagnostics.Writer
	fingerprint          provider.WireCacheDiagnostics
	prefixHashes         []string
	sharedPrefixMessages int
	prepared             bool
}

func adviseWithMessages(ctx context.Context, prov provider.Provider, rm provider.ResolvedModel, messages []provider.Message, maxTokens *int, events output.EventSink, cacheKey string, diagnostic *advisorDiagnosticContext, transportSession, parentTransportSession string) (provider.ChatResponse, error) {
	if prov == nil {
		return provider.ChatResponse{}, errors.New("advisor: provider is required")
	}
	if strings.TrimSpace(rm.BackendModelID) == "" {
		return provider.ChatResponse{}, errors.New("advisor: model is required")
	}

	req := provider.ChatRequest{
		Model:                  rm.BackendModelID,
		Messages:               messages,
		MaxTokens:              maxTokens,
		Params:                 rm.Params,
		ExtraParams:            rm.ExtraParams,
		PromptCacheKey:         cacheKey,
		AdvisorCacheProfile:    true,
		TransportSession:       transportSession,
		ParentTransportSession: parentTransportSession,
	}
	if rm.ReasoningEffectiveEffort != "" {
		req.Reasoning = &provider.ReasoningRequest{Effort: rm.ReasoningEffectiveEffort}
	}
	prepareCacheDiagnostic(diagnostic, messages)

	if req.Reasoning != nil {
		// Streaming is required for reasoning models. Go directly to streaming
		// so the provider produces thinking chunks.
		stream, err := prov.StreamChatCompletion(ctx, req)
		if err != nil {
			return provider.ChatResponse{}, fmt.Errorf("advisor: %w", err)
		}
		resp, drainErr := streamWithEvents(stream, events)
		if drainErr != nil {
			return provider.ChatResponse{}, fmt.Errorf("advisor: %w", drainErr)
		}
		emitWireCacheDiagnostic(ctx, prov, req, true, diagnostic)
		return resp, nil
	}

	response, err := prov.ChatCompletion(ctx, req)
	if err != nil {
		// Fall back to streaming if the provider rejects non-stream requests.
		if agent.IsStreamRequiredError(err) {
			stream, streamErr := prov.StreamChatCompletion(ctx, req)
			if streamErr != nil {
				return provider.ChatResponse{}, fmt.Errorf("advisor: %w", streamErr)
			}
			resp, drainErr := streamWithEvents(stream, events)
			if drainErr != nil {
				return provider.ChatResponse{}, fmt.Errorf("advisor: %w", drainErr)
			}
			emitWireCacheDiagnostic(ctx, prov, req, true, diagnostic)
			return resp, nil
		}
		return provider.ChatResponse{}, fmt.Errorf("advisor: %w", err)
	}
	emitAdvisorWarnings(events, response)
	emitWireCacheDiagnostic(ctx, prov, req, false, diagnostic)
	return response, nil
}

// emitAdvisorWarnings reports the diagnostic warnings a non-streaming advisor
// call returns instead of streaming them.
func emitAdvisorWarnings(sink output.EventSink, response provider.ChatResponse) {
	for _, warning := range response.Warnings {
		emitEvent(sink, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{Severity: "warning", Message: warning}))
	}
}
