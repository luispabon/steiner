package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/deepnoodle-ai/wonton/web"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool"
)

type cliRunner struct {
	hostGitEnv               []string
	disableHostGitHooks      bool
	recordWorktreeBranch     func(string)
	runtime                  cliRuntime
	approver                 tool.ApprovalResponder
	maxTurns                 int
	runMode                  string
	streamingPreferred       bool
	currentModel             func() config.ModelConfig
	currentAlias             func() string
	currentEffective         func() config.EffectiveModelAssignments
	currentReasoningOverride func() provider.ReasoningOverride
	promptCacheKeyFn         func() string
	sessionIDFn              func() string
	sessionDateFn            func() prompt.SessionDate
	modeGetterFunc           func() config.ExecutionMode
	orchestrationLevelFn     func() config.OrchestrationLevel
	phasePrompt              string
	projectAgentsPath        string
	workflowMode             prompt.WorkflowMode
	// staticContext memoizes the file-backed static prompt sources (AGENTS.md,
	// project context, skills) for this runner's lifetime. Production runners are
	// session-scoped, so every turn of one session shares it; the scope key is
	// the session ID, so a rotated or loaded session reloads the sources.
	staticContext *prompt.StaticContextCache
	// cacheBaseline is the session-owned store of prior outbound message hashes
	// used for cache-prefix diagnostics. Production runners are session-scoped,
	// so every run of one session shares it, as do that session's delegated
	// children (threaded via newDelegateDeps). Entries are keyed by cache key and
	// model identity, so parent, per-agent-type child, and oneshot phase runs stay
	// isolated without extra bookkeeping.
	cacheBaseline *agent.CacheBaselineStore
	// historyArchive receives the messages each compaction removes. The
	// interactive runner archives under the session ID it is running; a oneshot
	// phase runner archives under that phase's session ID, set per RunPhase call.
	// The exec runner leaves it nil, which disables archiving.
	historyArchive agent.HistoryArchive
	// recallArchive stores the tool and sub-agent result bodies compaction drops
	// from the active context. It follows the same session scoping as
	// historyArchive: interactive runners use the running session, oneshot phase
	// runners the phase session set per RunPhase call, and the exec runner
	// leaves it nil, which disables recall.
	recallArchive agent.RecallArchive
	// compactionTargets is the memo owner for the lazy compaction fallback
	// provider. Each constructor sets it once; value copies of the runner share
	// it. A nil memo disables the fallback.
	compactionTargets *delegation.CompactionFallbackTargets
}

type runResult = oneshot.RunResult

// promptCacheKey returns the current prompt cache key, or empty when no
// source function was wired.
func (r cliRunner) promptCacheKey() string {
	if r.promptCacheKeyFn == nil {
		return ""
	}
	return r.promptCacheKeyFn()
}

// sessionID returns the current session or oneshot-run identifier, or empty
// when no source function was wired.
func (r cliRunner) sessionID() string {
	if r.sessionIDFn == nil {
		return ""
	}
	return r.sessionIDFn()
}

// sessionDate returns the current session date, or zero value when no source
// function was wired.
func (r cliRunner) sessionDate() prompt.SessionDate {
	if r.sessionDateFn == nil {
		return prompt.SessionDate{}
	}
	return r.sessionDateFn()
}

// orchestrationLevel returns the current orchestration level from the wired
// getter, falling back to the static runtime config when no getter is set.
func (r cliRunner) orchestrationLevel() config.OrchestrationLevel {
	if r.orchestrationLevelFn != nil {
		return r.orchestrationLevelFn()
	}
	return r.runtime.cfg.SubAgent.OrchestrationLevel
}

// RunWithHooks is Run with the boundary hooks of a conversation driver.
func (r cliRunner) RunWithHooks(ctx context.Context, conversation []agent.Message, skillNames []string, hooks runHooks) (runResult, error) {
	return runWithRunSignals(ctx, r.runtime.skipRunSignals, signal.NotifyContext, func(runCtx context.Context) (runResult, error) {
		return r.run(runCtx, conversation, skillNames, hooks)
	})
}

// runWithRunSignals installs the interrupt handler unless skip is set, and
// always tears it down when fn returns. Taking the notifier as an argument lets
// tests verify both paths without sending process signals.
func runWithRunSignals(ctx context.Context, skip bool, notify func(context.Context, ...os.Signal) (context.Context, context.CancelFunc), fn func(context.Context) (runResult, error)) (runResult, error) {
	if skip {
		return fn(ctx)
	}
	runCtx, stop := notify(ctx, os.Interrupt)
	defer stop()
	return fn(runCtx)
}

func (r cliRunner) run(ctx context.Context, conversation []agent.Message, skillNames []string, hooks runHooks) (runResult, error) {
	setup, err := r.prepareRun(conversation, skillNames)
	if err != nil {
		return runResult{}, err
	}
	setup.delegationGroupScope = hooks.delegationGroupScope
	r.runtime.events.Emit(output.NewRunStartedEvent(
		setup.runMode,
		setup.resolvedModel.BackendModelID,
		lastUserPrompt(conversation),
		r.maxTurns,
		r.runtime.cfg.Limits.MaxTokens,
	))

	events, diagnostics := retainDiagnosticEvents(r.runtime.events)
	activeRegistry, err := r.activeParentRegistry(setup, events)
	if err != nil {
		r.runtime.events.Emit(output.NewRunFinishedEvent(
			0,
			string(agent.StopReasonError),
			"",
			"",
			err,
		))
		return runResult{}, err
	}
	runner := agent.NewRunner()
	state, err := runner.Run(ctx, buildRunRequest(r, setup, activeRegistry, events, hooks))
	reason := string(state.StopReason)
	if reason == "" && err != nil {
		reason = string(agent.StopReasonError)
	}
	r.runtime.events.Emit(output.NewRunFinishedEvent(
		state.TurnCount,
		reason,
		agent.LastAssistantReply(state.Conversation),
		"",
		err,
	))
	if err != nil {
		return runResult{Conversation: state.Conversation, Lineage: state.Lineage, TokenCount: state.TokenCount, StopReason: state.StopReason, ParentUsage: state.ParentUsage, LastMainRequest: state.LastMainRequest}, err
	}

	return runResult{
		Conversation:    state.Conversation,
		Reply:           agent.LastAssistantReply(state.Conversation),
		Diagnostics:     cloneEvents(*diagnostics),
		WorkflowHandoff: state.WorkflowHandoff,
		Lineage:         state.Lineage,
		TokenCount:      state.TokenCount,
		StopReason:      state.StopReason,
		ParentUsage:     state.ParentUsage,
		LastMainRequest: state.LastMainRequest,
	}, nil
}

// lastUserPrompt returns the run preview: the user's own words from the last
// real user message, or "sub-agent results (N)" when the trailing user message
// only delivers results. Runtime notices, skill replays, and the wrapper text a
// delivery carries are not previews, so the scan skips them. A delivery that
// carries sub-agent results and an image has no user text, so it previews as
// the results it delivered; an image-only turn has no preview at all.
func lastUserPrompt(messages []agent.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if agent.IsRealUserMessage(message) {
			if text := agent.UserRequestText(message); text != "" {
				return text
			}
			if n := strings.Count(message.Content, subAgentResultMarker); n > 0 {
				return fmt.Sprintf("sub-agent results (%d)", n)
			}
			return ""
		}
		if message.Role == agent.MessageRoleUser && message.Source == agent.MessageSourceSubAgentResult {
			return fmt.Sprintf("sub-agent results (%d)", countSubAgentResults(message.Content))
		}
	}
	return ""
}

// subAgentResultMarker opens every sub-agent result envelope.
const subAgentResultMarker = "<steiner-sub-agent-result"

func countSubAgentResults(content string) int {
	return max(strings.Count(content, subAgentResultMarker), 1)
}

func toProviderConversation(messages []agent.Message) []provider.Message {
	return agent.ToReplaySafeProviderMessages(messages)
}

func cloneEvents(events []output.Event) []output.Event {
	if len(events) == 0 {
		return nil
	}
	out := make([]output.Event, len(events))
	for i, event := range events {
		out[i] = cloneEvent(event)
	}
	return out
}

// liveConfig returns the runtime config with the current effective model
// assignments overlaid, so a session's live profile changes reach the next
// delegation or fallback resolution.
func (r cliRunner) liveConfig() config.Config {
	cfg := r.runtime.cfg
	if r.currentEffective != nil {
		cfg.Models.Effective = r.currentEffective()
	}
	return cfg
}

// resolveModelFor returns a resolver for model aliases against cfg.
func (r cliRunner) resolveModelFor(cfg config.Config) func(string) (provider.ResolvedModel, error) {
	return func(alias string) (provider.ResolvedModel, error) {
		resolverRuntime := r.runtime
		resolverRuntime.cfg = cfg
		return resolverRuntime.resolveModel(alias)
	}
}

func (r cliRunner) newDelegateDeps(setup runnerSetup, events output.EventSink, searcher web.Searcher, extraAllowedTools map[delegation.AgentType][]string, sandboxTmpDir string) delegation.DelegateDeps {
	cfg := r.liveConfig()
	return delegation.DelegateDeps{
		HostGitOptions:                   delegation.HostGitOptions{Env: append([]string(nil), r.hostGitEnv...), DisableHooksAndFSMonitor: r.disableHostGitHooks},
		RecordWorktreeBranch:             r.recordWorktreeBranch,
		BaseRegistry:                     r.runtime.registry,
		SubAgentCfg:                      r.runtime.cfg.SubAgent,
		AdvisorCfg:                       r.runtime.cfg.Advisor,
		Provider:                         setup.provider,
		Events:                           events,
		WorkDir:                          r.runtime.workDir,
		HomeDir:                          r.runtime.homeDir,
		SessionID:                        r.sessionID(),
		SessionDate:                      r.sessionDate(),
		ResolvedModel:                    setup.baseResolvedModel,
		MaxTokens:                        setup.resolvedModel.EffectiveLimits.MaxOutputTokens,
		StreamingPreferred:               r.streamingPreferred,
		TraceLogger:                      r.runtime.delegationLogger,
		Diagnostics:                      r.runtime.diagnostics,
		Config:                           cfg,
		ResolveModel:                     r.resolveModelFor(cfg),
		CurrentEffectiveModelAssignments: r.currentEffective,
		ProviderFactory:                  r.runtime.providerFactory,
		Searcher:                         searcher,
		UsageRecorder:                    r.runtime.usageRecorder,
		SessionStore:                     r.runtime.delegationSessionStore,
		ActiveController:                 r.runtime.delegationActiveController,
		Supervisor:                       r.runtime.delegationSupervisor,
		GroupScope:                       setup.delegationGroupScope,
		ChildEvents:                      r.runtime.events,
		ImageStore:                       r.runtime.imageStore,
		ExtraAllowedTools:                extraAllowedTools,
		CacheKeyStore:                    r.runtime.delegationCacheKeyStore,
		CacheBaseline:                    r.cacheBaseline,
		AdvisorState:                     r.runtime.advisorState,
		AdvisorBudgetStore:               r.runtime.delegationAdvisorBudgetStore,
		SandboxTmpDir:                    sandboxTmpDir,
		SandboxEnabled:                   r.sandboxEnabled(),
		SandboxWritableMounts:            sandbox.WritableHostMounts(r.runtime.cfg.Sandbox),
		Sandbox:                          r.sandboxWrapper(),
		ModeGetter:                       r.modeGetterFunc,
		AsyncSubAgents:                   r.asyncSubAgents(),
		ExecutorConfig:                   setup.executorConfig,
	}
}

func cloneEvent(event output.Event) output.Event {
	cloned := event
	switch payload := event.Payload.(type) {
	case output.ContextDiagnosticsEvent:
		payload.Notes = append([]string(nil), payload.Notes...)
		cloned.Payload = payload
	case output.StopReasonEvent:
		cloned.Payload = payload
	}
	return cloned
}

func isRetainedDiagnosticEvent(event output.Event) bool {
	switch event.Type {
	case output.EventTypeContextDiagnostics, output.EventTypeStopReason:
		return true
	default:
		return false
	}
}

type loggingProvider struct {
	inner provider.Provider
	sink  output.EventSink
}

func (p loggingProvider) ChatCompletion(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	resp, err := p.inner.ChatCompletion(ctx, req)
	if p.sink != nil {
		p.sink.Emit(output.NewAPIResponseEvent(resp.Message, resp.Usage, resp.FinishReason, err))
	}
	return resp, err
}

func (p loggingProvider) StreamChatCompletion(ctx context.Context, req provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return p.inner.StreamChatCompletion(ctx, req)
}

func (p loggingProvider) SupportsUsageStats() bool {
	return p.inner.SupportsUsageStats()
}

func (p loggingProvider) StatefulTranscript() bool {
	return provider.IsStatefulTranscript(p.inner)
}

// SupportsStatefulCompaction forwards the inner provider's compaction transition
// support, so the agent sees the same capability through the wrapper.
func (p loggingProvider) SupportsStatefulCompaction() bool {
	return provider.SupportsStatefulCompaction(p.inner)
}

// WithEventSink implements delegation.EventSinkScoper so child runs can tag
// provider events with their agent scope without mutating the parent's provider.
func (p loggingProvider) WithEventSink(wrap func(output.EventSink) output.EventSink) provider.Provider {
	if p.sink == nil {
		return p
	}
	return loggingProvider{inner: p.inner, sink: wrap(p.sink)}
}
