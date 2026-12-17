package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

var fallbackWarningModels sync.Map

var errProviderRequired = errors.New("provider is required")

type runnerSetup struct {
	resolvedModel provider.ResolvedModel
	// baseResolvedModel is the config-resolved parent model before any session-time
	// reasoning override was applied. It is passed to delegation so sub-agents
	// falling back to the parent's model inherit the model's configured reasoning
	// default rather than the orchestrator's runtime override (issue #543).
	baseResolvedModel    provider.ResolvedModel
	provider             provider.Provider
	modelBudget          prompt.ModelTokenBudget
	assembly             prompt.AssemblyOptions
	runMode              string
	conversation         []agent.Message
	delegationGroupScope string
	// executorConfig is projected once from the runtime config in prepareRun and
	// shared by the parent executor and delegation children.
	executorConfig tool.ExecutorConfig
}

func (r cliRunner) prepareRun(conversation []agent.Message, skillNames []string) (runnerSetup, error) {
	alias := r.selectedAlias()
	rm, err := r.runtime.resolveModel(alias)
	if err != nil {
		return runnerSetup{}, err
	}
	baseModel := rm
	if r.currentReasoningOverride != nil {
		rm, err = provider.ApplyReasoningOverride(rm, r.currentReasoningOverride())
		if err != nil {
			return runnerSetup{}, err
		}
	}
	if r.runtime.visionCapabilities != nil {
		r.runtime.visionCapabilities.SetDerived(alias, agent.VisionStateFromPtr(rm.Vision))
	}
	emitFallbackWarnings(r.runtime.events, rm)
	emitTransportDiagnostic(r.runtime.events, rm)

	prov, err := r.runtimeProvider(rm)
	if err != nil {
		return runnerSetup{}, err
	}
	modelBudget := prompt.ModelBudgetFromEffectiveLimits(rm.EffectiveLimits)

	return runnerSetup{
		resolvedModel:     rm,
		baseResolvedModel: baseModel,
		provider:          loggingProvider{inner: prov, sink: r.runtime.events},
		modelBudget:       modelBudget,
		assembly:          r.promptAssembly(conversation, skillNames, modelBudget, rm.Prompts),
		runMode:           r.normalizedRunMode(),
		conversation:      conversation,
		executorConfig:    tool.ExecutorConfigFromConfig(r.runtime.cfg).WithExtraRoots(r.runtime.extraRoots),
	}, nil
}

func emitTransportDiagnostic(events evt.EventSink, rm provider.ResolvedModel) {
	if rm.EffectiveTransport == provider.TransportConfigured {
		return
	}
	if events != nil {
		events.Emit(evt.NewTransportDiagnosticEvent(evt.TransportDiagnosticParams{
			Model:          rm.BackendModelID,
			ConfiguredType: string(rm.ProviderConfig.Type),
			EffectiveType:  string(rm.EffectiveProviderType),
			MetadataSource: string(rm.Facts.Transport.Source),
			Reason:         rm.TransportOverrideReason,
		}))
	}
}

func emitFallbackWarnings(events evt.EventSink, rm provider.ResolvedModel) {
	if len(rm.Warnings) == 0 {
		return
	}
	if events == nil {
		return
	}
	key := rm.Alias + "\x00" + rm.BackendModelID
	if _, loaded := fallbackWarningModels.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	for _, warn := range rm.Warnings {
		events.Emit(evt.NewConfigWarningEvent(warn))
	}
}

func resetFallbackModelWarnings() {
	fallbackWarningModels.Range(func(key, _ any) bool {
		fallbackWarningModels.Delete(key)
		return true
	})
}

func (r cliRunner) selectedAlias() string {
	if r.currentAlias != nil {
		return r.currentAlias()
	}
	if r.currentModel != nil {
		// Reverse lookup: find the alias whose ModelConfig matches the one returned.
		selected := r.currentModel()
		for alias, mc := range r.runtime.cfg.Models.Definitions {
			if mc.ID == selected.ID && mc.Provider == selected.Provider {
				return alias
			}
		}
	}
	if alias := r.runtime.cfg.Models.Effective.ActiveOrchestratorModel; alias != "" {
		return alias
	}
	return r.runtime.cfg.Models.Effective.DefaultModel
}

func (r cliRunner) runtimeProvider(rm provider.ResolvedModel) (provider.Provider, error) {
	if r.runtime.providerFactory == nil {
		if r.runtime.provider == nil {
			return nil, errProviderRequired
		}
		return r.runtime.provider, nil
	}
	prov, err := r.runtime.providerFactory(rm, r.sessionID())
	if err != nil {
		return nil, err
	}
	if prov == nil {
		return nil, errProviderRequired
	}
	return prov, nil
}

// activeParentRegistry builds the tool registry a parent run sends: the base
// registry plus the search backend, sandbox and delegation tools, with the MCP
// exposure projection derived from the registered set. A normal run and a
// manual compaction that has no parent snapshot build through it, so the
// compaction prefix carries the same tool definitions. It only reads the
// runtime's shared stores, so building one creates no second supervisor,
// session store or active controller.
//
// The MCP projection is derived at composition time from the completed
// registered set: in interactive mode the session runner has already
// WaitInit'ed and re-registered late MCP defs before the run or compaction, so
// the projection always sees the final tool list.
func (r cliRunner) activeParentRegistry(setup runnerSetup, events evt.EventSink) (*tool.Registry, error) {
	searcher, err := builtin.NewSearchBackend(r.runtime.cfg.Search)
	if err != nil {
		return nil, fmt.Errorf("create search backend: %w", err)
	}
	exposure := BuildMCPExposure(r.runtime.registry.Definitions(), r.runtime.cfg.MCP.Servers)
	sandboxTmpDir := ""
	if r.sandboxEnabled() {
		sandboxTmpDir = r.runtime.sandbox.TmpDir()
	}
	return delegation.BuildDelegateRegistry(r.newDelegateDeps(setup, events, searcher, exposure, sandboxTmpDir))
}

// CompactWithLineage compacts conversation for the run whose lineage is given.
// The lineage supplies the backend state the summary request is issued against.
// It reports whether the summary cleared that state and whether a stage applied.
// lastMainRequest is the run's last main request. It seeds the compaction
// fallback's cold-cache check, as it does for a normal run.
//
// tools are the parent request's tool definitions when the process still holds
// them. Empty means no parent snapshot is available, as after a resume, so the
// parent registry is rebuilt from the live configuration to keep the summary
// request's prefix aligned with a normal run.
func (r cliRunner) CompactWithLineage(ctx context.Context, conversation []agent.Message, lineage agent.ConversationLineage, lastMainRequest agent.LastMainRequest, skillNames []string, tools []provider.ToolSpec, steering string) ([]agent.Message, bool, bool, error) {
	setup, err := r.prepareRun(nil, skillNames)
	if err != nil {
		return nil, false, false, err
	}
	if len(tools) == 0 {
		registry, err := r.activeParentRegistry(setup, r.runtime.events)
		if err != nil {
			return nil, false, false, fmt.Errorf("rebuild compaction tools: %w", err)
		}
		tools = registry.ToProviderSpecs()
	}
	req := r.compactionRunRequest(setup, tools, lastMainRequest)
	if r.runtime.usageRecorder != nil {
		req.UsageRecorder = r.runtime.usageRecorder
	}
	return agent.NewRunner().CompactWithLineage(ctx, req, lineage, conversation, steering)
}

// compactionRunRequest builds the summary request CompactWithLineage issues. It
// shares the session's cache identity and carries the provider's prompt cache
// TTL, independent of the compaction fallback.
func (r cliRunner) compactionRunRequest(setup runnerSetup, tools []provider.ToolSpec, lastMainRequest agent.LastMainRequest) agent.RunRequest {
	cfg := r.liveConfig()
	req := agent.RunRequest{
		Provider:            setup.provider,
		Tools:               provider.CloneTools(tools),
		Prompt:              setup.assembly,
		ModelBudget:         setup.modelBudget,
		ResolvedModel:       setup.resolvedModel,
		Events:              r.runtime.events,
		CompactionLogPath:   r.runtime.compactionLogFile,
		SegmentedCompaction: cfg.ContextManagement.CompactionSegments,
		HistoryArchive:      r.historyArchive,
		RecallArchive:       r.recallArchive,
		PromptCacheKey:      r.promptCacheKey(),
		TransportSession:    r.sessionID(),
		Diagnostics:         r.runtime.diagnostics,
		// Compaction shares the session's cache baseline so its diagnostics can
		// report the shared prefix with the parent's last accepted request. It
		// never promotes the baseline (see completeCompactionCall), so a normal
		// turn is still the predecessor for the next comparison.
		CacheBaseline: r.cacheBaseline,
		// The seed is identity-checked against the request, as in buildRunRequest.
		SeedLastMainRequest: lastMainRequest,
		PromptCacheTTL:      cfg.PromptCacheTTL(setup.resolvedModel.ProviderAlias),
	}
	req.CompactionFallback = r.compactionFallback(setup, req.TransportSession, req.PromptCacheKey)
	return req
}

func (r cliRunner) promptAssembly(conversation []agent.Message, skillNames []string, modelBudget prompt.ModelTokenBudget, prompts config.ModelPrompts) prompt.AssemblyOptions {
	return prompt.AssemblyOptions{
		HomeDir:                   r.runtime.homeDir,
		ProjectRoot:               r.runtime.projectRoot,
		SkillsRoots:               prompt.SkillRoots(r.runtime.homeDir, r.runtime.projectRoot),
		SkillNames:                append([]string(nil), skillNames...),
		SkillsBundledFS:           r.runtime.skillBundledFS,
		ModelBudget:               modelBudget,
		PromptOverrides:           prompts,
		ProjectContextBudgetBytes: r.runtime.cfg.ProjectContext.MaxBytes,
		ProjectAgentsPath:         r.projectAgentsPath,
		ProjectContextExtraFiles:  append([]string(nil), r.runtime.cfg.ProjectContext.ExtraFiles...),
		ProjectContextIgnoreFiles: append([]string(nil), r.runtime.cfg.ProjectContext.IgnoreFiles...),
		DelegationEnabled:         r.runtime.cfg.SubAgent.Enabled,
		OrchestrationLevel:        r.orchestrationLevel(),
		AsyncSubAgents:            r.asyncSubAgents(),
		AdvisorEnabled:            r.runtime.cfg.Advisor.Enabled,
		LSPEnabled:                r.runtime.cfg.LSP.Enabled && len(r.runtime.cfg.LSP.Servers) > 0,
		SandboxEnabled:            r.sandboxEnabled(),
		SandboxWritableMounts:     sandbox.WritableHostMounts(r.runtime.cfg.Sandbox),
		PhasePrompt:               r.phasePrompt,
		WorkflowMode:              r.workflowMode,
		Conversation:              toProviderConversation(conversation),
		CachedStaticContext:       r.staticContext,
		StaticContextScope:        r.sessionID(),
		SessionDate:               r.sessionDate(),
	}
}

// sandboxEnabled reports whether the runtime sandbox is active.
func (r cliRunner) sandboxEnabled() bool {
	return r.runtime.sandbox != nil && r.runtime.sandbox.Enabled()
}

// sandboxWrapper returns the tool.SandboxWrapper for this runtime, explicitly
// tool.Unsandboxed{} when no sandbox is configured, so callers never need to
// nil-check the runtime sandbox before constructing an Executor.
func (r cliRunner) sandboxWrapper() tool.SandboxWrapper {
	if r.runtime.sandbox == nil {
		return tool.Unsandboxed{}
	}
	return r.runtime.sandbox
}

// asyncSubAgents reports whether sub_agent and follow_up return acks with
// results delivered later; exec keeps them blocking.
func (r cliRunner) asyncSubAgents() bool {
	return r.normalizedRunMode() != "exec"
}

func (r cliRunner) normalizedRunMode() string {
	runMode := strings.TrimSpace(r.runMode)
	if runMode == "" {
		return "exec"
	}
	return runMode
}

func retainDiagnosticEvents(base evt.EventSink) (evt.EventSink, *[]evt.Event) {
	diagnostics := make([]evt.Event, 0, 4)
	// Parallel tool execution emits diagnostic events from multiple goroutines,
	// so append must be serialized. Readers only run after the producing run has
	// joined, which the run loop guarantees, so no lock is needed to read.
	var mu sync.Mutex
	events := output.NewMultiSink(
		base, evt.
			SinkFunc(func(event evt.Event) {
				if isRetainedDiagnosticEvent(event) {
					mu.Lock()
					diagnostics = append(diagnostics, event)
					mu.Unlock()
				}
			}),
	)
	return events, &diagnostics
}

// runHooks are the per-run hooks a conversation driver or steer queue supplies.
// The zero value runs without a boundary inbox.
type runHooks struct {
	drainInbox           func() agent.InboxDrain
	pendingSubAgents     func() []agent.PendingSubAgent
	delegationGroupScope string
	// lineage seeds the run's backend state; the zero value starts without one.
	lineage agent.ConversationLineage
	// maxTokens tightens the configured token limit when positive.
	maxTokens int
	// parentUsage seeds the run's stateful compaction trigger; nil starts without one.
	parentUsage *agent.ParentUsage
	// lastMainRequest seeds the run's last main request; the zero value starts without one.
	lastMainRequest agent.LastMainRequest
	// historyCompacted seeds the run's compaction signal after an accepted manual
	// compaction; the first normal call reports the replay as expected.
	historyCompacted bool
}

// compactionFallback returns the lazy compaction fallback for a request on
// setup's main model. sessionID and cacheScope are the transport session and
// prompt cache key the request was built with, so the fallback shares their
// scope. Nothing resolves or builds until a compaction needs the fallback.
// ProviderFactory is the runtime factory, so every provider type, including
// claude_subscription, builds through the same path as the main model.
func (r cliRunner) compactionFallback(setup runnerSetup, sessionID, cacheScope string) agent.CompactionFallback {
	cfg := r.liveConfig()
	return delegation.NewCompactionFallback(delegation.CompactionFallbackParams{
		Config:          &cfg,
		Main:            setup.resolvedModel,
		ResolveModel:    r.resolveModelFor(cfg),
		ProviderFactory: r.runtime.providerFactory,
		SessionID:       sessionID,
		Targets:         r.compactionTargets,
		CacheScope:      cacheScope,
	})
}

func buildRunRequest(r cliRunner, setup runnerSetup, activeRegistry *tool.Registry, events evt.EventSink, hooks runHooks) agent.RunRequest {
	maxTokens := setup.resolvedModel.EffectiveLimits.MaxOutputTokens
	sandboxTmpDir := ""
	if r.sandboxEnabled() {
		sandboxTmpDir = r.runtime.sandbox.TmpDir()
	}
	executor := tool.NewExecutorWithConfig(activeRegistry, setup.executorConfig, r.approver, r.runtime.workDir, sandboxTmpDir, r.sandboxWrapper())
	executor = executor.WithDiagnostics(r.runtime.diagnostics)
	executor = executor.WithDiagnosticsScope(diagnostics.SourceParent, "", "")
	if r.modeGetterFunc != nil {
		executor = executor.WithModeGetter(r.modeGetterFunc)
	}
	cfg := r.liveConfig()
	visionCapabilities := r.runtime.visionCapabilities
	if visionCapabilities != nil {
		delegation.SyncVisionRouteAvailability(cfg, r.runtime.imageStore, visionCapabilities)
		visionCapabilities = visionCapabilities.SnapshotWithSubAgentConfigured(visionCapabilities.SubAgentConfigured())
	}
	// A nil supervisor must stay a nil interface, not a typed-nil sealer.
	var sealer agent.ToolBatchSealer
	if r.runtime.delegationSupervisor != nil {
		sealer = r.runtime.delegationSupervisor
	}
	req := agent.RunRequest{
		Provider:      setup.provider,
		Executor:      executor,
		Tools:         activeRegistry.ToProviderSpecs(),
		Prompt:        setup.assembly,
		ModelBudget:   setup.modelBudget,
		ResolvedModel: setup.resolvedModel,
		MaxTokens:     &maxTokens,
		Limits: agent.Limits{
			MaxTurns:         r.maxTurns,
			MaxTokens:        r.runtime.cfg.Limits.MaxTokens,
			ModelCallTimeout: time.Duration(r.runtime.cfg.Limits.ModelCallTimeout.Duration()),
		},
		Diagnostics:         r.runtime.diagnostics,
		Events:              events,
		ContextManager:      agent.NewContextStateManager(cfg.ContextManagement),
		StreamingPreferred:  r.streamingPreferred,
		CompactionLogPath:   r.runtime.compactionLogFile,
		SegmentedCompaction: cfg.ContextManagement.CompactionSegments,
		HistoryArchive:      r.historyArchive,
		RecallArchive:       r.recallArchive,
		DrainInbox:          hooks.drainInbox,
		Sealer:              sealer,
		GroupScope:          setup.delegationGroupScope,
		PendingSubAgents:    hooks.pendingSubAgents,
		PromptCacheKey:      r.promptCacheKey(),
		TransportSession:    r.sessionID(),
		CacheBaseline:       r.cacheBaseline,
		PromptCacheTTL:      cfg.PromptCacheTTL(setup.resolvedModel.ProviderAlias),
		VisionCapabilities:  visionCapabilities,
		ImageStore:          r.runtime.imageStore,
		SourceConversation:  setup.conversation,
		SeedLineage:         hooks.lineage,
		SeedParentUsage:     hooks.parentUsage,
		SeedLastMainRequest: hooks.lastMainRequest,
		HistoryCompacted:    hooks.historyCompacted,
	}
	// Reserve child agent IDs from the run's delegation epoch in parent
	// call-emission order so concurrent specialized and vision handlers bind to
	// their own call's ID instead of racing the ID generator. A nil supervisor
	// leaves the handler fallback.
	if sup := r.runtime.delegationSupervisor; sup != nil {
		req.ReserveDelegationAgentID = sup.ReserveAgentID
	}
	// delegation.IsDelegationTool matching a name has no effect when
	// delegation is disabled: BuildDelegateRegistry never registers
	// delegation tools into activeRegistry in that case, so the model can
	// never call a name the predicate would match. No branching is needed.
	req.ParallelClassOf = func(name string) agent.ParallelClass {
		if delegation.IsDelegationTool(name) {
			return agent.ParallelClassDelegation
		}
		if activeRegistry.IsParallelSafe(name) {
			return agent.ParallelClassTool
		}
		return agent.ParallelClassNone
	}
	if hooks.maxTokens > 0 && (req.Limits.MaxTokens <= 0 || hooks.maxTokens < req.Limits.MaxTokens) {
		req.Limits.MaxTokens = hooks.maxTokens
	}
	req.MaxParallelTools = r.runtime.cfg.Limits.MaxParallelTools
	req.MaxParallelDelegations = r.runtime.cfg.SubAgent.MaxParallel
	req.CompactionFallback = r.compactionFallback(setup, req.TransportSession, req.PromptCacheKey)
	if r.runtime.usageRecorder != nil {
		req.UsageRecorder = r.runtime.usageRecorder
	}
	// A between-turn drain is the only pending image delivery the driver has not
	// saved, so the run checkpoints it against the session store before the next
	// provider attempt. Without a store there is nothing to write to.
	if hooks.drainInbox != nil && r.runtime.sessionStore != nil && r.sessionID() != "" {
		store, sessionID := r.runtime.sessionStore, r.sessionID()
		req.PersistPendingImageDelivery = func(lineage agent.ConversationLineage) error {
			return interactive.PersistRunLineage(store, sessionID, lineage)
		}
	}
	return req
}
