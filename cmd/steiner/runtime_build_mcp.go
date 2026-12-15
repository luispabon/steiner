package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sort"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/sandbox"
)

// connectRuntimeMCP connects every enabled MCP server in parallel and returns
// the manager. When asyncMCP is false it blocks (WaitInit) until every server
// resolves to connected or failed, so the caller's registry rebuild freezes the
// complete tool list; this is the non-interactive behaviour. When asyncMCP is
// true it returns immediately so an interactive TUI can paint while servers
// connect: the background MCP init will WaitInit and re-register the manager's
// tool defs, then arm the producer for full snapshots. The returned producer
// forwards pre-arm state changes as states-only snapshots (no registry origins)
// until armed, then switches to full snapshots with origins.
func connectRuntimeMCP(ctx context.Context, cfg config.Config, sb *sandbox.Sandbox, asyncMCP bool, events output.EventSink, stderr io.Writer) (*mcp.Manager, *mcpStateProducer) {
	var wrap mcp.WrapFn
	var release func(*exec.Cmd)
	if sb != nil {
		// The server's configured env goes through the wrapper, which owns the
		// child environment (the sandbox appends it after its own filtering).
		wrap = func(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
			return sb.WrapCommandModeEnv(c, true, extraEnv)
		}
		release = sb.ReleaseCommandResources
	}
	diagnose := func(severity string) func(string) {
		return func(msg string) {
			events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
				Kind:     "session_health",
				Severity: severity,
				Notes:    []string{msg},
			}))
		}
	}
	planMode := cfg.Modes.Default == config.ExecutionModePlan
	var producer *mcpStateProducer
	var onStateChange func()
	if asyncMCP {
		producer = &mcpStateProducer{}
		onStateChange = producer.stateChanged
	}
	mgr := mcp.Connect(ctx, cfg.MCP, cfg.Limits, wrap, mcp.ConnectOptions{
		Release:       release,
		PlanMode:      planMode,
		WarnFn:        diagnose("warning"),
		InfoFn:        diagnose("info"),
		Stderr:        stderr,
		OnStateChange: onStateChange,
	})
	if !asyncMCP {
		// Block until every enabled server resolves (connected or failed) so
		// the registry below freezes the complete tool list. Connects run in
		// parallel, so startup latency is bounded by the slowest server. A
		// cancelled ctx marks the servers failed, which is what the sequential
		// Connect did, so the error is not actionable here.
		_ = mgr.WaitInit(ctx)
	}
	return mgr, producer
}

// mergeRuntimeMCPServers returns cfg with extra merged into a copied
// cfg.MCP.Servers map. A server defined in config wins on name collision; each
// skipped extra server is reported on stderr by name only, never its env or
// headers.
func mergeRuntimeMCPServers(cfg config.Config, extra map[string]config.MCPServerConfig, stderr io.Writer) config.Config {
	if len(extra) == 0 {
		return cfg
	}
	merged := make(map[string]config.MCPServerConfig, len(cfg.MCP.Servers)+len(extra))
	for name, srv := range cfg.MCP.Servers {
		merged[name] = cloneMCPServerConfig(srv)
	}
	names := make([]string, 0, len(extra))
	for name := range extra {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, exists := merged[name]; exists {
			if stderr != nil {
				// best-effort: a notice write must not reject otherwise valid MCP config
				_, _ = fmt.Fprintf(stderr, "mcp server %q: configured server takes precedence; extra server skipped\n", name)
			}
			continue
		}
		merged[name] = cloneMCPServerConfig(extra[name])
	}
	cfg.MCP.Servers = merged
	return cfg
}

func cloneMCPServerConfig(srv config.MCPServerConfig) config.MCPServerConfig {
	srv.Args = slices.Clone(srv.Args)
	srv.Env = maps.Clone(srv.Env)
	srv.Headers = maps.Clone(srv.Headers)
	srv.AllowedTools = slices.Clone(srv.AllowedTools)
	srv.BlockedTools = slices.Clone(srv.BlockedTools)
	srv.SubAgents = slices.Clone(srv.SubAgents)
	return srv
}

// connectRuntimeLSP constructs the language server manager when LSP is enabled.
// Unlike MCP there is no WaitInit — language servers start lazily on first tool call,
// so this never blocks CLI startup. Server warnings are routed through the same
// session_health diagnostic channel as MCP.
func connectRuntimeLSP(cfg config.Config, sb *sandbox.Sandbox, workDir string, events output.EventSink, stderr io.Writer) *lsp.Manager {
	var wrap lsp.WrapFn
	var release func(*exec.Cmd)
	if sb != nil {
		wrap = func(c *exec.Cmd) (*exec.Cmd, error) { return sb.WrapCommandMode(c, true) }
		release = sb.ReleaseCommandResources
	}
	warnFn := func(msg string) {
		events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{msg},
		}))
	}
	return lsp.NewManager(cfg.LSP, workDir, wrap, lsp.ManagerOptions{Release: release, WarnFn: warnFn, Stderr: stderr})
}

func buildLSPServerLogWriter(path string) (io.WriteCloser, error) {
	w, err := lsp.NewServerLogWriter(path)
	if err != nil {
		return nil, fmt.Errorf("lsp server log writer: %w", err)
	}
	return w, nil
}

// selectServerStderr picks the destination for server subprocess stderr: the
// derived log file when logPath is non-empty, io.Discard in interactive mode
// otherwise (terminal corruption is non-negotiable), or os.Stderr in
// non-interactive mode where there is no live TUI to trample. logPath must be
// derived from the same inputs used to build logWriter.
func selectServerStderr(logPath string, asyncMCP bool, logWriter io.Writer) io.Writer {
	if logPath != "" {
		return logWriter
	}
	if asyncMCP {
		return io.Discard
	}
	return os.Stderr
}

func buildMCPServerLogWriter(path string) (io.WriteCloser, error) {
	w, err := mcp.NewServerLogWriter(path)
	if err != nil {
		return nil, fmt.Errorf("mcp server log writer: %w", err)
	}
	return w, nil
}
