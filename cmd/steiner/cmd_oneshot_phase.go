package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
)

type oneshotOrchestrator interface {
	Run(context.Context) (oneshot.Manifest, error)
	Resume(context.Context) (oneshot.Manifest, error)
}

var newOneshotOrchestrator = func(deps oneshot.Dependencies) (oneshotOrchestrator, error) {
	return oneshot.NewOrchestrator(deps)
}

type phaseRunner struct {
	runner cliRunner
	// steers is the launching session's steer queue, or nil when headless.
	steers *agent.SteerQueue
	// closeOnce releases the phase runtime at most once across RunPhase's
	// deferred close and an orchestrator closing an abandoned runner.
	closeOnce *sync.Once
}

// phaseRunnerParams holds what a phase runtime is built from. The oneshot
// orchestrator passes a nil Approver because a phase has no user to answer an
// approval prompt, and the executor denies every prompt when its responder is
// nil.
type phaseRunnerParams struct {
	ProjectRoot        string
	WorkDir            string
	ModelAlias         string
	Approver           tool.ApprovalResponder
	AdvisorCfg         config.AdvisorConfig
	MaxTurns           int
	RunMode            string
	StreamingPreferred bool
	Events             evt.EventSink
	PromptCacheKey     string
	SessionID          string
	SessionDate        prompt.SessionDate
	PhasePrompt        string
	ProjectAgentsPath  string
	WorkflowMode       prompt.WorkflowMode
	CurrentEffective   func() config.EffectiveModelAssignments
	OrchestrationLevel func() config.OrchestrationLevel
	// CacheBaseline is the baseline store shared by every phase of one oneshot
	// execution; see phaseRunnerFactory.baseline.
	CacheBaseline        *agent.CacheBaselineStore
	SandboxWriteRoot     string
	SandboxStatus        string
	SandboxDetail        string
	HostGitEnv           []string
	RecordWorktreeBranch func(string)
	SandboxScope         sandbox.WriteScope
	// Steers is the launching session's steer queue; nil for a headless run.
	Steers *agent.SteerQueue
}

// phaseFlagsCopy returns the flags a oneshot phase runtime is built from. The
// launching command's *cliFlags is never mutated, and slice fields are cloned
// so each copy owns its backing array.
func phaseFlagsCopy(flags *cliFlags) cliFlags {
	phaseFlags := *flags
	phaseFlags.set = slices.Clone(flags.set)
	return phaseFlags
}

// buildPhaseRuntime is the runtime constructor used by newPhaseRunner; tests
// replace it to observe the flags a phase runtime is built from. A phase
// runtime runs inside the launching oneshot or TUI process, so it leaves
// process logging to that owner.
var buildPhaseRuntime = buildPhaseRuntimeDefault
var buildPhaseRuntimeWithOptions = buildNestedRuntimeWithOptions

func buildPhaseRuntimeDefault(ctx context.Context, cmd *cobra.Command, flags *cliFlags, projectRoot, workDir, modelAlias string) (cliRuntime, error) {
	return buildNestedRuntimeWithOptions(ctx, cmd, flags, projectRoot, workDir, modelAlias, runtimeBuildOptions{})
}

func newPhaseRunner(ctx context.Context, cmd *cobra.Command, flags *cliFlags, params phaseRunnerParams) (oneshot.PhaseRunner, error) {
	// A phase runtime is single-use and has no readiness wait of its own, so it
	// must block on MCP connects even when the launching TUI runs asyncMCP.
	phaseFlags := phaseFlagsCopy(flags)
	phaseFlags.asyncMCP = false
	phaseFlags.modelRequirement = requireOrchestratorModel
	// The launching TUI may be live while this phase runtime builds, so the
	// startup logger must not write to the console below it.
	phaseFlags.startupLog = nil
	var runtime cliRuntime
	var err error
	if params.SandboxStatus == "active" {
		if params.SandboxWriteRoot == "" {
			return nil, errors.New("active oneshot sandbox requires an explicit write root")
		}
		if params.SandboxScope.WorkTree == "" || params.SandboxScope.GitDir == "" || params.SandboxScope.CommonDir == "" {
			return nil, errors.New("active oneshot sandbox requires complete Git write scope identities")
		}
		if params.SandboxScope.WorkTree != params.SandboxWriteRoot || params.WorkDir != params.SandboxWriteRoot {
			return nil, errors.New("oneshot sandbox write root must match scope worktree and runtime work directory")
		}
	}
	if params.SandboxWriteRoot != "" {
		runtime, err = buildPhaseRuntimeWithOptions(ctx, cmd, &phaseFlags, params.ProjectRoot, params.WorkDir, params.ModelAlias, runtimeBuildOptions{
			SandboxScope:     &params.SandboxScope,
			SandboxWriteRoot: params.SandboxWriteRoot,
			SandboxStatus:    params.SandboxStatus,
			SandboxDetail:    params.SandboxDetail,
			SandboxWarning:   true,
		})
	} else {
		runtime, err = buildPhaseRuntime(ctx, cmd, &phaseFlags, params.ProjectRoot, params.WorkDir, params.ModelAlias)
	}
	if err != nil {
		return nil, err
	}
	if params.Events != nil {
		runtime.events = output.NewMultiSink(params.Events, runtime.events)
		// The runtime was built with the non-interactive sink, so re-point the
		// sandbox tmp warning at the phase's merged sink.
		wireSandboxTmpWarning(runtime.sandbox, runtime.events)
	}
	phaseAdvisor := runtime.cfg.Advisor
	if params.AdvisorCfg.MaxUsesPerRun > 0 {
		phaseAdvisor.MaxUsesPerRun = params.AdvisorCfg.MaxUsesPerRun
	}
	if params.AdvisorCfg.MaxTokens != nil {
		value := *params.AdvisorCfg.MaxTokens
		phaseAdvisor.MaxTokens = &value
	}
	phaseAdvisor.Enabled = true
	runtime.cfg.Advisor = phaseAdvisor

	runner := cliRunner{
		runtime:              runtime,
		approver:             params.Approver,
		maxTurns:             params.MaxTurns,
		runMode:              params.RunMode,
		streamingPreferred:   params.StreamingPreferred,
		projectAgentsPath:    params.ProjectAgentsPath,
		promptCacheKeyFn:     func() string { return params.PromptCacheKey },
		sessionIDFn:          func() string { return params.SessionID },
		sessionDateFn:        func() prompt.SessionDate { return params.SessionDate },
		phasePrompt:          params.PhasePrompt,
		workflowMode:         params.WorkflowMode,
		currentEffective:     params.CurrentEffective,
		orchestrationLevelFn: params.OrchestrationLevel,
		staticContext:        &prompt.StaticContextCache{},
		hostGitEnv:           append([]string(nil), params.HostGitEnv...),
		recordWorktreeBranch: params.RecordWorktreeBranch,
		cacheBaseline:        params.CacheBaseline,
		compactionTargets:    delegation.NewCompactionFallbackTargets(),
	}
	if alias := strings.TrimSpace(params.ModelAlias); alias != "" {
		runner.currentAlias = func() string {
			return alias
		}
	}
	return phaseRunner{runner: runner, steers: params.Steers, closeOnce: &sync.Once{}}, nil
}

// phaseHistoryArchive returns the archive that a phase's compaction writes to,
// keyed on the phase session ID. It is nil without a session store, so a
// runtime without one does not wrap a nil store in a non-nil interface.
func phaseHistoryArchive(rt *cliRuntime, phaseSessionID string) agent.HistoryArchive {
	return newHistoryArchive(rt.sessionStore, func() string { return phaseSessionID })
}

// phaseRecallArchive returns the recall archive that a phase's compaction
// writes to, keyed on the phase session ID. It is nil without a session store,
// so a runtime without one does not wrap a nil store in a non-nil interface.
func phaseRecallArchive(rt *cliRuntime, phaseSessionID string) agent.RecallArchive {
	return newRecallArchive(rt.sessionStore, func() string { return phaseSessionID })
}

// newHistoryArchive returns the archive for the session that sessionID
// resolves, or nil when store is nil.
func newHistoryArchive(store *session.Store, sessionID func() string) agent.HistoryArchive {
	if store == nil {
		return nil
	}
	return session.NewHistoryArchive(store, sessionID)
}

// recallArchive stores recall entries in the session that sessionID resolves.
// sessionID is read on every call, so the archive follows the active session.
type recallArchive struct {
	store     *session.Store
	sessionID func() string
}

var _ agent.RecallArchive = recallArchive{}

// newRecallArchive returns the recall archive for the session that sessionID
// resolves, or nil when store is nil.
func newRecallArchive(store *session.Store, sessionID func() string) agent.RecallArchive {
	if store == nil {
		return nil
	}
	return recallArchive{store: store, sessionID: sessionID}
}

// Write stores entry for the current session and returns its absolute path.
func (a recallArchive) Write(ctx context.Context, entry agent.RecallEntry) (string, error) {
	return a.store.WriteRecall(ctx, a.sessionID(), entry)
}

// Path returns the absolute path Write would use for name, or "" when the
// session id or name is invalid. It writes nothing.
func (a recallArchive) Path(name string) string {
	path, err := a.store.RecallPath(a.sessionID(), name)
	if err != nil {
		return ""
	}
	return path
}

func (r phaseRunner) RunPhase(ctx context.Context, in oneshot.PhaseRunInput) (oneshot.RunResult, error) {
	// The archives are keyed on the phase session, not the run ID. r is a value
	// copy, so these overrides are local to this call.
	r.runner.historyArchive = phaseHistoryArchive(&r.runner.runtime, in.Session.ID)
	r.runner.recallArchive = phaseRecallArchive(&r.runner.runtime, in.Session.ID)
	// Close runs after RunPhaseOnDriver has already shut the sub-agents down
	// and settled the driver, so its own shutdown is a no-op on failure.
	defer func() { _ = r.Close() }()
	resetFallbackModelWarnings()

	rt := &r.runner.runtime
	// The scope lives as long as this phase's single driver; its episodes run
	// sequentially, which sequence-based batch sealing requires.
	groupScope, releaseGroupScope := rt.openGroupScope()
	defer releaseGroupScope()
	rec := &driverRunRecord{}
	host := interactive.PhaseDriverHost{
		Run:           r.runner.driverRun(in.SkillNames, groupScope, rec),
		SetRunFailure: func(f func(error)) { rec.onFailure = f },
		RunFailure:    rec.runFailure,
		RunTotals:     rec.totals,
		Shutdown: func(ctx context.Context, cause delegation.CancelCause) {
			shutdownDelegation(ctx, rt, cause)
		},
		Events:              rt.events,
		MaxTokensPerEpisode: rt.cfg.Limits.MaxTokens,
		Steers:              r.steers,
		Images:              rt.imageStore,
	}
	if sup := rt.delegationSupervisor; sup != nil {
		host.Background = sup
		host.SetSink = sup.SetCompletionSink
		host.Canceller = delegationCanceller{s: sup}
		// The driver calls this under its output mutex, so it only takes the
		// supervisor mutex (outputMu then supervisor.mu).
		host.SnapshotOutputs = func() (agent.SubAgentOutputLedger, bool) {
			return sup.SnapshotSubAgentOutputs(groupScope)
		}
	}
	return interactive.RunPhaseOnDriver(ctx, in, host)
}

// Close tears the phase runtime down. It is idempotent: RunPhase defers it,
// and the orchestrator also calls it when a runner is abandoned because the
// phase session could not start.
func (r phaseRunner) Close() error {
	r.closeOnce.Do(func() {
		closeRuntimeAndLog(&r.runner.runtime)
	})
	return nil
}

type phaseRunnerFactory struct {
	sandboxStatus      string
	sandboxDetail      string
	hostGitEnv         []string
	cmd                *cobra.Command
	flags              *cliFlags
	rootDir            string
	identity           oneshot.RunIdentity
	events             evt.EventSink
	sessionDate        prompt.SessionDate
	currentEffective   func() config.EffectiveModelAssignments
	orchestrationLevel func() config.OrchestrationLevel
	// baseline is allocated once per oneshot execution and shared by every phase
	// runner the factory builds, so sequential phases of one run compare against
	// each other's outbound requests under the same oneshot cache identity.
	baseline *agent.CacheBaselineStore
	// steers is the launching session's steer queue; nil for a headless run.
	steers *agent.SteerQueue
}

// phaseRunnerFactoryParams has the factory's fields so construction and the
// factory share one field definition.
type phaseRunnerFactoryParams phaseRunnerFactory

func newPhaseRunnerFactory(p phaseRunnerFactoryParams) phaseRunnerFactory {
	return phaseRunnerFactory(p)
}

// phaseParams builds the runner parameters for a phase, including the phase
// orchestration prompt that carries the workflow contract.
func (f phaseRunnerFactory) phaseParams(phase oneshot.Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (phaseRunnerParams, error) {
	phasePrompt, err := oneshot.LoadPrompt(phase)
	if err != nil {
		return phaseRunnerParams{}, err
	}
	return phaseRunnerParams{
		SandboxWriteRoot:   f.identity.WorktreePath(f.rootDir),
		SandboxStatus:      f.sandboxStatus,
		SandboxDetail:      f.sandboxDetail,
		HostGitEnv:         append([]string(nil), f.hostGitEnv...),
		ProjectRoot:        f.rootDir,
		WorkDir:            f.identity.WorktreePath(f.rootDir),
		ModelAlias:         modelAlias,
		Approver:           approver,
		AdvisorCfg:         advisorCfg,
		MaxTurns:           0,
		RunMode:            "oneshot",
		StreamingPreferred: true,
		ProjectAgentsPath:  filepath.Join(f.identity.WorktreePath(f.rootDir), "AGENTS.md"),
		Events:             f.events,
		PromptCacheKey:     f.identity.ID,
		SessionID:          f.identity.ID,
		SessionDate:        f.sessionDate,
		PhasePrompt:        phasePrompt,
		WorkflowMode:       prompt.DelegatedChildWorkflowMode(),
		CurrentEffective:   f.currentEffective,
		OrchestrationLevel: f.orchestrationLevel,
		CacheBaseline:      f.baseline,
		Steers:             f.steers,
	}, nil
}

func (f phaseRunnerFactory) NewPhaseRunner(ctx context.Context, phase oneshot.Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (oneshot.PhaseRunner, error) {
	return f.NewPhaseRunnerWithContext(ctx, oneshot.PhaseRuntimeContext{}, phase, modelAlias, approver, advisorCfg)
}

func (f phaseRunnerFactory) NewPhaseRunnerWithContext(ctx context.Context, runtimeCtx oneshot.PhaseRuntimeContext, phase oneshot.Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (oneshot.PhaseRunner, error) {
	params, err := f.phaseParams(phase, modelAlias, approver, advisorCfg)
	if err != nil {
		return nil, err
	}
	params.SandboxWriteRoot = runtimeCtx.SandboxWriteScope.WorkTree
	params.SandboxScope = runtimeCtx.SandboxWriteScope
	params.SandboxStatus = runtimeCtx.SandboxStatus
	params.SandboxDetail = runtimeCtx.SandboxDetail
	params.HostGitEnv = append([]string(nil), runtimeCtx.HostGitEnv...)
	params.RecordWorktreeBranch = runtimeCtx.RecordWorktreeBranch
	return newPhaseRunner(ctx, f.cmd, f.flags, params)
}
