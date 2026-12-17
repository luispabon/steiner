package main

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"runtime"
	"slices"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/history"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/tui"
	"github.com/luispabon/steiner/internal/usagestats"
)

// runtimeEngine holds the constructed runtime engine resources.
type runtimeEngine struct {
	registry          *tool.Registry
	envOptions        []func(*builtin.Env)
	delegationRuntime *interactive.DelegationRuntime
	providerFactory   func(provider.ResolvedModel, string) (provider.Provider, error)
	quotaService      *quota.Service
	claudeSubPool     *provider.ClaudeSubscriptionPool
	homeDir           string
	skillBundledFS    fs.FS
	skillNames        []string
	skillSources      map[string]string
	skillDescriptions map[string]string
	sandbox           *sandbox.Sandbox
	sandboxStatus     string
	sandboxDetail     string
}

// runtimeServers holds the optional MCP and LSP managers connected after the
// sandbox exists.
type runtimeServers struct {
	mcpManager *mcp.Manager
	mcpState   *mcpStateProducer
	lspManager *lsp.Manager
}

// runtimeAssembly carries the completed runtime pieces into the final
// cliRuntime literal.
type runtimeAssembly struct {
	cmd                *cobra.Command
	flags              *cliFlags
	options            runtimeOptions
	prepared           runtimePrepared
	runtime            cliRuntime
	engine             runtimeEngine
	servers            runtimeServers
	historyWriter      *history.Writer
	sessionStore       *session.Store
	sharedInput        *bufio.Reader
	approvalInput      *bufio.Reader
	usageRecorder      *usagestats.Recorder
	imageStore         *agent.ImageStore
	visionCapabilities *agent.VisionCapabilities
}

func buildRuntimeEngine(ctx context.Context, rt *cliRuntime, prepared *runtimePrepared, flags *cliFlags) (runtimeEngine, error) {
	cfg := prepared.cfg
	delegationRuntime := newDelegationRuntime(cfg)
	envOptions := runtimeToolEnvOptions(prepared.extraRoots, prepared.toolEnvOptions)
	workDir, registry := buildRuntimeRegistry(cfg, nil, prepared.workDir, delegationRuntime.Supervisor, envOptions)
	prepared.workDir = workDir
	quotaService := buildRuntimeQuotaService()
	claudeSubPool := newClaudeSubscriptionPool(provider.ClaudeSubscriptionPoolOptions{
		ToolOutputMaxBytes: cfg.Limits.ToolOutputMaxBytes,
		WorkDir:            workDir,
		QuotaObserver:      quotaService.Observe,
	})
	rt.claudeSubPool = claudeSubPool
	rt.quotaService = quotaService
	providerFactory := buildRuntimeProviderFactory(prepared.httpClient, rt.streamErrorLog, claudeSubPool, quotaService)
	homeDir, skillBundledFS, skillNames, skillSources, skillDescriptions, err := discoverRuntimeSkills(ctx, prepared.projectRoot)
	if err != nil {
		return runtimeEngine{}, err
	}
	flags.startupLog.step("Discovering skills", fmt.Sprintf("%d found", len(skillNames)))
	sb, status, detail, err := buildRuntimeSandbox(&prepared.cfg, prepared.projectRoot, workDir, homeDir, flags.startupLog, prepared.buildOptions)
	if err != nil {
		return runtimeEngine{}, err
	}
	// Own the sandbox before applying options so closeRuntime still cleans it
	// if applying them fails; Sandbox.Cleanup is idempotent on the extra call.
	rt.sandbox = sb
	status, detail, err = applySandboxBuildOptions(sb, status, detail, prepared.buildOptions)
	if err != nil {
		return runtimeEngine{}, err
	}
	flags.startupLog.step("Sandbox", status)
	wireSandboxTmpWarning(sb, rt.events)

	if !prepared.buildOptions.SandboxWarning {
		if flags.modelRequirement == requireOneshotModels {
			emitSandboxEnvWarning(prepared.cfg, status, rt.events)
		} else {
			emitSandboxWarning(prepared.cfg, status, detail, sandbox.ActiveStatusNotice(runtime.GOOS, prepared.cfg.Permissions.Docker, status), rt.events)
		}
	}
	emitProjectContextDeprecationWarning(prepared.cfg, rt.events)

	return runtimeEngine{
		registry:          registry,
		envOptions:        envOptions,
		delegationRuntime: delegationRuntime,
		providerFactory:   providerFactory,
		quotaService:      quotaService,
		claudeSubPool:     claudeSubPool,
		homeDir:           homeDir,
		skillBundledFS:    skillBundledFS,
		skillNames:        skillNames,
		skillSources:      skillSources,
		skillDescriptions: skillDescriptions,
		sandbox:           sb,
		sandboxStatus:     status,
		sandboxDetail:     detail,
	}, nil
}

func connectRuntimeServers(ctx context.Context, prepared *runtimePrepared, flags *cliFlags, rt *cliRuntime, sb *sandbox.Sandbox) (runtimeServers, error) {
	cfg := prepared.cfg
	var servers runtimeServers
	// Connect MCP servers after the sandbox exists (so server commands can be
	// wrapped) and before the registry is rebuilt (so MCP tools register).
	// Failures are reported and skipped; Connect never returns an error for a
	// server failure. Non-interactive commands block until every server
	// resolves; interactive (asyncMCP) returns immediately so the TUI paints
	// while servers connect and the session runner waits before the first turn.
	if cfg.MCP.Enabled && (flags.modelRequirement != requireOneshotModels || prepared.buildOptions.SandboxScope != nil) {
		mcpServerLogPath := mcp.ServerLogPath(runtimeLogFile(cfg, flags))
		mcpServerLogWriter, err := buildMCPServerLogWriter(mcpServerLogPath)
		if err != nil {
			return runtimeServers{}, err
		}
		rt.closeFn = joinClosers(rt.closeFn, mcpServerLogWriter.Close)

		mcpStderr := selectServerStderr(mcpServerLogPath, flags.asyncMCP, mcpServerLogWriter)
		mcpMgr, mcpState := connectRuntimeMCP(ctx, cfg, sb, flags.asyncMCP, rt.events, mcpStderr)
		rt.mcpManager = mcpMgr
		rt.mcpState = mcpState
		servers.mcpManager = mcpMgr
		servers.mcpState = mcpState
		flags.startupLog.step("Connecting MCP servers", mcpStartupDetail(cfg, flags.asyncMCP))
	}

	// Construct LSP manager when enabled. Unlike MCP, servers start lazily on
	// first tool call, so this never blocks startup.
	if cfg.LSP.Enabled {
		lspServerLogPath := lsp.ServerLogPath(runtimeLogFile(cfg, flags))
		lspServerLogWriter, err := buildLSPServerLogWriter(lspServerLogPath)
		if err != nil {
			return runtimeServers{}, err
		}
		rt.closeFn = joinClosers(rt.closeFn, lspServerLogWriter.Close)

		lspStderr := selectServerStderr(lspServerLogPath, flags.asyncMCP, lspServerLogWriter)
		lspMgr := connectRuntimeLSP(cfg, sb, prepared.workDir, rt.events, lspStderr)
		rt.lspManager = lspMgr
		servers.lspManager = lspMgr
		flags.startupLog.step("LSP servers", lspStartupDetail(cfg))
	}
	return servers, nil
}

func assembleCLIRuntime(a runtimeAssembly) cliRuntime {
	return cliRuntime{
		cfg:                          a.prepared.cfg,
		sandboxStatus:                a.engine.sandboxStatus,
		sandboxDetail:                a.engine.sandboxDetail,
		configWarnings:               config.ProjectContextWarnings(a.prepared.cfg),
		providerFactory:              a.engine.providerFactory,
		httpClient:                   a.prepared.httpClient,
		registry:                     a.engine.registry,
		toolNames:                    a.engine.registry.Names(),
		skillNames:                   a.engine.skillNames,
		skillSources:                 a.engine.skillSources,
		skillDescriptions:            a.engine.skillDescriptions,
		skillBundledFS:               a.engine.skillBundledFS,
		projectRoot:                  a.prepared.projectRoot,
		workDir:                      a.prepared.workDir,
		extraRoots:                   slices.Clone(a.prepared.extraRoots),
		toolEnvOptions:               slices.Clone(a.prepared.toolEnvOptions),
		threadID:                     a.options.ThreadID,
		resumeSessionID:              a.options.ResumeSessionID,
		skipRunSignals:               !a.options.HandleRunSignals,
		skipGlobalResume:             !a.options.NoteGlobalResume,
		homeDir:                      a.engine.homeDir,
		sandbox:                      a.engine.sandbox,
		mcpManager:                   a.servers.mcpManager,
		mcpState:                     a.servers.mcpState,
		lspManager:                   a.servers.lspManager,
		stdin:                        a.cmd.InOrStdin(),
		human:                        output.NewStream(a.cmd.OutOrStdout()),
		status:                       output.NewStream(a.cmd.ErrOrStderr()),
		events:                       a.runtime.events,
		sharedInput:                  a.sharedInput,
		approvalIn:                   a.approvalInput,
		closeFn:                      a.runtime.closeFn,
		historyWriter:                a.historyWriter,
		sessionStore:                 a.sessionStore,
		delegationLogger:             a.runtime.delegationLogger,
		streamErrorLog:               a.runtime.streamErrorLog,
		claudeSubPool:                a.engine.claudeSubPool,
		quotaService:                 a.engine.quotaService,
		diagnostics:                  a.runtime.diagnostics,
		delegationSessionStore:       a.engine.delegationRuntime.SessionStore,
		delegationCacheKeyStore:      a.engine.delegationRuntime.CacheKeyStore,
		delegationActiveController:   a.engine.delegationRuntime.ActiveController,
		delegationSupervisor:         a.engine.delegationRuntime.Supervisor,
		delegationAdvisorBudgetStore: a.engine.delegationRuntime.AdvisorBudgetStore,
		advisorState:                 advisor.NewSharedState(),
		compactionLogFile:            a.runtime.compactionLogFile,
		usageRecorder:                a.usageRecorder,
		imageStore:                   a.imageStore,
		visionCapabilities:           a.visionCapabilities,
		modelCatalog:                 a.prepared.modelCatalog,
		modelCatalogEndpoints:        a.prepared.modelCatalogEndpoints,
		modelPopularity:              a.prepared.modelPopularity,
		modelResolver:                a.prepared.modelResolver,
		modelEntriesUpdates:          make(chan []tui.ModelEntry, max(1, len(a.prepared.modelCatalogEndpoints))),
		startupModelSource:           selectionModelSource(a.prepared.cfg, a.flags),
	}
}
