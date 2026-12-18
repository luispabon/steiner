package provider

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// errClaudeSubTeardownIncomplete reports that a session's teardown did not
// finish before the deadline a waiting caller supplied. Teardown runs exactly
// once and keeps running after this error is returned, so the pool retains the
// session's ownership rather than promising its transport, writer or directory
// is gone.
var errClaudeSubTeardownIncomplete = errors.New("claude_subscription session teardown did not complete within deadline")

// errClaudeSubUnconsumedTurn reports a delivery that handed the CLI its tool
// results and then failed to write the user line: the CLI may already be running
// a turn steiner never reads, so the process is abandoned and nothing is
// replayed on it.
var errClaudeSubUnconsumedTurn = errors.New("claude_subscription delivery left an unconsumed turn")

// errClaudeSubSessionUnsafe reports that a request tried to deliver on a process
// a cancelled turn left behind. The CLI may still be producing that turn's
// events, so the process is retired instead of written to and the request fails
// rather than risk consuming another call's output.
var errClaudeSubSessionUnsafe = errors.New("claude_subscription session was abandoned by a cancelled turn")

// claudeSubStartSpec is the settled startup specification for a new session:
// everything the process needs to launch, computed by the caller. Full request
// planning (delta, gates, streaming) happens in later steps; start only
// materialises this spec into a running CLI process.
type claudeSubStartSpec struct {
	// SystemPrompt is the rendered system prompt written to the session's
	// private system.md and passed with --system-prompt-file (D10).
	SystemPrompt string
	// Tools are steiner's tool specs. When empty (advisor requests) no MCP host
	// or --mcp-config is created (D19).
	Tools []ToolSpec
	// Model is the CLI --model value.
	Model string
	// Effort is steiner's reasoning effort, mapped by claudeSubEffort to the
	// CLI's --effort and thinking flags (D11).
	Effort string
	// Persist keeps the started CLI session on disk and lets it return backend
	// state. Only parent calls set it (D4).
	Persist bool
	// Resume restores a stored CLI session when the process starts.
	Resume claudeSubResume
	// MaxTurns caps the CLI turns of the process when positive (see
	// claudeSubSpawnOptions.MaxTurns).
	MaxTurns int
}

// claudeSubPendingCall is one pending tool call: the tool-use id plus the
// opaque MCP host handle that owns the call. Later code resolves the result
// through the handle, never by re-deriving an id from the string, so a retired
// or reused id can never receive a stale result.
type claudeSubPendingCall struct {
	ID     string
	Handle *claudeSubCall
}

// claudeSubSession is one running claude CLI process plus its MCP host, control
// channel, event queue and append-only sync record.
//
// Locking: call is the whole-call lock, a single token that acquire takes and
// release returns. It serializes calls on one session, so the reaper (which
// only acts on sessions with no active call) can never tear down a session
// mid-call. Using a channel instead of a sync.Mutex lets a waiter abandon the
// wait when its context is canceled or the session is torn down. gone is closed
// when teardown begins, waking every waiter and marking the session terminal.
// teardown deliberately does NOT take the whole-call lock: it is safe against a
// running call (the transport Close/ForceClose is concurrency-safe) and must
// not block runtime shutdown behind a parked call.
type claudeSubSession struct {
	// call is the whole-call lock (capacity 1, one token).
	call chan struct{}
	// gone is closed when teardown begins.
	gone chan struct{}

	key     string
	advisor bool

	conn    claudeSubConn
	control *claudeSubControl
	host    *claudeSubMCPHost
	sync    *claudeSubSync
	dir     string
	// removeAll removes dir during teardown. It is seeded from the owning pool's
	// removeAll seam so a test can force a deterministic cleanup failure.
	removeAll func(string) error
	// pool owns this session's cleanup accounting: the teardown job is
	// registered with it, and the pool's stored shutdown deadline governs every
	// teardown begun after the pool starts closing.
	pool *ClaudeSubscriptionPool
	// reportCleanup reports a session-triggered cleanup failure (the result of
	// a pool Close begun by the overage observer) to the owning pool, which logs
	// it because the pool has already published its immutable close result and
	// returned that same closeErr; appending it to cleanupErrs would not change
	// or be observed by that result. It is seeded from the pool and called
	// asynchronously, so it never blocks the event router; nil skips reporting.
	reportCleanup func(error)
	// closeHost tears down the session's MCP host; it is the pool's seam so a
	// test can make host shutdown block deterministically.
	closeHost func(*claudeSubMCPHost) error
	// removeJob, hostJob and teardownJob are the session's once-started cleanup
	// jobs with durable results: the directory-removal job (os.RemoveAll cannot
	// be canceled), the MCP host-close job (its Close has its own background
	// grace and no context API), and the session teardown that owns both. Every
	// caller waits for a job only up to its own deadline, so no caller blocks
	// behind cleanup already in progress.
	removeJob   *claudeSubJob
	hostJob     *claudeSubJob
	teardownJob *claudeSubJob

	model  string
	effort string
	// resume is the spawn-time restore target of this process. primed is set once
	// the process record is ready for a delivery. parentCall is set per delivery:
	// only a parent call's final chunk returns backend state (D4). All three are
	// guarded by the whole-call lock.
	resume     claudeSubResume
	primed     bool
	parentCall bool

	// pending holds the opaque handles for tool-use ids awaiting results.
	// Guarded by the whole-call lock (the caller holds it for the whole call).
	pending []claudeSubPendingCall

	// audit tracks the tool results the CLI reported but the model never saw.
	// It is set at session start and nil-safe for sessions built in tests.
	audit *claudeSubDeliveryAudit

	// delivery records what the current delivery's event stream produced, so a
	// cancelled delivery can tell whether its process is provably clean. Guarded
	// by the whole-call lock.
	delivery claudeSubDelivery

	queue      *claudeSubQueue
	stop       chan struct{}
	routerDone chan struct{}

	// unsafe is set when a delivery reached the CLI and then ended without its
	// terminal result because the caller was cancelled. The CLI keeps producing
	// that turn's events, and they cannot be attributed to any later call, so the
	// process never serves one: claudeSubDeliver refuses it, and every reuse path
	// retires it first. It is atomic because the reuse check may run on another
	// goroutine than the delivery that set it.
	unsafe atomic.Bool

	// overage is terminal for this session's lifetime. It is independent of the
	// whole-call lock so the router can fail a parked call immediately.
	overageMu    sync.Mutex
	overageErr   error
	overageOnce  sync.Once
	overageAbort chan struct{}

	// active and lastUsed are guarded by the owning pool's mutex.
	active   int
	lastUsed time.Time

	// teardownStarted is set by the single caller that runs teardown to
	// completion; every other caller waits only to its own deadline through the
	// teardown job, so none blocks behind a teardown already in progress.
	teardownStarted atomic.Bool

	// procErr is the process-level teardown result (transport, router, control
	// writer and MCP host), set by teardown before directory removal. It is nil
	// only when the CLI process is provably terminated. Only the goroutine that
	// runs teardown writes it.
	procErr error
}
