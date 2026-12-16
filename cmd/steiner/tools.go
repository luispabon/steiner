package main

import (
	"context"
	"slices"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// coreToolDefinitions builds the core built-in tool definitions.
// displaySink, if non-nil, is forwarded to built-in tools that emit
// side-channel events (workflow_handoff); interactive should be true only
// when a TUI is active.
// sb, if non-nil and enabled, contributes the sandbox temp directory used for
// /tmp path rewriting. Sandbox command wrapping itself is resolved per tool call
// by the executor (see internal/tool/execution_pipeline.go), not here.
func coreToolDefinitions(cfg config.Config, workDir string, displaySink output.EventSink, interactive bool, handoffResponder tool.WorkflowHandoffResponder, sb *sandbox.Sandbox, lspMgr *lsp.Manager, envOpts ...func(*builtin.Env)) []tool.ToolDef {
	var sandboxTmpDir string
	if sb != nil && sb.Enabled() {
		sandboxTmpDir = sb.TmpDir()
	}
	pp := tool.NewPathPolicyWithSandbox(workDir, cfg.Paths, sandboxTmpDir)
	excluder := tool.NewWorkspaceExcluder(workDir, cfg.Paths.ExcludePaths, cfg.Paths.ExcludePatterns)
	env := builtin.Env{
		WorkDir:                  workDir,
		BashPath:                 cfg.Shell.BashPath,
		PathPolicy:               &pp,
		Excluder:                 &excluder,
		BashTimeoutCap:           time.Duration(cfg.Limits.ToolTimeouts["bash"].Duration()),
		GrepTimeout:              time.Duration(cfg.Limits.ToolTimeouts["grep"].Duration()),
		EventSink:                displaySink,
		Interactive:              interactive,
		WorkflowHandoffResponder: handoffResponder,
	}
	for _, opt := range envOpts {
		opt(&env)
	}
	if lspMgr != nil {
		env.MutateDiagnostics = func(ctx context.Context, files []string) string {
			return lsp.PostMutateDiagnostics(ctx, lspMgr, files)
		}
	}
	return builtin.Builtins(env)
}

func runtimeRegistry(cfg config.Config, workDir string) *tool.Registry {
	return runtimeRegistryWithSink(cfg, workDir, nil, false, nil, nil)
}

// runtimeRegistryWithSink builds a tool registry with an optional event sink and
// interactive flag, used in interactive mode to wire event-emitting built-in tools.
func runtimeRegistryWithSink(cfg config.Config, workDir string, displaySink output.EventSink, interactive bool, handoffResponder tool.WorkflowHandoffResponder, sb *sandbox.Sandbox) *tool.Registry {
	return runtimeRegistryWithSinkAndMode(cfg, workDir, displaySink, interactive, handoffResponder, sb, nil, nil)
}

// runtimeRegistryWithSinkAndMode builds a tool registry with optional event sink and
// interactive flag. Used in interactive mode. mcpMgr and lspMgr, if non-nil, contribute
// MCP and LSP tool definitions after built-ins and config tools. Execution-mode-aware
// sandbox wrapping is resolved per tool call by the executor, not here.
func runtimeRegistryWithSinkAndMode(cfg config.Config, workDir string, displaySink output.EventSink, interactive bool, handoffResponder tool.WorkflowHandoffResponder, sb *sandbox.Sandbox, mcpMgr *mcp.Manager, lspMgr *lsp.Manager, envOpts ...func(*builtin.Env)) *tool.Registry {
	registry := tool.NewRegistry(coreToolDefinitions(cfg, workDir, displaySink, interactive, handoffResponder, sb, lspMgr, envOpts...)...)
	for _, def := range tool.NewRegistryFromConfig(cfg).Definitions() {
		registry.Register(def)
	}
	// Register MCP tools after built-ins and config tools.
	// MCP tools are excluded from sub-agents automatically because
	// Registry.Subset is include-list based. Ticket #6 handles deliberate exposure.
	if mcpMgr != nil {
		for _, def := range mcpMgr.ToolDefs() {
			registry.Register(def)
		}
	}
	// Register LSP tools after built-ins, config, and MCP tools.
	// LSP tools are also excluded from sub-agents automatically.
	// Registration is unconditional on config alone; it never depends on server state.
	if lspMgr != nil {
		for _, def := range lsp.ToolDefs(lspMgr) {
			registry.Register(def)
		}
	}
	return registry
}

// runtimeToolEnvOptions returns the builtin.Env options every runtime tool
// registry build applies: the extra path-policy roots, then injected hooks.
func runtimeToolEnvOptions(roots []string, hooks []func(*builtin.Env)) []func(*builtin.Env) {
	opts := make([]func(*builtin.Env), 0, len(hooks)+1)
	if rootOpt := withExtraRoots(roots); rootOpt != nil {
		opts = append(opts, rootOpt)
	}
	return append(opts, hooks...)
}

// withExtraRoots returns a builtin.Env option that widens the tool path policy
// to roots. It returns nil when roots is empty.
func withExtraRoots(roots []string) func(*builtin.Env) {
	if len(roots) == 0 {
		return nil
	}
	copied := slices.Clone(roots)
	return func(env *builtin.Env) {
		if env == nil || env.PathPolicy == nil {
			return
		}
		*env.PathPolicy = env.PathPolicy.WithExtraRoots(copied)
	}
}

// appendEnvOptions returns a fresh slice of base followed by extra, so callers
// never append into a shared backing array.
func appendEnvOptions(base []func(*builtin.Env), extra ...func(*builtin.Env)) []func(*builtin.Env) {
	opts := make([]func(*builtin.Env), 0, len(base)+len(extra))
	opts = append(opts, base...)
	opts = append(opts, extra...)
	return opts
}

// registryEnvOptions returns the Env options every runtime tool registry build
// must apply, including the interactive session's registry rebuild.
func (rt cliRuntime) registryEnvOptions() []func(*builtin.Env) {
	return runtimeToolEnvOptions(rt.extraRoots, rt.toolEnvOptions)
}

// withPendingSubAgents guards workflow_handoff on one supervisor's outstanding
// sub-agents. A nil supervisor leaves the guard off.
func withPendingSubAgents(sup *delegation.Supervisor) func(*builtin.Env) {
	return withCurrentPendingSubAgents(func() *delegation.Supervisor { return sup })
}

// withCurrentPendingSubAgents guards workflow_handoff on the supervisor current
// resolves, so an interactive registry follows a clear's replacement epoch
// instead of the epoch the process started with.
func withCurrentPendingSubAgents(current func() *delegation.Supervisor) func(*builtin.Env) {
	return func(env *builtin.Env) {
		if current == nil {
			return
		}
		env.PendingSubAgents = func() int {
			sup := current()
			if sup == nil {
				return 0
			}
			return len(sup.Pending())
		}
	}
}
