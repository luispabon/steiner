package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/internal/tui"
)

func buildInteractiveSession(rt cliRuntime) (*interactive.Session, error) {
	sessionCfg := rt.cfg

	sessDeps := interactive.Dependencies{
		BaseEvents:          rt.events,
		ThreadID:            rt.threadID,
		SkillNames:          rt.skillNames,
		Config:              sessionCfg,
		HomeDir:             rt.homeDir,
		WorkDir:             rt.workDir,
		SessionStore:        rt.sessionStore,
		SkillLoader:         skill.Loader{RootDirs: prompt.SkillRoots(rt.homeDir, rt.projectRoot), BundledFS: rt.skillBundledFS},
		CompactionLogPath:   rt.compactionLogFile,
		RecordModelSwitch:   modelPopularityRecorder(rt.modelPopularity),
		ResolveModel:        rt.resolveModel,
		MaxTokensPerEpisode: sessionCfg.Limits.MaxTokens,
		OnResume:            interactiveOnResume(rt.skipGlobalResume),
	}
	if rt.advisorState != nil {
		// Same instance runner.go hands to BuildDelegateRegistry, so a session
		// boundary clears the budget of the handlers the runner actually uses.
		sessDeps.ResetAdvisorUses = rt.advisorState.ResetUses
	}
	sessDeps.OnEffectiveAssignmentsChanged = func(effective config.EffectiveModelAssignments) {
		cfg := rt.cfg
		cfg.Models.Effective = effective
		delegation.SyncVisionRouteAvailability(cfg, rt.imageStore, rt.visionCapabilities)
	}
	// Cancellation, background tracking, group scopes, output snapshots and the
	// clear hook resolve through the session's live delegation epoch, which an
	// accepted clear replaces.
	binding := &interactiveDelegation{startup: delegationRuntimeOf(rt)}
	canceller := delegationCanceller{s: rt.delegationSupervisor}
	if binding.startup != nil {
		canceller.current = binding.supervisor
		sessDeps.Delegation = binding.startup
		sessDeps.NewDelegation = func() *interactive.DelegationRuntime { return newDelegationRuntime(rt.cfg) }
	}
	sessDeps.DelegateCanceller = canceller
	if rt.historyWriter != nil {
		sessDeps.HistoryWriter = rt.historyWriter
	}
	if rt.imageStore != nil {
		sessDeps.ImageStore = rt.imageStore
	}
	sessDeps.StartupModel, sessDeps.StartupModelSource = startupModelSelection(rt)
	sess, err := interactive.NewSession(sessDeps)
	if err != nil {
		return nil, err
	}
	binding.bind(sess)
	return sess, nil
}

// interactiveOnResume returns the session's resume hook. A runtime that opted
// out of the process-wide resume note gets a non-nil no-op so LoadSessionByID
// skips the default marker; otherwise nil keeps the default.
func interactiveOnResume(skipGlobalResume bool) func() {
	if !skipGlobalResume {
		return nil
	}
	return func() {}
}

func buildInteractiveRuntime(rt cliRuntime, sess *interactive.Session) cliRuntime {
	rt.events = sess.EventSink()
	// The runtime was built with the non-interactive sink, so re-point the
	// sandbox tmp warning at the live session sink.
	wireSandboxTmpWarning(rt.sandbox, rt.events)
	// The approver must be updated before the registry is built: the registry
	// copies ToolDef values (including their approval closures) by value, and
	// the interactive runner later snapshots the runtime by value too, so any
	// approver wiring done after this point is invisible downstream.
	if rt.mcpManager != nil {
		rt.mcpManager.UpdateApprover(sess.Approver(rt.events))
		rt.mcpManager.UpdatePlanMode(sess.Mode() == config.ExecutionModePlan)
	}
	// Keep the Manager's plan mode in sync with mid-session mode switches.
	sess.SetModeListener(func(m config.ExecutionMode) {
		if rt.mcpManager != nil {
			rt.mcpManager.UpdatePlanMode(m == config.ExecutionModePlan)
		}
	})
	// Cancellation, pending checks, worktree protection and shutdown resolve the
	// session's live epoch, so they follow an accepted clear.
	rt.delegationCurrent = func() *delegation.Supervisor {
		return delegationSupervisorOf(sess.CurrentDelegation())
	}
	registry := runtimeRegistryWithSinkAndMode(rt.cfg, rt.workDir, sess.DisplaySink(), true, sess.WorkflowHandoffResponder(sess.EventSink()), rt.sandbox, rt.mcpManager, rt.lspManager, appendEnvOptions(rt.registryEnvOptions(), withCurrentPendingSubAgents(rt.delegationCurrent))...)
	rt.registry = registry
	rt.toolNames = registry.Names()
	rt.mcpInit = &mcpInitOnce{}
	return rt
}

func resetSandboxTmp(events output.EventSink, sb *sandbox.Sandbox) {
	if sb == nil {
		return
	}
	if err := sb.ResetTmp(); err != nil && events != nil {
		emitCloseWarning(events, "sandbox tmp reset", err)
	}
}

func startModelCatalogRefresh(ctx context.Context, rt cliRuntime, sess *interactive.Session, updates chan<- []tui.ModelEntry) {
	if updates == nil {
		return
	}
	if rt.modelCatalog == nil || len(rt.modelCatalogEndpoints) == 0 {
		close(updates)
		return
	}
	go func() {
		defer close(updates)
		rt.modelCatalog.RefreshAll(ctx, rt.modelCatalogEndpoints, modelcatalog.RefreshOptions{
			Force: false,
			OnResult: func(alias string, err error) {
				if err != nil && rt.events != nil {
					rt.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
						Kind: "session_health", Severity: "warning",
						Notes: []string{fmt.Sprintf("model catalog refresh failed for %s: %v", alias, err)},
					}))
				}
				entries := modelEntriesFromChoices(rt.modelCatalog.Choices(modelcatalog.CatalogConfigCopy(&rt.cfg), sess.CurrentModelAlias()))
				select {
				case updates <- entries:
				case <-ctx.Done():
				}
			},
		})
		if rt.modelResolver != nil {
			rt.modelResolver.Invalidate()
		}
	}()
}

// primeQuota registers the configured quota accounts and loads the quota store.
// Load reads the store here, so store I/O stays out of the TUI's Update and
// View. quotaService may be nil.
func primeQuota(rt cliRuntime) {
	if rt.quotaService == nil {
		return
	}
	deps := provider.QuotaRegistryDeps{HTTPClient: rt.httpClient, ClaudePool: rt.claudeSubPool}
	for _, acct := range provider.BuildQuotaAccounts(rt.cfg.Providers, deps) {
		rt.quotaService.Register(acct)
	}
	rt.quotaService.Load()
}

func buildInteractiveApp(cmd *cobra.Command, flags *cliFlags, rt cliRuntime, sess *interactive.Session) (*tui.App, error) {
	primeQuota(rt)
	tuiCfg, err := tui.BuildAppConfig(buildInteractiveAppConfigParams(cmd, flags, rt, sess))
	if err != nil {
		return nil, err
	}
	return tui.NewApp(tuiCfg)
}

// buildInteractiveAppConfigParams projects the CLI runtime and session into the
// values and callbacks tui.BuildAppConfig needs to assemble the TUI config.
func buildInteractiveAppConfigParams(cmd *cobra.Command, flags *cliFlags, rt cliRuntime, sess *interactive.Session) tui.AppConfigParams {
	entries := []tui.ModelEntry(nil)
	updates := rt.modelEntriesUpdates
	if updates == nil {
		updates = make(chan []tui.ModelEntry, max(1, len(rt.modelCatalogEndpoints)))
	}
	if rt.modelCatalog != nil {
		entries = modelEntriesFromChoices(rt.modelCatalog.Choices(modelcatalog.CatalogConfigCopy(&rt.cfg), sess.CurrentModelAlias()))
	}
	params := tui.AppConfigParams{
		Config:               rt.cfg,
		ModelEntries:         entries,
		ModelEntriesUpdates:  updates,
		InitialMode:          string(sess.Mode()),
		OrchestrationLevel:   string(sess.OrchestrationLevel()),
		HomeDir:              rt.homeDir,
		WorkingDir:           rt.workDir,
		Version:              version,
		Channel:              channel,
		SkillNames:           rt.skillNames,
		SkillDescriptions:    rt.skillDescriptions,
		SkillSources:         rt.skillSources,
		Controller:           sess,
		SteerQueue:           sess.ActiveRunController().SteerQueue(),
		SandboxStatus:        rt.sandboxStatus,
		SandboxDetail:        rt.sandboxDetail,
		ConfigWarnings:       rt.configWarnings,
		WorktreeCleanup:      rt.worktreeCleanup,
		Recorder:             rt.usageRecorder,
		ImageStore:           rt.imageStore,
		VisionCapabilities:   rt.visionCapabilities,
		OneshotRunnerFactory: newOneshotRunnerFactoryBuilder(cmd, flags, rt.projectRoot, sess.EventSink(), sess.CurrentEffective, sess.OrchestrationLevel, sess.ActiveRunController().SteerQueue()),
		SessionResetCleanup:  func() { resetSandboxTmp(rt.events, rt.sandbox) },
		ResolveModel:         rt.resolveModel,
		PollLSPStates:        func() []tui.LSPServerStatus { return lspTUIStates(rt.cfg, rt.lspManager) },
	}
	params.MCPEnabled, params.MCPServers, params.MCPToolOrigins = mcpTUIState(rt.cfg, rt.mcpManager, rt.registry)
	if rt.sessionStore != nil {
		params.SessionStore = rt.sessionStore
	}
	if rt.diagnostics.Enabled(diagnostics.KindTUI) {
		params.FrameStats = rt.diagnostics
	}
	if rt.diagnostics != nil {
		params.Diagnostics = rt.diagnostics
	}
	params.Quota = rt.quotaService
	params.FetchReleaseNotesFunc, params.AutoReleaseNotes = releaseNotesTUIConfig(version, channel, flags.resume != "", time.Now())
	return params
}

// newOneshotRunnerFactoryBuilder returns a builder that binds a oneshot phase
// runner factory to a specific run identity. The interactive TUI mints a fresh
// identity per launch or resume, so the factory must be constructed per run.
func newOneshotRunnerFactoryBuilder(cmd *cobra.Command, flags *cliFlags, projectRoot string, events output.EventSink, currentEffective func() config.EffectiveModelAssignments, orchestrationLevel func() config.OrchestrationLevel, steers *agent.SteerQueue) tui.OneshotRunnerFactoryBuilder {
	return func(identity oneshot.RunIdentity) oneshot.PhaseRunnerFactory {
		return newPhaseRunnerFactory(phaseRunnerFactoryParams{
			cmd:                cmd,
			flags:              flags,
			rootDir:            projectRoot,
			identity:           identity,
			events:             events,
			sessionDate:        prompt.NewSessionDate(time.Now()),
			currentEffective:   currentEffective,
			orchestrationLevel: orchestrationLevel,
			baseline:           agent.NewCacheBaselineStore(),
			steers:             steers,
		})
	}
}

func wireInteractiveRunner(rt cliRuntime, sess *interactive.Session) cliRunner {
	// The archive resolves the session ID on every call, so a fork or resume
	// that changes the session is reflected in later compactions.
	runner := cliRunner{
		runtime:                  rt,
		runMode:                  "interactive",
		hostGitEnv:               os.Environ(),
		disableHostGitHooks:      true,
		streamingPreferred:       true,
		currentAlias:             sess.CurrentModelAlias,
		currentEffective:         sess.CurrentEffective,
		currentReasoningOverride: sess.CurrentReasoningOverride,
		promptCacheKeyFn:         sess.PromptCacheKey,
		sessionIDFn:              sess.SessionID,
		sessionDateFn:            sess.SessionDate,
		modeGetterFunc:           sess.Mode,
		orchestrationLevelFn:     sess.OrchestrationLevel,
		staticContext:            &prompt.StaticContextCache{},
		cacheBaseline:            agent.NewCacheBaselineStore(),
		compactionTargets:        delegation.NewCompactionFallbackTargets(),
		historyArchive:           newHistoryArchive(rt.sessionStore, sess.SessionID),
		recallArchive:            newRecallArchive(rt.sessionStore, sess.SessionID),
	}
	runner.approver = sess.Approver(rt.events)
	if rt.mcpState != nil {
		rt.mcpState.setListener(func() { emitMCPStateSnapshot(rt, sess.EventSink()) })
		rt.mcpState.setPreListener(func() { emitMCPServerStatesSnapshot(rt, sess.EventSink()) })
	}
	sess.SetRunner(sessionRunner{runner: runner, mcpInit: rt.mcpInit})
	return runner
}
func resumeInteractiveSession(ctx context.Context, sess *interactive.Session, resumeID string, rt *cliRuntime) error {
	if resumeID == "" {
		return nil
	}
	if err := sess.LoadSessionByID(ctx, resumeID); err != nil {
		closeRuntime(rt)
		return err
	}
	return nil
}
