package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/history"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/tui"
	"github.com/luispabon/steiner/internal/usagestats"
	"github.com/luispabon/steiner/skills"
)

func runtimeConfigOverrides(flags *cliFlags, modelAlias string) config.CLIOverrides {
	overrides := config.CLIOverrides{
		ConfigPath: flags.configPath,
		Model:      modelAlias,
		Profile:    flags.profile,
		Verbose:    flags.verbose,
		Unsafe:     flags.unsafe,
	}
	if modelAlias == "" {
		overrides.Model = flags.model
	}
	return overrides
}

func loadRuntimeConfig(cmd *cobra.Command, flags *cliFlags, modelAlias string) (config.Config, error) {
	return loadCLIConfig(cmd, flags, runtimeConfigOverrides(flags, modelAlias))
}

// preflightRuntimeModels checks that cfg can satisfy requirement. It runs
// before the runtime's long-lived resources (providers, servers, sandbox,
// event writers) are created.
func preflightRuntimeModels(cfg config.Config, requirement runtimeRequirement) error {
	switch requirement {
	case requireOrchestratorModel:
		return config.RequireModelReference(cfg, orchestratorModelRef(cfg))
	case requireOneshotModels:
		return oneshot.RequireModels(cfg)
	default:
		return nil
	}
}

// orchestratorModelRef returns the model reference an orchestrator run uses:
// the active orchestrator model, falling back to the profile default.
func orchestratorModelRef(cfg config.Config) string {
	return config.SelectedModelRef(cfg.Models.Effective)
}

// pruneRuntimeArtifacts applies shared fetch/bash artifact retention to the
// project root and the (possibly worktree) work directory.
func pruneRuntimeArtifacts(projectRoot, workDir string) (int, error) {
	return builtin.PruneToolArtifacts([]string{projectRoot, workDir})
}

// selectionModelSource records where cfg.Selection.ModelOverride came from:
// --model ("flag"), STEINER_MODEL ("env"), or nowhere (empty, meaning a
// profile default). It lets a resumed session name the ignored choice.
func selectionModelSource(cfg config.Config, flags *cliFlags) string {
	override := strings.TrimSpace(cfg.Selection.ModelOverride)
	if override == "" {
		return ""
	}
	if flags != nil && strings.TrimSpace(flags.model) == override {
		return interactive.ModelSourceFlag
	}
	if strings.TrimSpace(os.Getenv("STEINER_MODEL")) == override {
		return interactive.ModelSourceEnv
	}
	return ""
}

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
	Events                output.EventSink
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
			return "", "", fmt.Errorf("scope oneshot sandbox writes: active sandbox was not constructed")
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
	return buildRuntimeCore(ctx, cmd, flags, runtimeOptions{
		ProjectRoot:           projectRoot,
		WorkDir:               workDir,
		ModelAlias:            modelAlias,
		ExtraRoots:            options.ExtraRoots,
		HandleRunSignals:      true,
		ConfigureGlobalLogger: true,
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

func resolveRuntimeRoots(projectRoot, workDir string) (string, string, error) {
	if projectRoot == "" && workDir != "" {
		projectRoot = workDir
	}
	if projectRoot == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", "", fmt.Errorf("get working directory: %w", err)
		}
		projectRoot = cwd
	}
	if workDir == "" {
		workDir = projectRoot
	}
	return projectRoot, workDir, nil
}

// runtimeLogDetail reports the configured runtime log file, or "disabled"
// when logging writes nowhere.
func runtimeLogDetail(cfg config.Config, flags *cliFlags) string {
	logDetail := runtimeLogFile(cfg, flags)
	if strings.TrimSpace(logDetail) == "" {
		return "disabled"
	}
	return logDetail
}

func buildRuntimeCore(ctx context.Context, cmd *cobra.Command, flags *cliFlags, options runtimeOptions, buildOptions runtimeBuildOptions) (cliRuntime, error) {
	buildOptions.ctx = ctx
	projectRoot, workDir, err := resolveRuntimeRoots(options.ProjectRoot, options.WorkDir)
	if err != nil {
		return cliRuntime{}, err
	}
	extraRoots := slices.Clone(options.ExtraRoots)
	toolEnvOptions := slices.Clone(options.ToolEnvOptions)
	buildOptions.ExtraRoots = slices.Clone(extraRoots)
	sl := flags.startupLog
	if err := session.EnsureSteinerProjectDir(projectRoot); err != nil {
		return cliRuntime{}, err
	}
	// Best-effort: a failed prune must not block startup, and there is no
	// event sink yet at this point in composition to report it through.
	_, _ = pruneRuntimeArtifacts(projectRoot, workDir)
	sl.step("Preparing project directory", projectRoot)
	// Trust-flow dialog warnings wait for the runtime logger; an early error
	// return still flushes them through the deferred call.
	flags.deferTrustWarnings = true
	defer func() {
		flags.deferTrustWarnings = false
		flushDialogWarnings(flags)
	}()
	cfg, err := loadCLIConfigWithTrustOverride(cmd, flags, runtimeConfigOverrides(flags, options.ModelAlias), options.ConfigTrust, projectRoot)
	if err != nil {
		return cliRuntime{}, err
	}
	cfg = mergeRuntimeMCPServers(cfg, options.ExtraMCPServers, options.mcpNoticeWriter(cmd))
	sl.step("Loading configuration", trustSourceDetail(flags))
	if err := preflightRuntimeModels(cfg, flags.modelRequirement); err != nil {
		return cliRuntime{}, err
	}
	sl.step("Checking model configuration", orchestratorModelRef(cfg))
	httpClient := runtimeHTTPClient()
	modelCatalog, modelCatalogEndpoints, modelPopularity := modelcatalog.NewRuntimeService(&cfg, httpClient)
	modelResolver := provider.NewResolver(provider.ResolverOptions{
		HTTPClient: httpClient,
		Catalog:    newCatalogMetadataAdapter(modelCatalog, &cfg),
	})
	var rt cliRuntime
	events, closeFn, err := buildRuntimeEventSink(cfg, cmd, flags, options.Events, options.ConfigureGlobalLogger)
	if err != nil {
		return cliRuntime{}, err
	}
	// Flush now while the configured slog writer is open: a later build error
	// closes it through closeRuntime, before the deferred flush would run.
	flushDialogWarnings(flags)
	rt.events = events
	rt.closeFn = closeFn
	sl.step("Logging", runtimeLogDetail(cfg, flags))
	if flags.trustResolved {
		slog.Info("project trust", "root", flags.projectRoot, "source", flags.trustSource)
	}
	diagnosticsWriter, err := buildRuntimeDiagnostics(cfg)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, err
	}
	rt.diagnostics = diagnosticsWriter
	delegationLogger, err := buildDelegationLogger(cfg, flags, diagnosticsWriter)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, err
	}
	rt.delegationLogger = delegationLogger
	streamErrorLog, err := buildStreamErrorLogger(cfg, flags, diagnosticsWriter)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, fmt.Errorf("build stream error logger: %w", err)
	}
	rt.streamErrorLog = streamErrorLog
	compactionLogFile := runtimeCompactionLogFile(cfg, flags)
	delegationRuntime := newDelegationRuntime(cfg)
	envOptions := runtimeToolEnvOptions(extraRoots, toolEnvOptions)
	workDir, registry := buildRuntimeRegistry(cfg, nil, workDir, delegationRuntime.Supervisor, envOptions)
	quotaService := buildRuntimeQuotaService()
	claudeSubPool := newClaudeSubscriptionPool(provider.ClaudeSubscriptionPoolOptions{
		ToolOutputMaxBytes: cfg.Limits.ToolOutputMaxBytes,
		WorkDir:            workDir,
		QuotaObserver:      quotaService.Observe,
	})
	rt.claudeSubPool = claudeSubPool
	rt.quotaService = quotaService
	providerFactory := buildRuntimeProviderFactory(httpClient, streamErrorLog, claudeSubPool, quotaService)
	homeDir, skillBundledFS, skillNames, skillSources, skillDescriptions, err := discoverRuntimeSkills(ctx, projectRoot)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, err
	}
	sl.step("Discovering skills", fmt.Sprintf("%d found", len(skillNames)))
	sb, status, detail, err := buildRuntimeSandbox(&cfg, projectRoot, workDir, homeDir, sl, buildOptions)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, err
	}
	status, detail, err = applySandboxBuildOptions(sb, status, detail, buildOptions)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, err
	}
	rt.sandbox = sb
	sl.step("Sandbox", status)
	wireSandboxTmpWarning(sb, events)

	if !buildOptions.SandboxWarning {
		if flags.modelRequirement == requireOneshotModels {
			emitSandboxEnvWarning(cfg, status, events)
		} else {
			emitSandboxWarning(cfg, status, detail, sandbox.ActiveStatusNotice(runtime.GOOS, cfg.Permissions.Docker, status), events)
		}
	}
	emitProjectContextDeprecationWarning(cfg, events)

	// Connect MCP servers after the sandbox exists (so server commands can be
	// wrapped) and before the registry is rebuilt (so MCP tools register).
	// Failures are reported and skipped; Connect never returns an error for a
	// server failure. Non-interactive commands block until every server
	// resolves; interactive (asyncMCP) returns immediately so the TUI paints
	// while servers connect and the session runner waits before the first turn.
	var mcpMgr *mcp.Manager
	var mcpState *mcpStateProducer
	if cfg.MCP.Enabled && (flags.modelRequirement != requireOneshotModels || buildOptions.SandboxScope != nil) {
		mcpServerLogPath := mcp.ServerLogPath(runtimeLogFile(cfg, flags))
		mcpServerLogWriter, err := buildMCPServerLogWriter(mcpServerLogPath)
		if err != nil {
			closeRuntime(&rt)
			return cliRuntime{}, err
		}
		closeFn = joinClosers(closeFn, mcpServerLogWriter.Close)
		rt.closeFn = closeFn

		mcpStderr := selectServerStderr(mcpServerLogPath, flags.asyncMCP, mcpServerLogWriter)
		mcpMgr, mcpState = connectRuntimeMCP(ctx, cfg, sb, flags.asyncMCP, events, mcpStderr)
		rt.mcpManager = mcpMgr
		sl.step("Connecting MCP servers", mcpStartupDetail(cfg, flags.asyncMCP))
	}

	// Construct LSP manager when enabled. Unlike MCP, servers start lazily on
	// first tool call, so this never blocks startup.
	var lspMgr *lsp.Manager
	if cfg.LSP.Enabled {
		lspServerLogPath := lsp.ServerLogPath(runtimeLogFile(cfg, flags))
		lspServerLogWriter, err := buildLSPServerLogWriter(lspServerLogPath)
		if err != nil {
			closeRuntime(&rt)
			return cliRuntime{}, err
		}
		closeFn = joinClosers(closeFn, lspServerLogWriter.Close)
		rt.closeFn = closeFn

		lspStderr := selectServerStderr(lspServerLogPath, flags.asyncMCP, lspServerLogWriter)
		lspMgr = connectRuntimeLSP(cfg, sb, workDir, events, lspStderr)
		rt.lspManager = lspMgr
		sl.step("LSP servers", lspStartupDetail(cfg))
	}

	// Rebuild registry with sandbox, MCP and LSP tools now that workDir and homeDir are known.
	if sb != nil || mcpMgr != nil || lspMgr != nil {
		registry = buildRuntimeRegistryWithSandbox(cfg, workDir, sb, mcpMgr, lspMgr, delegationRuntime.Supervisor, envOptions)
	}
	historyWriter, sessionStore, err := buildRuntimeSessionStores(homeDir)
	if err != nil {
		closeRuntime(&rt)
		return cliRuntime{}, err
	}
	sharedInput, approvalInput, approvalClose := buildRuntimeInputs(cmd.InOrStdin())
	closeFn = joinClosers(closeFn, approvalClose)
	rt.closeFn = closeFn

	// Pricing shares the resolver's models.dev index, so no extra fetch runs.
	// ModelPrice never starts a load on the recording goroutine, so warm the
	// index in the background, then cancel and join an in-flight warm-up at
	// shutdown so it cannot touch the cache directory after teardown.
	warmCtx, stopWarm := context.WithCancel(ctx)
	warmDone := warmModelsDevIndex(modelResolver, warmCtx)
	closeFn = joinClosers(closeFn, func() error {
		stopWarm()
		<-warmDone
		return nil
	})
	rt.closeFn = closeFn
	usageRecorder := usagestats.New(nil)
	usageRecorder.SetPricer(usagestats.NewModelPricer(modelResolver.ModelPrice))
	imageStore := agent.NewImageStore(filepath.Join(workDir, ".steiner", "tmp", "images"))
	visionCapabilities := agent.NewVisionCapabilities(false)
	delegation.SeedConfiguredVision(cfg.Models.Definitions, visionCapabilities)
	delegation.SyncVisionRouteAvailability(cfg, imageStore, visionCapabilities)

	return cliRuntime{
		cfg:                          cfg,
		sandboxStatus:                status,
		sandboxDetail:                detail,
		configWarnings:               config.ProjectContextWarnings(cfg),
		providerFactory:              providerFactory,
		httpClient:                   httpClient,
		registry:                     registry,
		toolNames:                    registry.Names(),
		skillNames:                   skillNames,
		skillSources:                 skillSources,
		skillDescriptions:            skillDescriptions,
		skillBundledFS:               skillBundledFS,
		projectRoot:                  projectRoot,
		workDir:                      workDir,
		extraRoots:                   slices.Clone(extraRoots),
		toolEnvOptions:               slices.Clone(toolEnvOptions),
		threadID:                     options.ThreadID,
		resumeSessionID:              options.ResumeSessionID,
		skipRunSignals:               !options.HandleRunSignals,
		skipGlobalResume:             !options.NoteGlobalResume,
		homeDir:                      homeDir,
		sandbox:                      sb,
		mcpManager:                   mcpMgr,
		mcpState:                     mcpState,
		lspManager:                   lspMgr,
		stdin:                        cmd.InOrStdin(),
		human:                        output.NewStream(cmd.OutOrStdout()),
		status:                       output.NewStream(cmd.ErrOrStderr()),
		events:                       events,
		sharedInput:                  sharedInput,
		approvalIn:                   approvalInput,
		closeFn:                      closeFn,
		historyWriter:                historyWriter,
		sessionStore:                 sessionStore,
		delegationLogger:             delegationLogger,
		streamErrorLog:               streamErrorLog,
		claudeSubPool:                claudeSubPool,
		quotaService:                 quotaService,
		diagnostics:                  diagnosticsWriter,
		delegationSessionStore:       delegationRuntime.SessionStore,
		delegationCacheKeyStore:      delegationRuntime.CacheKeyStore,
		delegationActiveController:   delegationRuntime.ActiveController,
		delegationSupervisor:         delegationRuntime.Supervisor,
		delegationAdvisorBudgetStore: delegationRuntime.AdvisorBudgetStore,
		advisorState:                 advisor.NewSharedState(),
		compactionLogFile:            compactionLogFile,
		usageRecorder:                usageRecorder,
		imageStore:                   imageStore,
		visionCapabilities:           visionCapabilities,
		modelCatalog:                 modelCatalog,
		modelCatalogEndpoints:        modelCatalogEndpoints,
		modelPopularity:              modelPopularity,
		modelResolver:                modelResolver,
		modelEntriesUpdates:          make(chan []tui.ModelEntry, max(1, len(modelCatalogEndpoints))),
		startupModelSource:           selectionModelSource(cfg, flags),
	}, nil
}

// newClaudeSubscriptionPool builds the claude_subscription pool. Tests replace
// it to inspect the options passed to the pool.
var newClaudeSubscriptionPool = provider.NewClaudeSubscriptionPool

// warmModelsDevIndex starts the background models.dev load that primes the
// usage pricer's index and returns the signal that closes once the load has
// finished. Runtime-building tests replace it so constructing a runtime never
// reaches the network.
var warmModelsDevIndex = func(resolver *provider.Resolver, ctx context.Context) <-chan struct{} {
	return resolver.WarmModelsDev(ctx)
}

// buildRuntimeQuotaService returns the process quota service. Snapshots persist
// to the default store path. When that path cannot be resolved, the failure is
// logged and the service keeps snapshots in memory only.
func buildRuntimeQuotaService() *quota.Service {
	opts := quota.ServiceOptions{
		Logf: func(format string, args ...any) {
			slog.Warn(fmt.Sprintf(format, args...))
		},
	}
	path, err := quota.DefaultStorePath()
	if err != nil {
		slog.Warn("quota history not persisted", "error", err)
	} else {
		opts.Store = quota.NewStore(path)
	}
	return quota.NewService(opts)
}

// runtimeHTTPClient returns the process-wide HTTP client shared by providers,
// sub-agents, the advisor, model catalog and metadata lookups, resolver probes
// and quota fetchers.
//
// There is no client-level timeout: without a provider timeout, streams can run
// indefinitely. ResponseHeaderTimeout is a 30s safety net for the header phase
// so a stuck server cannot hang the initial read. Providers that set
// config.timeout get Client.Timeout applied in NewOpenAICompat, which reuses one
// transport derived from this base per process: cloned once with
// ResponseHeaderTimeout cleared, so every provider shares this connection pool
// while the user-supplied timeout bounds the whole request (headers + body +
// streaming response).
//
// Connections are pooled per host with no cap on concurrent connections per
// host, so HTTP/1.1-only upstreams serve parallel sub-agent and quota requests
// instead of queueing them behind one streaming response. MaxIdleConns is a
// global budget so switching hosts keeps idle connections warm.
// ProxyFromEnvironment honours HTTP_PROXY/HTTPS_PROXY/NO_PROXY, and the dial and
// handshake timeouts bound stalled connections.
//
// ForceAttemptHTTP2 must stay true: a non-zero DialContext disables HTTP/2
// otherwise. Clone() does not copy the TLSNextProto map that the original's
// lazy setup creates, so a clone with ForceAttemptHTTP2=false would
// conservatively disable HTTP/2 while TLS still advertises "h2". The result is
// "net/http: HTTP/1.x transport connection broken: malformed HTTP response"
// when the upstream negotiates h2.
func runtimeHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 0,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
	}
}

func buildRuntimeRegistry(cfg config.Config, sb *sandbox.Sandbox, workDir string, sup *delegation.Supervisor, envOptions []func(*builtin.Env)) (string, *tool.Registry) {
	registry := runtimeRegistryWithSinkAndMode(cfg, workDir, nil, false, nil, sb, nil, nil, appendEnvOptions(envOptions, withPendingSubAgents(sup))...)
	return workDir, registry
}

// buildRuntimeRegistryWithSandbox rebuilds the registry for a known workDir with a sandbox, MCP and LSP tools.
func buildRuntimeRegistryWithSandbox(cfg config.Config, workDir string, sb *sandbox.Sandbox, mcpMgr *mcp.Manager, lspMgr *lsp.Manager, sup *delegation.Supervisor, envOptions []func(*builtin.Env)) *tool.Registry {
	registry := runtimeRegistryWithSinkAndMode(cfg, workDir, nil, false, nil, sb, mcpMgr, lspMgr, appendEnvOptions(envOptions, withPendingSubAgents(sup))...)
	return registry
}

func discoverRuntimeSkills(ctx context.Context, projectRoot string) (string, fs.FS, []string, map[string]string, map[string]string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = ""
	}
	roots := prompt.SkillRoots(homeDir, projectRoot)
	loadedSkills, err := skill.Loader{RootDirs: roots, BundledFS: skills.FS}.Discover(ctx)
	if err != nil {
		return "", nil, nil, nil, nil, err
	}
	skillNames := make([]string, 0, len(loadedSkills))
	skillSources := make(map[string]string, len(loadedSkills))
	skillDescriptions := make(map[string]string, len(loadedSkills))
	for _, loaded := range loadedSkills {
		skillNames = append(skillNames, loaded.Name)
		skillSources[loaded.Name] = loaded.Source
		skillDescriptions[loaded.Name] = loaded.Summary
	}
	return homeDir, skills.FS, skillNames, skillSources, skillDescriptions, nil
}

func buildRuntimeSessionStores(homeDir string) (*history.Writer, *session.Store, error) {
	historyWriter, err := history.NewWriter(filepath.Join(homeDir, ".config", "steiner", "history.log"))
	if err != nil {
		return nil, nil, err
	}
	sessionStore, err := session.NewStore(session.DefaultStorePath(homeDir))
	if err != nil {
		return nil, nil, err
	}
	return historyWriter, sessionStore, nil
}

func buildRuntimeInputs(stdin io.Reader) (*bufio.Reader, *bufio.Reader, func() error) {
	sharedInput := bufio.NewReader(stdin)
	approvalInput, approvalClose := openApprovalInput(stdin)
	return sharedInput, approvalInput, approvalClose
}
