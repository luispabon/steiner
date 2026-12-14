package builtin

import (
	"net/http"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

// Env holds the environment for built-in tool execution.
type Env struct {
	WorkDir    string
	BashPath   string
	PathPolicy *tool.PathPolicy
	// Excluder holds workspace-anchored entry exclusions (built-in directory
	// names plus configured paths and patterns) applied by grep and glob.
	Excluder *tool.WorkspaceExcluder
	// BashTimeoutCap is the authoritative execution-timeout cap for the bash
	// tool, normally sourced from limits.tool_timeouts["bash"]. NewBashTool
	// resolves it to whole seconds: non-positive caps or caps that are not an
	// exact multiple of one second fall back to 120s, and larger caps are
	// preserved up to the platform's representable maximum.
	BashTimeoutCap time.Duration
	// GrepTimeout is the cooperative search deadline for the grep tool,
	// normally sourced from limits.tool_timeouts["grep"]. The deadline is
	// checked during traversal and before each file is scanned, so a long
	// regex match on one file can overrun it. A non-positive value leaves the
	// caller's deadline in place, and an earlier caller deadline always wins
	// because context deadlines only tighten.
	GrepTimeout time.Duration
	// httpClient is a test seam, invoked once per fetch_url tool instance.
	// Production callers use the SSRF-safe default. A client returned with a
	// Jar has the jar dropped per call so cookies never leak between calls.
	httpClient func() *http.Client
	// EventSink is the sink used to emit side-channel events (e.g. workflow_handoff).
	// When nil or a NoopSink, tools that require event emission will fail cleanly.
	EventSink output.EventSink
	// Interactive reports whether the session is running in interactive (TUI) mode.
	// Tools that require a live TUI must check this and return a bounded failure when false.
	Interactive bool
	// WorkflowHandoffResponder resolves user decisions for workflow handoff
	// requests in interactive mode.
	WorkflowHandoffResponder tool.WorkflowHandoffResponder
	// PendingSubAgents reports how many sub-agents are still outstanding.
	// workflow_handoff is refused while it returns a positive count; nil
	// disables the guard.
	PendingSubAgents func() int
	// FileObserved reports whether a path was observed this session (read
	// only). Overridden per-call from the request context by NewMutateTool,
	// mirroring PathPolicy; nil means "not observed" for any path.
	FileObserved tool.FileObservedChecker
	// FileReadLookup reports the agent's last read state for a path, overridden
	// per-call from the request context by NewMutateTool. Nil means "unknown"
	// for any path.
	FileReadLookup tool.FileReadLookup
	// Capture is the tool diagnostics capture level for the current call,
	// overridden per-call from the request context by NewMutateTool. Off means
	// the tool stream is disabled, so mutate computes no match features.
	Capture tool.DiagnosticsCapture
	// MutateDiagnostics queries LSP diagnostics for files a mutate call
	// touched, when an LSP manager is configured and lsp.enabled. Nil when
	// LSP is disabled or unconfigured — the mutate handler skips diagnostics
	// entirely in that case.
	MutateDiagnostics tool.MutateDiagnosticsFunc
	// FileReader optionally serves reads of existing regular files for read and
	// mutate state loading. Nil reads local disk. Sub-agent tools reuse the
	// parent handlers, so the hook applies to their calls too.
	FileReader WorkspaceFileReader
	// FileCommitter optionally commits and rolls back mutate file writes for
	// the paths it handles. Nil writes local disk. Sub-agent tools reuse the
	// parent handlers, so the hook applies to their calls too.
	FileCommitter FileCommitter
	// ChangeObserver optionally receives per-file changes for each committed
	// mutate call. Nil observes nothing. Sub-agent tools reuse the parent
	// handlers, so the observer sees their calls too.
	ChangeObserver FileChangeObserver
}
