package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool/builtin"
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

// runtimeStatePruneTimeout bounds the background startup cleanup of stale
// worktree leftovers and old completed oneshot state so it cannot outlive a
// short run. The goroutine is not awaited.
const runtimeStatePruneTimeout = 10 * time.Second

// runRuntimeStatePrune is the startup cleanup SweepStaleWorktreeDirs and
// PruneCompletedRuns perform. Tests replace it to observe which runtimes start
// it without racing a goroutine against the real filesystem.
var runRuntimeStatePrune = pruneRuntimeState

// pruneRuntimeState sweeps stale delegation worktree leftovers and removes old
// completed oneshot run state. Errors are logged, never returned: startup must
// not fail on cleanup.
func pruneRuntimeState(ctx context.Context, projectRoot string) {
	now := time.Now()
	sweep, err := delegation.SweepStaleWorktreeDirs(ctx, projectRoot, now)
	if err != nil {
		slog.Warn("sweep stale worktree directories failed", "project_root", projectRoot, "error", err)
	} else if sweep.RemovedDirs > 0 || sweep.RemovedLocks > 0 {
		slog.Info("swept stale worktree directories", "project_root", projectRoot,
			"removed_dirs", sweep.RemovedDirs, "removed_locks", sweep.RemovedLocks, "skipped", sweep.Skipped)
	}
	removed, err := oneshot.PruneCompletedRuns(ctx, projectRoot, now)
	if err != nil {
		slog.Warn("prune completed oneshot runs failed", "project_root", projectRoot, "error", err)
	} else if removed > 0 {
		slog.Info("pruned completed oneshot runs", "project_root", projectRoot, "removed", removed)
	}
}

// startRuntimeStatePrune starts pruneRuntimeState in the background for runtime
// builds that require a model and are not exec: the interactive TUI, oneshot
// CLI runs, and oneshot phase runtimes. Exec runs, inspection commands, and
// ACP session hosts (requireNoModel) never prune. The context is bounded by
// runtimeStatePruneTimeout and is cancelled early when the build context is;
// TUI builds pass a context that is never cancelled, and the goroutine is not
// awaited.
func startRuntimeStatePrune(ctx context.Context, projectRoot string, flags *cliFlags) {
	if !prunesRuntimeState(flags) {
		return
	}
	pruneCtx, cancel := context.WithTimeout(ctx, runtimeStatePruneTimeout)
	go func() {
		defer cancel()
		runRuntimeStatePrune(pruneCtx, projectRoot)
	}()
}

// prunesRuntimeState reports whether the runtime's mode owns worktrees or
// oneshot state. Exec runs and the read-only inspection commands require no
// model and never prune.
func prunesRuntimeState(flags *cliFlags) bool {
	if flags.exec {
		return false
	}
	return flags.modelRequirement != requireNoModel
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

// runtimePrepared holds the paths, configuration, HTTP client and model
// catalog state prepared before any runtime resource is opened.
type runtimePrepared struct {
	cfg                   config.Config
	projectRoot           string
	workDir               string
	extraRoots            []string
	toolEnvOptions        []func(*builtin.Env)
	buildOptions          runtimeBuildOptions
	httpClient            *http.Client
	modelCatalog          *modelcatalog.Service
	modelCatalogEndpoints []modelcatalog.Endpoint
	modelPopularity       *modelcatalog.Store
	modelResolver         *provider.Resolver
}

func prepareRuntimeConfig(ctx context.Context, cmd *cobra.Command, flags *cliFlags, options runtimeOptions, buildOptions runtimeBuildOptions) (runtimePrepared, error) {
	buildOptions.ctx = ctx
	projectRoot, workDir, err := resolveRuntimeRoots(options.ProjectRoot, options.WorkDir)
	if err != nil {
		return runtimePrepared{}, err
	}
	extraRoots := slices.Clone(options.ExtraRoots)
	toolEnvOptions := slices.Clone(options.ToolEnvOptions)
	buildOptions.ExtraRoots = slices.Clone(extraRoots)
	sl := flags.startupLog
	if err := session.EnsureSteinerProjectDir(projectRoot); err != nil {
		return runtimePrepared{}, err
	}
	// Best-effort: a failed prune must not block startup, and there is no
	// event sink yet at this point in composition to report it through.
	_, _ = pruneRuntimeArtifacts(projectRoot, workDir)
	startRuntimeStatePrune(ctx, projectRoot, flags)
	sl.step("Preparing project directory", projectRoot)
	// Trust-flow dialog warnings wait for the runtime logger; an early error
	// return still flushes them through buildRuntimeCore's deferred call.
	flags.deferTrustWarnings = true
	cfg, err := loadCLIConfigWithTrustOverride(cmd, flags, runtimeConfigOverrides(flags, options.ModelAlias), options.ConfigTrust, projectRoot)
	if err != nil {
		return runtimePrepared{}, err
	}
	cfg = mergeRuntimeMCPServers(cfg, options.ExtraMCPServers, options.mcpNoticeWriter(cmd))
	sl.step("Loading configuration", trustSourceDetail(flags))
	if err := preflightRuntimeModels(cfg, flags.modelRequirement); err != nil {
		return runtimePrepared{}, err
	}
	sl.step("Checking model configuration", orchestratorModelRef(cfg))
	httpClient := runtimeHTTPClient()
	modelCatalog, modelCatalogEndpoints, modelPopularity := modelcatalog.NewRuntimeService(&cfg, httpClient)
	modelResolver := provider.NewResolver(provider.ResolverOptions{
		HTTPClient: httpClient,
		Catalog:    newCatalogMetadataAdapter(modelCatalog, &cfg),
	})
	return runtimePrepared{
		cfg:                   cfg,
		projectRoot:           projectRoot,
		workDir:               workDir,
		extraRoots:            extraRoots,
		toolEnvOptions:        toolEnvOptions,
		buildOptions:          buildOptions,
		httpClient:            httpClient,
		modelCatalog:          modelCatalog,
		modelCatalogEndpoints: modelCatalogEndpoints,
		modelPopularity:       modelPopularity,
		modelResolver:         modelResolver,
	}, nil
}
