package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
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

var listOneshotRuns = oneshot.ListRuns

var resolveOneshotCloseout = oneshot.ResolveCloseout

type phaseRunner struct {
	runner cliRunner
	// steers is the launching session's steer queue, or nil when headless.
	steers *agent.SteerQueue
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
	Events             output.EventSink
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
// replace it to observe the flags a phase runtime is built from.
var buildPhaseRuntime = buildRuntimeWithRoots
var buildPhaseRuntimeWithOptions = buildRuntimeWithOptions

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
			return nil, fmt.Errorf("active oneshot sandbox requires an explicit write root")
		}
		if params.SandboxScope.WorkTree == "" || params.SandboxScope.GitDir == "" || params.SandboxScope.CommonDir == "" {
			return nil, fmt.Errorf("active oneshot sandbox requires complete Git write scope identities")
		}
		if params.SandboxScope.WorkTree != params.SandboxWriteRoot || params.WorkDir != params.SandboxWriteRoot {
			return nil, fmt.Errorf("oneshot sandbox write root must match scope worktree and runtime work directory")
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
	return phaseRunner{runner: runner, steers: params.Steers}, nil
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
	// closeRuntime runs after RunPhaseOnDriver has already shut the sub-agents
	// down and settled the driver, so its own shutdown is a no-op on failure.
	defer closeRuntime(&r.runner.runtime)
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

func runOneshotTask(cmd *cobra.Command, flags *cliFlags, task string) error {
	flags.modelRequirement = requireOneshotModels
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	defer closeRuntime(&rt)
	if err := oneshot.RequireSubAgents(rt.cfg); err != nil {
		return err
	}
	detail := rt.sandboxDetail

	identity, err := oneshot.NewRunIdentity(task)
	if err != nil {
		return err
	}

	sessionDate := prompt.NewSessionDate(time.Now())
	orch, err := newOneshotOrchestrator(oneshot.Dependencies{
		ProjectRoot:         rt.projectRoot,
		Identity:            identity,
		Task:                task,
		Config:              rt.cfg,
		SessionStore:        rt.sessionStore,
		SandboxStatus:       rt.sandboxStatus,
		SandboxDetail:       rt.sandboxDetail,
		SandboxActiveNotice: sandbox.ActiveStatusNotice(runtime.GOOS, rt.cfg.Permissions.Docker, rt.sandboxStatus),
		RunnerFactory: phaseRunnerFactory{
			sandboxStatus: rt.sandboxStatus,
			sandboxDetail: detail,
			cmd:           cmd,
			flags:         flags,
			rootDir:       rt.projectRoot,
			identity:      identity,
			sessionDate:   sessionDate,
			baseline:      agent.NewCacheBaselineStore(),
		},
		Events: rt.events,
	})
	if err != nil {
		return err
	}

	manifest, err := orch.Run(cmd.Context())
	if err != nil {
		return err
	}
	if manifest.ReportPath != "" {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "report: %s\n", manifest.ReportPath); err != nil {
			return err
		}
	}
	return oneshot.PrintManifest(cmd.OutOrStdout(), manifest)
}

func runOneshotResume(cmd *cobra.Command, flags *cliFlags, resumeID string) error {
	flags.modelRequirement = requireOneshotModels
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	defer closeRuntime(&rt)
	if err := oneshot.RequireSubAgents(rt.cfg); err != nil {
		return err
	}
	detail := rt.sandboxDetail

	store := oneshot.NewManifestStore(oneshot.RunIdentity{ID: strings.TrimSpace(resumeID)}.ManifestPath(rt.projectRoot))
	manifest, err := store.Read()
	if err != nil {
		return fmt.Errorf("load oneshot manifest: %w", err)
	}
	if strings.TrimSpace(manifest.RunID) == "" {
		return errors.New("load oneshot manifest: run id is required")
	}

	identity := oneshot.RunIdentity{ID: manifest.RunID, Slug: manifest.Slug}
	sessionDate := prompt.NewSessionDate(time.Now())
	orch, err := newOneshotOrchestrator(oneshot.Dependencies{
		ProjectRoot:         rt.projectRoot,
		Identity:            identity,
		Task:                manifest.Task,
		Config:              rt.cfg,
		ManifestStore:       store,
		SessionStore:        rt.sessionStore,
		SandboxStatus:       rt.sandboxStatus,
		SandboxDetail:       rt.sandboxDetail,
		SandboxActiveNotice: sandbox.ActiveStatusNotice(runtime.GOOS, rt.cfg.Permissions.Docker, rt.sandboxStatus),
		RunnerFactory: phaseRunnerFactory{
			sandboxStatus: rt.sandboxStatus,
			sandboxDetail: detail,
			cmd:           cmd,
			flags:         flags,
			rootDir:       rt.projectRoot,
			identity:      identity,
			sessionDate:   sessionDate,
			baseline:      agent.NewCacheBaselineStore(),
		},
		Events: rt.events,
	})
	if err != nil {
		return err
	}

	updated, err := orch.Resume(cmd.Context())
	if err != nil {
		return err
	}
	if updated.ReportPath != "" {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "report: %s\n", updated.ReportPath); err != nil {
			return err
		}
	}
	return oneshot.PrintManifest(cmd.OutOrStdout(), updated)
}

// runOneshotResolve records an explicit closeout resolution for a run whose
// outcome is unknown. Resolution only writes the manifest, so no phase runner
// wiring or model preflight is needed; the engine validates the resolution and
// takes the run lock.
func runOneshotResolve(cmd *cobra.Command, flags *cliFlags, runID, outcomeURL string, retry bool) error {
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	defer closeRuntime(&rt)

	store := oneshot.NewManifestStore(oneshot.RunIdentity{ID: strings.TrimSpace(runID)}.ManifestPath(rt.projectRoot))
	manifest, err := store.Read()
	if err != nil {
		return fmt.Errorf("load oneshot manifest: %w", err)
	}
	if strings.TrimSpace(manifest.RunID) == "" {
		return errors.New("load oneshot manifest: run id is required")
	}

	resolution := oneshot.Resolution{Kind: oneshot.ResolutionRecordURL, URL: outcomeURL}
	if retry {
		resolution = oneshot.Resolution{Kind: oneshot.ResolutionRetry}
	}
	updated, err := resolveOneshotCloseout(cmd.Context(), oneshot.Dependencies{
		ProjectRoot:   rt.projectRoot,
		Identity:      oneshot.RunIdentity{ID: manifest.RunID, Slug: manifest.Slug},
		Task:          manifest.Task,
		Config:        rt.cfg,
		ManifestStore: store,
	}, resolution)
	if err != nil {
		return fmt.Errorf("resolve oneshot closeout: %w", err)
	}

	line := fmt.Sprintf("closeout: %s", updated.CloseoutState)
	if updated.CloseoutURL != "" {
		line = fmt.Sprintf("%s %s", line, updated.CloseoutURL)
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
		return err
	}
	return oneshot.PrintManifest(cmd.OutOrStdout(), updated)
}

func runOneshotList(cmd *cobra.Command) error {
	projectRoot, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	runs, err := listOneshotRuns(projectRoot)
	if err != nil {
		return err
	}
	return oneshot.RenderRuns(cmd.OutOrStdout(), runs, formatRelativeTime)
}

type phaseRunnerFactory struct {
	sandboxStatus      string
	sandboxDetail      string
	hostGitEnv         []string
	cmd                *cobra.Command
	flags              *cliFlags
	rootDir            string
	identity           oneshot.RunIdentity
	events             output.EventSink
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
