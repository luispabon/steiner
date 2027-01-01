package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/usagestats"
)

type runtimeBuildOptions struct {
	SandboxScope     *sandbox.WriteScope
	SandboxWriteRoot string
	SandboxStatus    string
	SandboxDetail    string
	SandboxWarning   bool
	// ExtraRoots are additional host directories the session may write. Sandbox
	// construction validates and applies them; nil leaves the sandbox unchanged.
	ExtraRoots []string
	// ctx carries the run's cancellation into the Windows startup. A nil value
	// means no caller context, so buildRuntimeSandbox uses context.Background().
	ctx context.Context
}

// runtimeOptions configures the options-driven runtime constructor
// (buildRuntimeFromOptions). Legacy constructors fill today's defaults:
// HandleRunSignals, ConfigureGlobalLogger and NoteGlobalResume true, ConfigTrust
// nil (resolve trust through ensureProjectTrust), and no extra roots or hooks.
type runtimeOptions struct {
	ProjectRoot string
	WorkDir     string
	// ModelAlias overrides flags.model when non-empty.
	ModelAlias      string
	ExtraRoots      []string
	ExtraMCPServers map[string]config.MCPServerConfig
	// MCPNoticeWriter receives the name-only MCP collision notice when non-nil;
	// nil falls back to the command's stderr.
	MCPNoticeWriter io.Writer
	// ConfigTrust supplies the project trust decision directly when non-nil:
	// ensureProjectTrust is skipped and config.Load receives it as written.
	ConfigTrust           *config.ProjectTrust
	ToolEnvOptions        []func(*builtin.Env)
	Events                evt.EventSink
	HandleRunSignals      bool
	ConfigureGlobalLogger bool
	NoteGlobalResume      bool
	ThreadID              string
	ResumeSessionID       string
}

// applySandboxBuildOptions keeps the Linux decision path: a forwarded oneshot
// status replaces the computed status and an active runtime applies the scope
// after construction. The Windows startup already applied both before it
// returns, so it owns its decision on that host.
func applySandboxBuildOptions(sb *sandbox.Sandbox, status, detail string, options runtimeBuildOptions) (string, string, error) {
	if windowsSandboxHost() {
		return status, detail, nil
	}
	if options.SandboxStatus != "" {
		status = options.SandboxStatus
		detail = options.SandboxDetail
	}
	if status == "active" && options.SandboxScope != nil {
		if sb == nil {
			return "", "", errors.New("scope oneshot sandbox writes: active sandbox was not constructed")
		}
		if err := sb.ScopeWritesTo(*options.SandboxScope); err != nil {
			_ = sb.Cleanup()
			return "", "", fmt.Errorf("scope oneshot sandbox writes: %w", err)
		}
	}
	return status, detail, nil
}

func buildRuntimeWithRoots(ctx context.Context, cmd *cobra.Command, flags *cliFlags, projectRoot, workDir, modelAlias string) (cliRuntime, error) {
	return buildRuntimeWithOptions(ctx, cmd, flags, projectRoot, workDir, modelAlias, runtimeBuildOptions{})
}

func buildRuntimeWithOptions(ctx context.Context, cmd *cobra.Command, flags *cliFlags, projectRoot, workDir, modelAlias string, options runtimeBuildOptions) (cliRuntime, error) {
	return buildRuntimeWithOptionsAndLogger(ctx, cmd, flags, projectRoot, workDir, modelAlias, options, true)
}

// buildNestedRuntimeWithOptions is buildRuntimeWithOptions for a runtime built
// inside an owning process, such as an in-process oneshot phase. The owner
// keeps process logging, so the nested runtime neither opens a slog file nor
// replaces slog.Default.
func buildNestedRuntimeWithOptions(ctx context.Context, cmd *cobra.Command, flags *cliFlags, projectRoot, workDir, modelAlias string, options runtimeBuildOptions) (cliRuntime, error) {
	return buildRuntimeWithOptionsAndLogger(ctx, cmd, flags, projectRoot, workDir, modelAlias, options, false)
}

func buildRuntimeWithOptionsAndLogger(ctx context.Context, cmd *cobra.Command, flags *cliFlags, projectRoot, workDir, modelAlias string, options runtimeBuildOptions, configureGlobalLogger bool) (cliRuntime, error) {
	return buildRuntimeCore(ctx, cmd, flags, runtimeOptions{
		ProjectRoot:           projectRoot,
		WorkDir:               workDir,
		ModelAlias:            modelAlias,
		ExtraRoots:            options.ExtraRoots,
		HandleRunSignals:      true,
		ConfigureGlobalLogger: configureGlobalLogger,
		NoteGlobalResume:      true,
	}, options)
}

// mcpNoticeWriter picks where the name-only MCP collision notice goes: an
// injected MCPNoticeWriter when set, otherwise the command's stderr.
func (o runtimeOptions) mcpNoticeWriter(cmd *cobra.Command) io.Writer {
	if o.MCPNoticeWriter != nil {
		return o.MCPNoticeWriter
	}
	return cmd.ErrOrStderr()
}

// buildRuntimeFromOptions constructs a runtime from runtimeOptions. The
// opt-out bools are taken literally: false skips per-run signal handling, global
// logger configuration, or the process-wide resume note.
func buildRuntimeFromOptions(ctx context.Context, cmd *cobra.Command, flags *cliFlags, options runtimeOptions) (cliRuntime, error) {
	return buildRuntimeCore(ctx, cmd, flags, options, runtimeBuildOptions{})
}

func buildRuntimeCore(ctx context.Context, cmd *cobra.Command, flags *cliFlags, options runtimeOptions, buildOptions runtimeBuildOptions) (cliRuntime, error) {
	defer func() {
		flags.deferTrustWarnings = false
		flushDialogWarnings(flags)
	}()
	prepared, err := prepareRuntimeConfig(ctx, cmd, flags, options, buildOptions)
	if err != nil {
		return cliRuntime{}, err
	}
	var rt cliRuntime
	if err := attachRuntimeObservability(&rt, cmd, flags, prepared.cfg, options); err != nil {
		return cliRuntime{}, err
	}
	engine, err := buildRuntimeEngine(ctx, &rt, &prepared, flags)
	if err != nil {
		closeRuntimeAndLog(&rt)
		return cliRuntime{}, err
	}
	servers, err := connectRuntimeServers(ctx, &prepared, flags, &rt, engine.sandbox)
	if err != nil {
		closeRuntimeAndLog(&rt)
		return cliRuntime{}, err
	}

	// Rebuild registry with sandbox, MCP and LSP tools now that workDir and homeDir are known.
	if engine.sandbox != nil || servers.mcpManager != nil || servers.lspManager != nil {
		engine.registry = buildRuntimeRegistryWithSandbox(prepared.cfg, prepared.workDir, engine.sandbox, servers.mcpManager, servers.lspManager, engine.delegationRuntime.Supervisor, engine.envOptions)
	}
	historyWriter, sessionStore, err := buildRuntimeSessionStores(engine.homeDir)
	if err != nil {
		closeRuntimeAndLog(&rt)
		return cliRuntime{}, err
	}
	sharedInput, approvalInput, approvalClose := buildRuntimeInputs(cmd.InOrStdin())
	rt.closeFn = joinClosers(rt.closeFn, approvalClose)

	// Pricing shares the resolver's models.dev index, so no extra fetch runs.
	// ModelPrice never starts a load on the recording goroutine, so warm the
	// index in the background, then cancel and join an in-flight warm-up at
	// shutdown so it cannot touch the cache directory after teardown.
	warmCtx, stopWarm := context.WithCancel(ctx)
	warmDone := warmModelsDevIndex(prepared.modelResolver, warmCtx)
	rt.closeFn = joinClosers(rt.closeFn, func() error {
		stopWarm()
		<-warmDone
		return nil
	})
	usageRecorder := usagestats.New(nil)
	usageRecorder.SetPricer(usagestats.NewModelPricer(prepared.modelResolver.ModelPrice))
	imageStore := agent.NewImageStore(filepath.Join(prepared.workDir, ".steiner", "tmp", "images"))
	visionCapabilities := agent.NewVisionCapabilities(false)
	delegation.SeedConfiguredVision(prepared.cfg.Models.Definitions, visionCapabilities)
	delegation.SyncVisionRouteAvailability(prepared.cfg, imageStore, visionCapabilities)

	return assembleCLIRuntime(runtimeAssembly{
		cmd:                cmd,
		flags:              flags,
		options:            options,
		prepared:           prepared,
		runtime:            rt,
		engine:             engine,
		servers:            servers,
		historyWriter:      historyWriter,
		sessionStore:       sessionStore,
		sharedInput:        sharedInput,
		approvalInput:      approvalInput,
		usageRecorder:      usageRecorder,
		imageStore:         imageStore,
		visionCapabilities: visionCapabilities,
	}), nil
}

func attachRuntimeObservability(rt *cliRuntime, cmd *cobra.Command, flags *cliFlags, cfg config.Config, options runtimeOptions) error {
	events, closeFn, closeLog, err := buildRuntimeEventSink(cfg, cmd, flags, options.Events, options.ConfigureGlobalLogger)
	if err != nil {
		return err
	}
	// Flush now while the configured slog writer is open: a later build error
	// closes it through closeRuntimeAndLog, before the deferred flush would run.
	flushDialogWarnings(flags)
	rt.events = events
	rt.closeFn = closeFn
	rt.closeLog = newLogCloser(closeLog)
	sl := flags.startupLog
	sl.step("Logging", runtimeLogDetail(cfg, flags))
	if flags.trustResolved {
		slog.Info("project trust", "root", flags.projectRoot, "source", flags.trustSource)
	}
	diagnosticsWriter, err := buildRuntimeDiagnostics(cfg)
	if err != nil {
		closeRuntimeAndLog(rt)
		return err
	}
	rt.diagnostics = diagnosticsWriter
	delegationLogger, err := buildDelegationLogger(cfg, flags, diagnosticsWriter)
	if err != nil {
		closeRuntimeAndLog(rt)
		return err
	}
	rt.delegationLogger = delegationLogger
	streamErrorLog, err := buildStreamErrorLogger(cfg, flags, diagnosticsWriter)
	if err != nil {
		closeRuntimeAndLog(rt)
		return fmt.Errorf("build stream error logger: %w", err)
	}
	rt.streamErrorLog = streamErrorLog
	rt.compactionLogFile = runtimeCompactionLogFile(cfg, flags)
	return nil
}
