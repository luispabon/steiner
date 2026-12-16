// Package mcp connects steiner to Model Context Protocol servers over stdio
// or HTTP transports. It handles transport construction, MCP handshake,
// protocol negotiation, and server lifecycle management.
package mcp

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// DefaultConnectTimeout is the per-server MCP handshake timeout applied when
	// a server config leaves connect_timeout zero. It mirrors the config default
	// (15s) so direct ConnectSession callers get the same bound.
	DefaultConnectTimeout = 15 * time.Second

	// maxReconnectAttempts caps consecutive failed reconnect attempts per server
	// session (locked decision 2). The cap is reset by a successful reconnect;
	// once reached, the server is marked unavailable and no further reconnect
	// workers spawn.
	maxReconnectAttempts = 3
)

// clientVersion identifies the steiner MCP client during the handshake. The
// build version lives in cmd/steiner as main.version (injected via ldflags)
// and is not importable from internal packages.
const clientVersion = "dev"

// ServerSpec describes one MCP server to connect to. Transport selects which of the
// two field groups applies; config validation guarantees the other group is empty.
type ServerSpec struct {
	Name      string
	Transport string // "stdio" or "http"; empty is treated as "stdio"

	// stdio
	Command string
	Args    []string
	Env     map[string]string

	// http
	URL     string
	Headers map[string]string
}

// Session is a stable per-server lifecycle handle over one MCP server. The
// underlying SDK session can be swapped out by a background reconnect worker
// (after a transport error) without changing the handle, so tool definitions
// bound to this Session keep working across reconnects. All access to the
// current SDK session is guarded by mu: Call holds the mutex for the entire
// CallTool invocation so a concurrent reconnect swap or Close cannot race an
// in-flight call.
type Session struct {
	name            string
	tools           []*mcpsdk.Tool
	protocolVersion string

	// Reconnect configuration captured at connect time.
	spec    ServerSpec
	wrap    WrapFn
	release ReleaseFn
	stderr  io.Writer
	timeout time.Duration
	// managerCtx bounds reconnect attempt handshakes, binds reconnect server
	// processes, and gates session swaps: a swap never commits after it is
	// cancelled. For standalone sessions it is a background context so a
	// respawned process outlives the (timeout-bounded) connect context.
	managerCtx context.Context
	// onStatus, when non-nil, reports reconnect status transitions to the owner
	// (the Manager): reconnecting (Err nil), then connected (Err nil) or
	// unavailable (Err = the final attempt error). It runs outside mu, so the
	// report carries the transition's sequence for the owner to order.
	onStatus func(StatusReport)

	mu  sync.Mutex
	sdk *mcpsdk.ClientSession
	cmd *exec.Cmd

	// reconnect state, guarded by mu.
	reconnect           *reconnectAttempt // in-flight transition; nil when idle
	consecutiveFailures int               // consecutive failed reconnect attempts
	statusSeq           uint64            // last status transition sequence assigned
	closed              bool              // Close was called; failed calls no longer kick a reconnect
}

// SessionOptions configures a Session at connect time. Its zero value is valid
// and gives the defaults described on ConnectSession.
type SessionOptions struct {
	// Release, when non-nil, releases resources owned by the wrapped server
	// command. Reconnect attempts reuse it.
	Release ReleaseFn
	// Stderr receives the stdio server's stderr. Reconnect attempts reuse it.
	Stderr io.Writer
	// Timeout bounds the connect handshake and the initial ListTools together.
	// A zero or negative value falls back to DefaultConnectTimeout. Reconnect
	// attempts reuse the defaulted value.
	Timeout time.Duration
	// ManagerCtx is the owning manager's context. When nil, standalone sessions
	// pin reconnect attempts to a background context (the connect context is
	// timeout-bounded and its expiry would kill a respawned process).
	ManagerCtx context.Context
	// OnStatus, when non-nil, is invoked from the reconnect worker on each
	// reconnect status transition. It runs outside the session mutex, so the
	// report's sequence orders transitions the owner receives out of order.
	OnStatus func(StatusReport)
}

// ConnectSession establishes a connection to an MCP server and completes the
// handshake. It dispatches to stdio or HTTP transport based on spec.Transport.
// For stdio, the server described by spec is launched, optionally wrapped (e.g.
// with the sandbox); for HTTP, a request is made to the configured endpoint.
// The negotiated protocol version and the server's tool list are captured;
// ListTools is called exactly once per session. opts.Timeout bounds the connect
// and the initial ListTools together; a zero or negative timeout falls back to
// DefaultConnectTimeout. opts.Release and opts.Stderr apply to the stdio command.
// opts.ManagerCtx and opts.OnStatus configure reconnect lifecycle behaviour; with
// the zero opts the session is self-contained (reconnects still run, bound to a
// background context, with no status reporting). A stdio server is killed when
// the bounded connect ctx expires, so a deadline-driven connect failure is
// bounded by the timeout rather than the timeout plus the transport's shutdown
// grace.
func ConnectSession(ctx context.Context, spec ServerSpec, wrap WrapFn, opts SessionOptions) (*Session, error) {
	return connectSession(ctx, spec, wrap, opts)
}

func connectSession(ctx context.Context, spec ServerSpec, wrap WrapFn, opts SessionOptions) (*Session, error) {
	release, stderr, timeout := opts.Release, opts.Stderr, opts.Timeout

	transport, cmd, releaseCommand, err := buildConnectTransport(ctx, spec, wrap, release, stderr)
	if err != nil {
		return nil, fmt.Errorf("connect mcp server %q: %w", spec.Name, err)
	}
	if releaseCommand != nil {
		defer releaseCommand()
	}

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "steiner", Version: clientVersion}, nil)

	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// A stdio server that fails its handshake must be killed the moment the
	// connect deadline fires, not after the SDK's 5s terminate grace: the SDK's
	// own failed-handshake Close runs inside client.Connect, so the kill has to
	// be concurrent with it. The killOnTimeoutTransport arms the watcher after
	// the SDK's Start, so its exec.Cmd reads are ordered after Start's writes
	// (a goroutine armed before Connect would race them); disarming right after
	// Connect returns guarantees we can never return a live session whose
	// server we killed (if the deadline fired in that window, ListTools under
	// the done ctx fails and the session is discarded). cmd.Cancel is set on
	// every platform: CommandContext installs a Process.Kill fallback, and
	// applyProcessGroup upgrades it to a process-group kill on unix and a Job
	// Object tree kill on Windows. The wrapper therefore applies to stdio on
	// every platform; the HTTP transport has no command to kill.
	// base is the transport before the kill watcher wraps it: the abandon path
	// below closes the connection that transport acquired, not the wrapper.
	base := transport
	var killDone chan struct{}
	if cmd != nil && cmd.Cancel != nil {
		killDone = make(chan struct{})
		transport = &killOnTimeoutTransport{inner: transport, cmd: cmd, killDone: killDone}
	}

	session, err := client.Connect(ctx, transport, nil)
	if killDone != nil {
		close(killDone)
	}
	if err != nil {
		// The SDK does not close the connection on every connect error (an
		// unsupported protocol version returns without closing it), so a
		// transport that owns its server process closes it here.
		abandonAcquiredConnection(base)
		return nil, fmt.Errorf("connect mcp server %q: %w", spec.Name, err)
	}

	// Reconnect attempts must not be bound to the connect context: it is
	// timeout-bounded and its expiry would kill a respawned stdio process
	// (buildCommand binds the process to the context it was started with). The
	// manager pins this to its own context; standalone sessions pin it to a
	// background context.
	managerCtx := opts.ManagerCtx
	if managerCtx == nil {
		managerCtx = context.Background()
	}

	s := &Session{
		name:            spec.Name,
		sdk:             session,
		cmd:             cmd,
		protocolVersion: session.InitializeResult().ProtocolVersion,
		spec:            spec,
		wrap:            wrap,
		release:         release,
		stderr:          stderr,
		timeout:         timeout,
		managerCtx:      managerCtx,
		onStatus:        opts.OnStatus,
	}

	tools, err := listSessionTools(ctx, spec.Name, session, cmd)
	if err != nil {
		return nil, err
	}
	s.tools = tools
	return s, nil
}

// buildConnectTransport constructs the transport for spec. For HTTP, cmd and
// releaseCommand are nil. For stdio, releaseCommand is always non-nil on success.
func buildConnectTransport(ctx context.Context, spec ServerSpec, wrap WrapFn, release ReleaseFn, stderr io.Writer) (mcpsdk.Transport, *exec.Cmd, func(), error) {
	switch spec.Transport {
	case "http":
		transport, err := newHTTPTransport(spec)
		if err != nil {
			return nil, nil, nil, err
		}
		return transport, nil, nil, nil
	case "", "stdio":
		return newStdioTransport(ctx, spec, wrap, release, stderr)
	default:
		return nil, nil, nil, fmt.Errorf("unsupported transport %q", spec.Transport)
	}
}

// listSessionTools fetches the tool list for a freshly connected session. On
// failure the caller discards the session, so it kills cmd first and makes the
// close instant instead of waiting out the SDK's terminate grace.
func listSessionTools(ctx context.Context, name string, session *mcpsdk.ClientSession, cmd *exec.Cmd) ([]*mcpsdk.Tool, error) {
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		killDiscardedCommand(cmd)
		_ = session.Close() // Best-effort cleanup after a failed tool list.
		return nil, fmt.Errorf("list tools for mcp server %q: %w", name, err)
	}
	return result.Tools, nil
}

// killOnTimeoutTransport wraps a stdio transport so the server process group
// is killed the moment the connect deadline fires, instead of waiting out the
// SDK's terminate grace inside client.Connect's failed-handshake Close. The
// kill goroutine is armed after the inner Connect returns (which runs the
// SDK's Start), so its exec.Cmd reads are ordered after Start's writes; a
// goroutine armed before Connect would race them. killDone disarms the
// watcher; the owner closes it right after client.Connect returns.
//
// killOnTimeoutTransport must not be used for reconnect attempts: their
// transport is built against the manager context so a respawned process
// outlives the handshake deadline (reconnectOnce does not wrap).
type killOnTimeoutTransport struct {
	inner    mcpsdk.Transport
	cmd      *exec.Cmd
	killDone <-chan struct{}
}

func (t *killOnTimeoutTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	go func() {
		select {
		case <-ctx.Done():
			killDiscardedCommand(t.cmd)
		case <-t.killDone:
		}
	}()
	return conn, nil
}

// killDiscardedCommand kills a discarded stdio command's process tree (its
// process group on unix, its Job Object on Windows) so teardown of a session
// that will never be used is instant instead of waiting out the SDK's terminate
// grace. It is a no-op when the command was never started; errors are ignored
// because the kill may race a reap. It must only
// be called after the SDK's Start has run, and must not read cmd.ProcessState:
// that field is written by the SDK's Wait without synchronization.
func killDiscardedCommand(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if cmd.Cancel != nil {
		_ = cmd.Cancel() // may race a reap
		return
	}
	_ = cmd.Process.Kill()
}

// Name returns the server name from the spec passed to Connect.
func (s *Session) Name() string {
	return s.name
}

// ProtocolVersion returns the protocol version negotiated during the handshake.
func (s *Session) ProtocolVersion() string {
	return s.protocolVersion
}

// Tools returns the tools advertised by the server at connect time.
func (s *Session) Tools() []*mcpsdk.Tool {
	return s.tools
}

// Call invokes a tool on the server. Tool-level failures (isError) surface as
// IsError on the result with a nil Go error; transport errors return non-nil.
//
// Call flow (D16, locked decisions 2-3): if a reconnect is in flight, block on
// its outcome future bounded by ctx; then snapshot the current SDK session
// under the mutex and dispatch on it WITHOUT holding the mutex, so concurrent
// calls run in parallel, a caller's ctx is always honoured, and Close or a
// reconnect swap never blocks behind a hung call (a swapped-out or closed SDK
// session just errors the in-flight call). On a classified transport error the
// call is NOT replayed: it returns a "disconnected, verify state" error and
// kicks a background reconnect (unless the consecutive-failure cap is already
// reached, in which case the server is unavailable and no worker spawns). The
// failure only counts against the session when the SDK session the call used is
// still current and the session is open; otherwise a concurrent call, reconnect
// or Close already handled it.
func (s *Session) Call(ctx context.Context, toolName string, args map[string]any) (*mcpsdk.CallToolResult, error) {
	if err := s.waitForReconnect(ctx); err != nil {
		return nil, err
	}

	s.mu.Lock()
	sdk := s.sdk
	s.mu.Unlock()

	result, err := sdk.CallTool(ctx, &mcpsdk.CallToolParams{Name: toolName, Arguments: args})
	if err == nil {
		return result, nil
	}
	if !isTransportError(err) {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	disconnected := fmt.Errorf("mcp server %q disconnected; the call may or may not have been applied, verify state before retrying: %w", s.name, err)
	if s.closed || s.sdk != sdk {
		return nil, disconnected
	}
	if s.consecutiveFailures >= maxReconnectAttempts {
		// Cap already reached: the server is unavailable; never spawn
		// another worker.
		return nil, fmt.Errorf("mcp server %q unavailable after %d consecutive failed reconnect attempts; last failure: %w", s.name, maxReconnectAttempts, err)
	}
	if attempt := s.beginReconnectLocked(); attempt != nil {
		go s.reconnectWorker(attempt)
	}
	return nil, disconnected
}

// Close shuts the current SDK session down. For stdio transport, it reaps the
// server process and, on Windows, releases its process tree and the command's
// resources only once that reap completes. Safe to call concurrently with Call
// and reconnect swaps.
func (s *Session) Close() error {
	s.mu.Lock()
	s.closed = true
	sdk := s.sdk
	s.mu.Unlock()
	return sdk.Close()
}
