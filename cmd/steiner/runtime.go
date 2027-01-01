package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/history"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/modelcatalog"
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

type cliFlags struct {
	configPath        string
	model             string
	profile           string
	set               []string // repeatable --set PATH=YAML_VALUE assignments, in command-line order
	verbose           bool
	exec              bool
	logFile           string
	compactionLogFile string
	maxTurns          int
	enableStreaming   bool
	resume            string
	unsafe            bool
	dev               bool
	// asyncMCP makes MCP connects non-blocking so the interactive TUI paints
	// while servers connect; the interactive session runner waits for every
	// server before the first agent turn. Non-interactive commands keep the
	// blocking behaviour (set false, the zero value).
	asyncMCP bool
	// trustProjectConfig is --trust-project-config: trust this project's
	// config for this run without prompting, and without persisting it.
	trustProjectConfig bool
	// projectTrust is the resolved trust decision. Zero value is untrusted;
	// set once by ensureProjectTrust.
	projectTrust config.ProjectTrust
	// trustSource records how projectTrust was resolved: "stored", "always",
	// "session", "flag", or "env". Empty until trustResolved is true.
	trustSource string
	// projectRoot is the trust key (InspectProject's symlink-resolved
	// project root), set by ensureProjectTrust for diagnostic logging.
	projectRoot string
	// trustResolved memoises ensureProjectTrust so trust is resolved exactly
	// once per process.
	trustResolved bool
	// dialogWarnings collects non-fatal standalone-dialog fallback diagnostics
	// raised before process logging is configured. buildRuntimeCore flushes them
	// once slog has its configured writer.
	dialogWarnings []dialogWarning
	// deferTrustWarnings makes ensureProjectTrust append dialog warnings to
	// dialogWarnings for buildRuntimeCore to flush after logger configuration.
	deferTrustWarnings bool
	// modelRequirement is the model preflight buildRuntime runs once config has
	// loaded. It is set by each command, not by a CLI flag; the zero value
	// requires no model.
	modelRequirement runtimeRequirement
	// startupLog prints the interactive startup steps to stderr. Only
	// runInteractiveMode sets it, before buildRuntime; nil means no console
	// startup log (every other command, exec, headless oneshot, and
	// TUI-launched oneshot phase runtimes).
	startupLog *startupLogger
}

// runtimeRequirement names the model check a command needs before its runtime
// resources are created.
type runtimeRequirement int

const (
	// requireNoModel is the zero value: tools, skills, config and inspection
	// commands run without a configured model.
	requireNoModel runtimeRequirement = iota
	// requireOrchestratorModel needs the active orchestrator model.
	requireOrchestratorModel
	// requireOneshotModels needs every oneshot phase model and the advisor.
	requireOneshotModels
)

type cliRuntime struct {
	cfg                          config.Config
	sandboxStatus                string
	sandboxDetail                string
	configWarnings               []string
	provider                     provider.Provider
	providerFactory              func(provider.ResolvedModel, string) (provider.Provider, error)
	httpClient                   *http.Client
	registry                     *tool.Registry
	toolNames                    []string
	skillNames                   []string
	skillSources                 map[string]string // skill name -> "project"/"user"/"global"
	skillDescriptions            map[string]string // skill name -> short summary
	skillBundledFS               fs.FS             // embedded bundled skill documents
	projectRoot                  string
	workDir                      string
	extraRoots                   []string             // extra tool path-policy roots shared by parent and delegated executors
	toolEnvOptions               []func(*builtin.Env) // injected Env hooks re-applied on interactive registry rebuild
	threadID                     string               // session thread identity for the interactive session builder
	resumeSessionID              string               // session to load after the interactive session is wired
	homeDir                      string
	sandbox                      *sandbox.Sandbox
	mcpManager                   *mcp.Manager
	mcpState                     *mcpStateProducer
	mcpInit                      *mcpInitOnce
	lspManager                   *lsp.Manager
	stdin                        io.Reader
	human                        *output.EventStream
	status                       *output.EventStream
	events                       evt.EventSink
	sharedInput                  *bufio.Reader
	approvalIn                   *bufio.Reader
	closeFn                      func() error
	closeLog                     *logCloser // process slog file, closed once after the final shutdown log
	historyWriter                *history.Writer
	sessionStore                 *session.Store
	delegationSessionStore       *delegation.SessionStore
	delegationCacheKeyStore      *delegation.CacheKeyStore
	delegationActiveController   *delegation.ActiveController
	delegationSupervisor         *delegation.Supervisor
	delegationAdvisorBudgetStore *delegation.AdvisorBudgetStore
	// delegationCurrent resolves the live delegation supervisor of an
	// interactive session, whose epoch an accepted clear replaces. Nil keeps
	// the startup supervisor.
	delegationCurrent func() *delegation.Supervisor
	advisorState      *advisor.SharedState
	delegationLogger  *delegation.TraceLogger
	streamErrorLog    *provider.StreamErrorLogger
	claudeSubPool     *provider.ClaudeSubscriptionPool
	// quotaService is the process-wide subscription usage service. Nil
	// disables passive quota observation and MarkUsed.
	quotaService          *quota.Service
	diagnostics           *diagnostics.Writer
	compactionLogFile     string
	usageRecorder         *usagestats.Recorder
	imageStore            *agent.ImageStore
	visionCapabilities    *agent.VisionCapabilities
	modelCatalog          *modelcatalog.Service
	modelCatalogEndpoints []modelcatalog.Endpoint
	modelPopularity       *modelcatalog.Store
	modelEntriesUpdates   chan []tui.ModelEntry
	worktreeCleanup       *tui.WorktreeCleanupPlan
	// startupModelSource records where the active model override came from:
	// "flag" for --model, "env" for STEINER_MODEL, or empty for a profile
	// default. It is captured during config loading so a resumed session's
	// restore warning can name the ignored choice.
	startupModelSource string
	// modelResolver is the session-scoped, memoized, single-flight model
	// resolver. Set by defaultBuildRuntime; resolveModel falls back to a
	// throwaway Resolver when nil (e.g. a cliRuntime built directly in tests).
	modelResolver *provider.Resolver
	// skipRunSignals and skipGlobalResume invert runtimeOptions' opt-out bools so
	// a zero-value cliRuntime keeps the legacy signal and resume behavior.
	skipRunSignals   bool
	skipGlobalResume bool
}

// resolveModel resolves alias against rt's config through rt.modelResolver,
// falling back to a throwaway, unmemoized Resolver when rt.modelResolver is
// nil.
func (rt cliRuntime) resolveModel(alias string) (provider.ResolvedModel, error) {
	resolver := rt.modelResolver
	if resolver == nil {
		resolver = provider.NewResolver(provider.ResolverOptions{
			HTTPClient: rt.httpClient,
			Catalog:    newCatalogMetadataAdapter(rt.modelCatalog, &rt.cfg),
		})
	}
	return resolver.Resolve(context.Background(), rt.cfg, alias)
}

// currentDelegationSupervisor returns the supervisor the runtime's live
// delegation epoch uses: the interactive session's after an accepted clear,
// else the startup binding.
func (rt *cliRuntime) currentDelegationSupervisor() *delegation.Supervisor {
	if rt.delegationCurrent != nil {
		return rt.delegationCurrent()
	}
	return rt.delegationSupervisor
}

var buildRuntime = defaultBuildRuntime

// quotaDrainTimeout bounds how long runtime teardown waits for queued quota
// snapshots to reach the store.
var quotaDrainTimeout = 5 * time.Second

// usageStatsDrainTimeout bounds how long runtime teardown waits for queued usage
// deltas to reach the cache-stats store.
var usageStatsDrainTimeout = 5 * time.Second

func defaultBuildRuntime(ctx context.Context, cmd *cobra.Command, flags *cliFlags) (cliRuntime, error) {
	projectRoot, err := os.Getwd()
	if err != nil {
		return cliRuntime{}, fmt.Errorf("get working directory: %w", err)
	}
	return buildRuntimeWithRoots(ctx, cmd, flags, projectRoot, projectRoot, flags.model)
}

// closeRuntime tears the runtime down, timing every step (closeRuntimeSteps)
// so a slow or hung exit names the step responsible. It does not close the
// slog file: the owner closes it through closeRuntimeLog after its last log
// line, or closeRuntimeAndLog when it has no cleanup of its own to log.
func closeRuntime(rt *cliRuntime) {
	for _, step := range closeRuntimeSteps(rt) {
		timeStep(step.name, step.fn)
	}
}

// closeRuntimeAndLog tears the runtime down and closes the slog file right
// after, for owners whose cleanup has no log lines of its own.
func closeRuntimeAndLog(rt *cliRuntime) {
	closeRuntime(rt)
	closeRuntimeLog(rt)
}

// closeRuntimeLog closes the runtime's slog file once. The closer is shared by
// every value copy of the runtime, so any owner or nested copy reaching a
// shutdown path still closes the handle at most once.
func closeRuntimeLog(rt *cliRuntime) {
	if rt == nil {
		return
	}
	rt.closeLog.Close()
}

// logCloser owns a process slog file handle shared across value copies of the
// cliRuntime that opened it. sync.Once guarantees a single close even when
// copies of the runtime both run a shutdown path.
type logCloser struct {
	once  sync.Once
	close func() error
}

func newLogCloser(close func() error) *logCloser {
	if close == nil {
		return nil
	}
	return &logCloser{close: close}
}

// Close closes the log file at most once.
func (c *logCloser) Close() {
	if c == nil || c.close == nil {
		return
	}
	c.once.Do(func() {
		// Best effort: the process is tearing down and no sink remains open.
		_ = c.close()
	})
}

// emitCloseWarning emits a session_health warning diagnostic event if err is
// non-nil, prefixing the message with action.
func emitCloseWarning(events evt.EventSink, action string, err error) {
	if err == nil {
		return
	}
	events.Emit(evt.NewContextDiagnosticsEvent(evt.ContextDiagnosticsEvent{
		Kind:     "session_health",
		Severity: "warning",
		Notes:    []string{fmt.Sprintf("%s: %v", action, err)},
	}))
}

func openApprovalInput(stdin io.Reader) (*bufio.Reader, func() error) {
	file, ok := stdin.(*os.File)
	if !ok || file != os.Stdin {
		return nil, nil
	}
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return nil, nil
	}
	return bufio.NewReader(tty), tty.Close
}

func joinClosers(closers ...func() error) func() error {
	available := make([]func() error, 0, len(closers))
	for _, closer := range closers {
		if closer != nil {
			available = append(available, closer)
		}
	}
	if len(available) == 0 {
		return nil
	}
	return func() error {
		var firstErr error
		for _, closer := range available {
			if err := closer(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	}
}

func approvalReader(rt cliRuntime) *bufio.Reader {
	if rt.approvalIn != nil {
		return rt.approvalIn
	}
	return rt.sharedInput
}
