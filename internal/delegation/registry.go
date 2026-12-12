package delegation

import (
	"fmt"
	"strings"
	"sync"

	"github.com/deepnoodle-ai/wonton/web"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/usagestats"
)

// DelegateDeps holds the dependencies needed to assemble the active delegate registry.
type DelegateDeps struct {
	// BaseRegistry is the starting registry to clone before registering delegation tools.
	BaseRegistry *tool.Registry
	// SubAgentCfg controls delegate and specialized sub-agent registration.
	SubAgentCfg config.SubAgentConfig
	// AdvisorCfg controls advisor tool registration.
	AdvisorCfg config.AdvisorConfig
	// Provider is the active provider used for child delegation runs.
	Provider provider.Provider
	// Events receives run and tool events emitted while building delegation handlers.
	Events output.EventSink
	// WorkDir is the working directory passed to delegated child agents.
	WorkDir string
	// HomeDir is the home directory passed to delegated child agents.
	HomeDir string
	// SessionID identifies the parent session or oneshot run, used to group this
	// run's tool-call trace files under .steiner/traces/<SessionID>/. Empty means
	// no real session ID is available; the trace writer falls back to a random
	// process-scoped stand-in.
	SessionID string
	// ResolvedModel is the parent's config-resolved model metadata for the current
	// run, used as the fallback model for sub-agents without their own per-type
	// model alias. It must not carry session-time runtime overrides such as
	// reasoning-effort choices (issue #543).
	ResolvedModel provider.ResolvedModel
	// MaxTokens is the maximum completion token budget for delegated child runs.
	MaxTokens int
	// StreamingPreferred reports whether child runs should prefer streaming.
	StreamingPreferred bool
	// SegmentedCompaction is the experimental segment policy forwarded to every
	// child run.
	SegmentedCompaction config.SegmentedCompactionPolicy
	// TraceLogger receives delegation trace output.
	TraceLogger *TraceLogger
	// Diagnostics is the process diagnostics writer, threaded to child runs and
	// child executors so delegated work lands in the same streams as the
	// parent. Emission is added by stages 2-4 of the unified-diagnostics plan
	// (issue #707); a nil writer is a no-op.
	Diagnostics *diagnostics.Writer
	// Config is the full runtime configuration used for child prompt and model resolution.
	Config config.Config
	// ExecutorConfig configures child tool executors (tool output cap and path
	// policy). Callers project it once with tool.ExecutorConfigFromConfig; the
	// zero value applies the default output cap and an empty path policy.
	ExecutorConfig tool.ExecutorConfig
	// ResolveModel resolves a model alias to its provider and model metadata,
	// backed by the session's shared Resolver (memoized, single-flight). Required.
	ResolveModel func(string) (provider.ResolvedModel, error)
	// CurrentEffectiveModelAssignments returns the session's live effective model
	// assignments. When non-nil, specialized sub-agents spawned after the registry
	// is built resolve their per-type aliases and default model from it, so a
	// mid-run profile switch reaches later spawns. Nil falls back to the
	// build-time snapshot in Config.Models.Effective.
	CurrentEffectiveModelAssignments func() config.EffectiveModelAssignments
	// ProviderFactory builds providers for resolved child models when one is required.
	ProviderFactory func(provider.ResolvedModel, string) (provider.Provider, error)
	// Searcher provides the web search backend when available.
	Searcher web.Searcher
	// HostGitOptions controls environment and command-local policy for host-side delegation Git.
	HostGitOptions HostGitOptions
	// RecordWorktreeBranch records successfully provisioned code worktree branches.
	RecordWorktreeBranch func(string)
	// SandboxTmpDir is the path to the sandbox temporary directory inside the
	// project root. When non-empty, child executors inherit it so that /tmp
	// path rewriting works for tools like mutate. Derived from the parent's
	// runtime sandbox at the composition root in cmd/steiner.
	SandboxTmpDir string
	// SandboxEnabled reports whether the parent sandbox is active. Forwarded as
	// a plain value into child prompts so their system preamble renders the same
	// sandbox section as the parent. Derived from the parent's runtime sandbox
	// at the composition root in cmd/steiner.
	SandboxEnabled bool
	// SandboxWritableMounts lists host paths mounted writable in the sandbox,
	// forwarded to child prompts so their system preamble renders the same
	// sandbox section as the parent. Derived from the parent's config at the
	// composition root in cmd/steiner.
	SandboxWritableMounts []string
	// SessionDate is the parent's session date, forwarded to child prompts so
	// they inherit the same session start time as the parent.
	SessionDate prompt.SessionDate
	// Sandbox is the parent's sandbox wrapper, threaded to child executors so
	// they sandbox commands identically to the parent. Derived from the
	// parent's runtime sandbox at the composition root in cmd/steiner; must
	// not be nil (tool.Unsandboxed{} when sandboxing is off).
	Sandbox tool.SandboxWrapper
	// ModeGetter returns the current execution mode. When non-nil, threaded to
	// child executors so they inherit the parent's live execution mode for
	// plan-mode restrictions (path policy and sandbox readOnlyProject).
	ModeGetter func() config.ExecutionMode
	// UsageRecorder is the singleton recorder shared across the process for cache-hit-rate tracking.
	UsageRecorder *usagestats.Recorder
	// SessionStore holds child sessions across turns for follow_up resumption.
	// When nil, BuildDelegateRegistry creates a fresh per-call store (backward-compatible).
	// Callers that need cross-turn follow_up support should provide a long-lived store.
	SessionStore *SessionStore
	// ActiveController tracks and cancels active child delegations.
	ActiveController *ActiveController
	// Supervisor runs child delegations. When nil, a private one is created from
	// SubAgentCfg.MaxParallel over ActiveController.
	Supervisor *Supervisor
	// GroupScope identifies the runtime conversation's group-name ledger. When
	// empty, handlers create one empty scope once for this registry.
	GroupScope string
	// AsyncSubAgents switches sub_agent and follow_up to non-blocking spawns. It is
	// fixed for the session so tool definitions stay stable.
	AsyncSubAgents bool
	// ChildEvents receives child and Delegation* events. Children outlive the
	// run that spawned them, so callers pass a runtime-lifetime sink here rather
	// than a per-run one. When nil, Events is used.
	ChildEvents output.EventSink
	// ExtraAllowedTools provides per-agent-type extra tool names that should be
	// included in child registries beyond the built-in allowlists. Keys are agent
	// types; values are sorted, deduplicated registered tool names. Nil or empty
	// map grants no extra tools.
	ExtraAllowedTools map[AgentType][]string
	// ImageStore provides image lookup for the vision sub-agent tool.
	// When nil, the vision tool is not registered.
	ImageStore *agent.ImageStore
	// CacheKeyStore is the singleton store shared across the process for
	// cache-key reuse. Nil means no reuse: each delegation mints a fresh key.
	CacheKeyStore *CacheKeyStore
	// CacheBaseline is the parent session's cache baseline store, threaded to
	// child run requests so child runs can report shared-prefix diagnostics
	// against their own prior outbound requests. Sharing the parent's store is
	// safe: baseline entries are keyed by prompt cache key, delegation agent
	// ID, and model identity. Same-type siblings intentionally share one
	// prompt cache key (see CacheKeyStore.KeyFor) but each still gets its own
	// baseline entry via its distinct agent ID. Nil disables child baseline
	// tracking.
	CacheBaseline *agent.CacheBaselineStore
	// AdvisorState is the runtime's singleton advisor use counter. Handlers are
	// rebuilt each turn, so sharing it keeps MaxUsesPerRun from resetting every
	// turn. The interactive session resets it on a new conversation identity
	// (clear or a different-ID load); child agents use AdvisorBudgetStore
	// instead. Nil means no reuse: each call gets a private counter, so the cap
	// applies per BuildDelegateRegistry call only.
	AdvisorState *advisor.SharedState
	// AdvisorBudgetStore provides per-child advisor budgets, keyed by agent ID.
	// When non-nil and advisor is enabled, each code/documentor/review/evaluate child gets
	// its own SharedState from the store, surviving follow_up resumptions under
	// the same agent ID. Nil means no child advisor access.
	AdvisorBudgetStore *AdvisorBudgetStore
}

// advisorRuntime holds the resolved advisor provider, model, and configuration.
type advisorRuntime struct {
	provider               provider.Provider
	model                  provider.ResolvedModel
	events                 output.EventSink
	recorder               *usagestats.Recorder
	diagnostics            *diagnostics.Writer
	workDir                string
	pathPolicy             tool.PathPolicy
	cacheKey               string
	maxTokens              *int
	reductionTriggerTokens int
	transportSession       string
	parentTransportSession string
}

// newAdvisorRuntime resolves the advisor model and provider, returning the runtime
// state needed to mint advisor tool definitions. It contains the resolution logic
// from registerAdvisorTool up to and including cache-key resolution.
func newAdvisorRuntime(deps DelegateDeps) (advisorRuntime, error) {
	advisorAlias := strings.TrimSpace(deps.Config.Models.Effective.Advisor)
	if advisorAlias == "" {
		advisorAlias = strings.TrimSpace(deps.Config.Models.Effective.DefaultModel)
	}
	advisorResolved, err := deps.ResolveModel(advisorAlias)
	if err != nil {
		return advisorRuntime{}, fmt.Errorf("resolve advisor model %q: %w", advisorAlias, err)
	}
	if deps.AdvisorCfg.Timeout != nil {
		advisorResolved.ProviderConfig.Timeout = *deps.AdvisorCfg.Timeout
	}
	advisorProvider, err := resolveToolProvider(deps.Provider, deps.ResolvedModel, advisorResolved, deps.ProviderFactory, deps.SessionID)
	if err != nil {
		return advisorRuntime{}, fmt.Errorf("build advisor provider for %q: %w", advisorAlias, err)
	}
	advisorPolicy := tool.NewPathPolicy(deps.WorkDir, deps.Config.Paths)

	return advisorRuntime{
		provider:               advisorProvider,
		model:                  advisorResolved,
		events:                 deps.Events,
		recorder:               deps.UsageRecorder,
		diagnostics:            deps.Diagnostics,
		workDir:                deps.WorkDir,
		pathPolicy:             advisorPolicy,
		cacheKey:               resolveAdvisorCacheKey(deps.CacheKeyStore),
		maxTokens:              deps.AdvisorCfg.MaxTokens,
		reductionTriggerTokens: deps.AdvisorCfg.ContextReductionThresholdTokens,
	}, nil
}

// toolDef mints a tool definition for the advisor bound to a specific budget,
// state, and pending-investigation source. A nil pending source leaves the
// handler unguarded, which is how child advisors are built.
func (r advisorRuntime) toolDef(maxUses int, state *advisor.SharedState, pendingInvestigations func() []string) tool.ToolDef {
	return advisor.ToolDef(advisor.NewHandler(advisor.HandlerDeps{
		Provider: r.provider,
		Model:    r.model,
		Events:   r.events,
		Config: advisor.Config{
			MaxUsesPerRun:                   maxUses,
			MaxTokens:                       r.maxTokens,
			ContextReductionThresholdTokens: r.reductionTriggerTokens,
		},
		UsageRecorder:          r.recorder,
		Diagnostics:            r.diagnostics,
		WorkDir:                r.workDir,
		PathPolicy:             &r.pathPolicy,
		CacheKey:               r.cacheKey,
		SharedState:            state,
		PendingInvestigations:  pendingInvestigations,
		TransportSession:       r.transportSession,
		ParentTransportSession: r.parentTransportSession,
	}))
}

// advisorPendingInvestigations returns the source that refuses top-level
// advisor calls while investigation sub-agents are pending. Both async
// sub-agents and a supervisor are required: exec runs block on every child, and
// without a supervisor there is no pending list to read.
func advisorPendingInvestigations(deps DelegateDeps) func() []string {
	if deps.Supervisor == nil || !deps.AsyncSubAgents {
		return nil
	}
	supervisor := deps.Supervisor
	return func() []string {
		pending := supervisor.Pending()
		labels := make([]string, 0, len(pending))
		for _, subAgent := range pending {
			if BlocksAdvisor(AgentType(subAgent.AgentType)) {
				labels = append(labels, subAgent.AgentType+" "+subAgent.AgentID)
			}
		}
		return labels
	}
}

// resolveAdvisorCacheKey returns the advisor's cache key from store when
// provided, falling back to a freshly minted key when store is nil or fails
// to mint one.
func resolveAdvisorCacheKey(store *CacheKeyStore) string {
	return cacheKeyOrMint(store, cacheKeyAgentTypeAdvisor)
}

// buildAdvisorTools registers parent and child advisor tools when enabled,
// returning an advisorForChild factory if child advisor access is configured.
func buildAdvisorTools(cloned *tool.Registry, deps DelegateDeps) (func(string) (tool.ToolDef, bool), error) {
	if !deps.AdvisorCfg.Enabled {
		return nil, nil
	}
	advRuntime, err := newAdvisorRuntime(deps)
	if err != nil {
		return nil, err
	}
	if deps.SessionID != "" {
		advRuntime.transportSession = deps.SessionID + "-advisor"
		advRuntime.parentTransportSession = deps.SessionID
	}
	cloned.Register(advRuntime.toolDef(deps.AdvisorCfg.MaxUsesPerRun, deps.AdvisorState, advisorPendingInvestigations(deps)))

	if deps.AdvisorBudgetStore == nil {
		return nil, nil
	}
	advisorForChild := func(agentID string) (tool.ToolDef, bool) {
		if agentID == "" {
			return tool.ToolDef{}, false
		}
		state := deps.AdvisorBudgetStore.StateFor(agentID)
		childEvents := deps.ChildEvents
		if childEvents == nil {
			childEvents = deps.Events
		}
		scopedEvents := withAgentScope(agentID, "", childEvents)
		scopedRuntime := advRuntime
		scopedRuntime.events = scopedEvents
		// Sub-agent advisors share one transport session, separate from the
		// parent advisor's. A child call therefore never retires the parent
		// advisor's pooled transport process, and the number of advisor
		// processes stays bounded no matter how many children run.
		if deps.SessionID != "" {
			scopedRuntime.transportSession = deps.SessionID + "-subagent-advisor"
		}
		// Child advisors stay unguarded: a child cannot nest a sub-agent, so
		// no pending list of its own can apply.
		return scopedRuntime.toolDef(deps.AdvisorCfg.MaxUsesPerSubAgent, state, nil), true
	}
	return advisorForChild, nil
}

// cloneWithWebSearch clones the base registry and adds web_search. It is a
// plain tool that does not depend on delegation, so every cloned path gets it.
func cloneWithWebSearch(deps DelegateDeps) *tool.Registry {
	cloned := deps.BaseRegistry.Clone()
	if deps.Searcher != nil {
		cloned.Register(builtin.NewWebSearchTool(deps.Searcher))
	}
	return cloned
}

// VisionSubAgentAvailable reports whether the vision sub-agent tool is
// registered: sub-agent delegation must be enabled and an image store must be
// provided. It does not depend on a per-profile vision model assignment,
// because an unset assignment inherits the profile default model.
func VisionSubAgentAvailable(enabled bool, imageStore *agent.ImageStore) bool {
	return enabled && imageStore != nil
}

// BuildDelegateRegistry assembles the active registry for a run, cloning the base registry
// and registering advisor, delegation, and specialized sub-agent tools when enabled.
func BuildDelegateRegistry(deps DelegateDeps) (*tool.Registry, error) {
	if !deps.SubAgentCfg.Enabled && !deps.AdvisorCfg.Enabled {
		if deps.Searcher == nil {
			return deps.BaseRegistry, nil
		}
		return cloneWithWebSearch(deps), nil
	}

	cloned := cloneWithWebSearch(deps)

	advisorForChild, err := buildAdvisorTools(cloned, deps)
	if err != nil {
		return nil, err
	}

	if !deps.SubAgentCfg.Enabled {
		return cloned, nil
	}
	if deps.ActiveController == nil {
		deps.ActiveController = NewActiveController()
	}

	if deps.ChildEvents == nil {
		deps.ChildEvents = deps.Events
	}
	if deps.Supervisor == nil {
		deps.Supervisor = NewSupervisor(SupervisorOptions{
			MaxParallel: max(deps.SubAgentCfg.MaxParallel, 1),
			Controller:  deps.ActiveController,
		})
	}

	mt := deps.MaxTokens
	store := deps.SessionStore
	if store == nil {
		store = NewSessionStore()
	}

	// extendedBase is used as ParentReg for child agents.
	// fetch_url is always present (via Builtins). Conditionally add web_search.
	extendedBase := deps.BaseRegistry.Clone()
	if deps.Searcher != nil {
		extendedBase.Register(builtin.NewWebSearchTool(deps.Searcher))
	}

	subAgentDeps := SubAgentHandlerDeps{
		Provider:              deps.Provider,
		ParentReg:             extendedBase,
		SubAgentCfg:           deps.SubAgentCfg,
		Events:                deps.ChildEvents,
		Runner:                agent.NewRunner(),
		WorkDir:               deps.WorkDir,
		HomeDir:               deps.HomeDir,
		SessionID:             deps.SessionID,
		ProjectContextConfig:  deps.Config.ProjectContext,
		ResolvedModel:         deps.ResolvedModel,
		MaxTokens:             &mt,
		StreamingPreferred:    deps.StreamingPreferred,
		SegmentedCompaction:   deps.SegmentedCompaction,
		TraceLogger:           deps.TraceLogger,
		Diagnostics:           deps.Diagnostics,
		SessionStore:          store,
		ActiveController:      deps.ActiveController,
		Supervisor:            deps.Supervisor,
		GroupScope:            deps.GroupScope,
		AsyncSubAgents:        deps.AsyncSubAgents,
		ExtraAllowedTools:     deps.ExtraAllowedTools,
		UsageRecorder:         deps.UsageRecorder,
		SandboxTmpDir:         deps.SandboxTmpDir,
		SandboxEnabled:        deps.SandboxEnabled,
		SandboxWritableMounts: deps.SandboxWritableMounts,
		SessionDate:           deps.SessionDate,
		Sandbox:               deps.Sandbox,
		ModeGetter:            deps.ModeGetter,
		CacheKeyStore:         deps.CacheKeyStore,
		CacheBaseline:         deps.CacheBaseline,
		MaxParallelTools:      deps.Config.Limits.MaxParallelTools,
		ExecutorConfig:        deps.ExecutorConfig,
		ContextManagement:     deps.Config.ContextManagement,
		AdvisorForChild:       advisorForChild,
		AdvisorSubAgentBudget: deps.AdvisorCfg.MaxUsesPerSubAgent,
		LSPEnabled:            deps.Config.LSP.Enabled && len(deps.Config.LSP.Servers) > 0,
		Config:                deps.Config,
		ResolveModel:          deps.ResolveModel,
		ProviderFactory:       deps.ProviderFactory,
		CompactionTargets:     NewCompactionFallbackTargets(),
		CurrentEffective:      deps.CurrentEffectiveModelAssignments,
		HostGitOptions:        deps.HostGitOptions,
		RecordWorktreeBranch:  deps.RecordWorktreeBranch,
	}
	ensureSupervisor(&subAgentDeps)

	// Register the follow_up tool.
	cloned.Register(FollowUpToolDef(NewFollowUpHandler(subAgentDeps)))

	// Build a model resolver for specialized tools to use per-type model aliases.
	modelResolver := buildModelResolver(deps)

	// Register a specialized tool for each agent type.
	// Skip research agent when no search backend is configured.
	// Skip vision agent when its tool prerequisites are unavailable.
	specializedDeps := SpecializedToolDeps{
		SubAgentHandlerDeps:         subAgentDeps,
		ModelResolver:               modelResolver,
		ImageStore:                  deps.ImageStore,
		AgentModels:                 deps.Config.Models.Effective.SubAgents,
		DefaultModel:                deps.Config.Models.Effective.DefaultModel,
		CurrentEffectiveAssignments: deps.CurrentEffectiveModelAssignments,
	}
	var excludeTypes []AgentType
	if deps.Searcher == nil {
		excludeTypes = append(excludeTypes, AgentTypeResearch)
	}
	if !VisionSubAgentAvailable(deps.SubAgentCfg.Enabled, deps.ImageStore) {
		excludeTypes = append(excludeTypes, AgentTypeVision)
	}
	cloned.Register(SubAgentToolDef(specializedDeps, excludeTypes))

	return cloned, nil
}

// buildModelResolver returns a function that resolves a model alias to its provider and model metadata.
// The parent SessionID passed to ProviderFactory is transport affinity for the
// parent run (including OpenCode's X-Opencode-Session); child and advisor
// PromptCacheKeys remain separately scoped by their agent type.
func buildModelResolver(deps DelegateDeps) func(string) (provider.Provider, provider.ResolvedModel, error) {
	return buildModelResolverWithResolve(deps, deps.ResolveModel)
}

// buildModelResolverWithResolve wraps resolve (backed by the session's
// memoized, single-flight provider.Resolver) with warning-emission dedup:
// each alias's warnings are emitted at most once per call to this function
// (i.e. once per registry build), even though the underlying resolve may be
// called again on cache miss.
func buildModelResolverWithResolve(deps DelegateDeps, resolve func(string) (provider.ResolvedModel, error)) func(string) (provider.Provider, provider.ResolvedModel, error) {
	var warned sync.Map
	return func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		alias = strings.TrimSpace(alias)
		resolved, err := resolve(alias)
		if err != nil {
			return nil, provider.ResolvedModel{}, err
		}
		if _, loaded := warned.LoadOrStore(alias, struct{}{}); !loaded {
			emitModelWarnings(deps.Events, resolved)
		}
		if deps.ProviderFactory == nil {
			return deps.Provider, resolved, nil
		}
		p, err := deps.ProviderFactory(resolved, deps.SessionID)
		if err != nil {
			return nil, provider.ResolvedModel{}, err
		}
		return p, resolved, nil
	}
}

func emitModelWarnings(events output.EventSink, model provider.ResolvedModel) {
	if events == nil {
		return
	}
	for _, warning := range model.Warnings {
		events.Emit(output.NewConfigWarningEvent(warning))
	}
}

func resolveToolProvider(current provider.Provider, currentModel provider.ResolvedModel, target provider.ResolvedModel, providerFactory func(provider.ResolvedModel, string) (provider.Provider, error), sessionID string) (provider.Provider, error) {
	if providerFactory != nil {
		// Keep parent SessionID as transport affinity; advisor's PromptCacheKey
		// is allocated separately and is not a replacement for this ID.
		return buildOwnedProvider(providerFactory, target, sessionID)
	}
	if current != nil && currentModel.ProviderAlias == target.ProviderAlias && currentModel.EffectiveProviderType == target.EffectiveProviderType {
		return current, nil
	}
	return nil, fmt.Errorf("provider factory is required for advisor model %q", target.Alias)
}
