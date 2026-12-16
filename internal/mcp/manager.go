package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// WrapFn wraps a server command before launch, e.g. inside the sandbox.
//
// extraEnv carries the server's configured env entries as KEY=VALUE pairs in
// sorted key order. It is a separate argument because a wrapper that owns the
// child environment (the sandbox) places it itself, after its own filtering;
// the Env of the command the wrapper returns is then authoritative and is used
// verbatim. A wrapper that leaves extraEnv out of the returned Env drops those
// entries from the child.
type WrapFn func(cmd *exec.Cmd, extraEnv []string) (*exec.Cmd, error)

// ReleaseFn releases resources owned by a wrapped server command.
type ReleaseFn func(*exec.Cmd)

// shutdownGrace bounds how long Close waits for each session to tear down. It
// must exceed the stdio transport's TerminateDuration (5s) plus a margin, so a
// server that needs the full SIGTERM wait still finishes inside the grace;
// servers whose process group the shutdown SIGKILLed finish far sooner.
const shutdownGrace = 10 * time.Second

// Manager owns the MCP server sessions for one steiner session.
type Manager struct {
	mu       sync.Mutex
	sessions []*Session
	defs     []tool.ToolDef
	states   []ServerState
	planMode bool
	approver tool.ApprovalResponder

	// statusSeqs is the highest reconnect status sequence applied per server
	// name. One session owns each server for the manager's lifetime, so its
	// per-session sequence orders that server's reports.
	statusSeqs map[string]uint64

	ctx    context.Context
	cancel context.CancelFunc

	initOnce  sync.Once
	initDone  chan struct{}
	connectWG sync.WaitGroup

	// closeOnce serialises Close: the first call runs the shutdown, later
	// calls (concurrent or repeated) return its result.
	closeOnce sync.Once
	closeErr  error

	// closed is set under mu when shutdown starts. It gates status reports that
	// would claim a live session after Close.
	closed bool
}

// syncWriter serialises writes from the per-process stderr copier goroutines
// that exec starts, so one shared writer can back every connected server.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// connectServerParams groups connectServer's parameters.
type connectServerParams struct {
	spec          ServerSpec
	srv           config.MCPServerConfig
	transport     string
	limits        config.LimitsConfig
	wrap          WrapFn
	release       ReleaseFn
	warnFn        func(string)
	infoFn        func(string)
	stderr        io.Writer
	onStateChange func()
}

// connectServer runs one server's connection attempt: handshake, tool list,
// and def creation, all bounded by the server's ConnectTimeout, then records
// the final state under the manager mutex and reports the transition. limits is
// captured into each tool definition so per-call output bounds and timeouts
// apply (D19).
func (m *Manager) connectServer(p connectServerParams) {
	defer m.connectWG.Done()

	timeout := time.Duration(p.srv.ConnectTimeout.Duration())
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	// ConnectSession applies the per-server timeout to the handshake and tool
	// list internally. The manager's context is passed through, not the
	// timeout-bounded one, because the stdio transport binds the server process
	// to the context it was started with: cancelling it after a successful
	// connect would kill the session.
	session, err := connectSession(m.ctx, p.spec, p.wrap, SessionOptions{
		Release:    p.release,
		Stderr:     p.stderr,
		Timeout:    timeout,
		ManagerCtx: m.ctx,
		OnStatus: func(report StatusReport) {
			// Reconnect lifecycle: connected→reconnecting→connected/unavailable.
			// Runs on the session's reconnect worker goroutine, outside the session
			// mutex; updateServerStatus drops a report that a newer transition
			// already superseded.
			m.updateServerStatus(p.spec.Name, report, p.onStateChange)
		},
	})
	if err != nil {
		p.warnFn(fmt.Sprintf("MCP server %q failed to connect: %v", p.spec.Name, err))
		m.setServerState(ServerState{Name: p.spec.Name, Status: ServerStatusFailed, Transport: p.transport, Err: err.Error()})
		p.onStateChange()
		return
	}

	// A successful connect is informational, not a warning.
	p.infoFn(fmt.Sprintf("MCP server %q connected (protocol %s, %d tools)", p.spec.Name, session.ProtocolVersion(), len(session.Tools())))

	// Publish the session, its tool defs, and the connected state in one
	// critical section guarded by the manager context (Close cancels it under
	// the same lock): a dial that completed concurrently with Close must not
	// swap a new session into a closing manager. The fresh process is bound to
	// the cancelled manager context, so it is already being killed; close the
	// handle so it cannot leak. Deny servers still connect (their state stays
	// visible) but register no tools.
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		_ = session.Close() // best-effort teardown of a session born during Close
		return
	}
	m.registerConnectedToolsLocked(p, session)
	m.mu.Unlock()
	p.onStateChange()
}

// registerConnectedToolsLocked publishes a connected session, registers its
// tool definitions, and records the connected state. Callers must hold m.mu.
func (m *Manager) registerConnectedToolsLocked(p connectServerParams, session *Session) {
	var toolNames []string
	var advertisedTools []AdvertisedTool
	if p.srv.Approval == "deny" {
		// Denial is final (D4): connect and discover, but register no tools
		// and record every advertised tool as denied in advertised order.
		for _, t := range session.Tools() {
			advertisedTools = append(advertisedTools, AdvertisedTool{Name: t.Name, Outcome: ToolDenied})
		}
	} else {
		var passing []*mcpsdk.Tool
		advertisedTools, passing = filterTools(session.Tools(), p.srv, p.spec.Name, p.warnFn)
		for _, t := range passing {
			if size, tooLarge := schemaTooLarge(t.InputSchema); tooLarge {
				p.warnFn(fmt.Sprintf("MCP server %q tool %q skipped: input schema is %d bytes (limit %d) or unmarshalable", p.spec.Name, t.Name, size, maxInputSchemaBytes))
				continue
			}
			def := mcpToolDef(session, t, func() tool.ApprovalResponder { return m.currentApprover() }, m.currentPlanMode, p.srv, p.limits)
			m.defs = append(m.defs, def)
			toolNames = append(toolNames, t.Name)
		}
	}
	m.sessions = append(m.sessions, session)
	m.setServerStateLocked(ServerState{
		Name:            p.spec.Name,
		Status:          ServerStatusConnected,
		Transport:       p.transport,
		Tools:           toolNames,
		AdvertisedTools: advertisedTools,
		ProtocolVersion: session.ProtocolVersion(),
	})
}

// updateServerStatus applies one reconnect status report in place, preserving
// the server's other state fields (tools, protocol version, transport). Reports
// are delivered outside the session mutex, so a slow one can arrive after a
// newer transition already landed: anything not newer than the highest sequence
// applied for that server is dropped. A connected or reconnecting report that
// arrives once shutdown has started is dropped too, even when its sequence is the
// newest available: a stopped manager never has a live server again, and an
// attempt can commit just before shutdown and deliver its report just after. The
// unavailable abort of an in-flight attempt still publishes. onStateChange fires
// only when the status actually changed, so repeated reports of the same status
// emit nothing; a same-status report still advances the sequence.
func (m *Manager) updateServerStatus(name string, report StatusReport, onStateChange func()) {
	m.mu.Lock()
	if m.statusSeqs == nil {
		m.statusSeqs = make(map[string]uint64)
	}
	if report.Seq <= m.statusSeqs[name] {
		m.mu.Unlock()
		return
	}
	if m.stoppingLocked() && (report.Status == ServerStatusConnected || report.Status == ServerStatusReconnecting) {
		m.mu.Unlock()
		return
	}
	m.statusSeqs[name] = report.Seq
	for i := range m.states {
		if m.states[i].Name == name {
			if m.states[i].Status == report.Status {
				m.mu.Unlock()
				return
			}
			m.states[i].Status = report.Status
			m.states[i].Err = ""
			if report.Err != nil {
				m.states[i].Err = report.Err.Error()
			}
			m.mu.Unlock()
			onStateChange()
			return
		}
	}
	m.mu.Unlock()
}

// stoppingLocked reports whether the manager is shutting down: Close has started,
// or the caller context Connect derives the manager context from is cancelled.
// That parent can be cancelled without Close, and every session, reconnect
// worker, and stdio process is bound to it, so no server can become live again.
// m.ctx is never nil on a manager that owns sessions. Callers must hold mu.
func (m *Manager) stoppingLocked() bool {
	return m.closed || m.ctx.Err() != nil
}

// setServerState records s under the manager mutex, replacing any earlier
// entry for the same server name.
func (m *Manager) setServerState(s ServerState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setServerStateLocked(s)
}

// setServerStateLocked records s, replacing any earlier entry for the same
// server name. Callers must hold m.mu.
func (m *Manager) setServerStateLocked(s ServerState) {
	for i := range m.states {
		if m.states[i].Name == s.Name {
			m.states[i] = s
			return
		}
	}
	m.states = append(m.states, s)
}

// currentApprover returns the manager's current approver under the mutex.
func (m *Manager) currentApprover() tool.ApprovalResponder {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.approver
}

// currentPlanMode returns the manager's current plan mode under the mutex.
func (m *Manager) currentPlanMode() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.planMode
}

// WaitInit blocks until every enabled server has resolved to connected or
// failed, or until ctx is done. It is idempotent and safe to call from
// multiple goroutines: the first call arms the done channel, later calls just
// wait on it. Safe to call on a nil Manager.
func (m *Manager) WaitInit(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.initOnce.Do(func() {
		go func() {
			m.connectWG.Wait()
			close(m.initDone)
		}()
	})
	select {
	case <-m.initDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ToolDefs returns the registry definitions for every connected server.
// It is idempotent and performs no I/O: the tool list is frozen at connect
// time, so callers may rebuild the registry any number of times. Safe to call
// on a nil Manager.
func (m *Manager) ToolDefs() []tool.ToolDef {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.defs
}

// ServerStates returns a deep copy of the live state for every configured
// server, in sorted name order. Enabled servers appear as connecting while
// their attempt is in flight and resolve to connected or failed. Safe to call
// on a nil Manager.
func (m *Manager) ServerStates() []ServerState {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ServerState, len(m.states))
	for i, s := range m.states {
		out[i] = s
		out[i].Tools = append([]string(nil), s.Tools...)
		out[i].AdvertisedTools = append([]AdvertisedTool(nil), s.AdvertisedTools...)
	}
	return out
}

// UpdateApprover sets the approver that MCP tool handlers resolve lazily at
// call time. Call this after the approver becomes available (e.g. after
// interactive session construction) so MCP tools can be invoked; definitions
// created at connect time pick it up without rebuilding. Safe to call with
// nil.
func (m *Manager) UpdateApprover(approver tool.ApprovalResponder) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.approver = approver
	m.mu.Unlock()
}

// UpdatePlanMode sets the plan mode read by the handler closures at call
// time. Tool definitions are not rebuilt: each handler resolves the current
// mode through currentPlanMode, which takes the manager mutex, so a mode switch
// may run concurrently with tool calls. Safe to call with nil.
func (m *Manager) UpdatePlanMode(planMode bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.planMode = planMode
	m.mu.Unlock()
}

// Close terminates every connected server and cancels in-flight connects. It
// cancels the manager context first so connect goroutines, reconnect workers,
// and their bound stdio process groups observe the shutdown, then closes each
// session concurrently bounded by shutdownGrace. Expected shutdown errors
// (io.EOF, context.Canceled, reaped "signal: killed" processes, the Windows
// forced-termination exit status) are filtered; unexpected ones, including a
// server that exited with any other status, are joined. Close is idempotent and
// safe to call on a nil Manager.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		m.closeErr = m.close()
	})
	return m.closeErr
}

// close runs the actual shutdown once. The closed gate is set under the manager
// mutex before anything else, so a status report already in flight cannot claim
// a live session once shutdown has started; the manager context is then
// cancelled before any session is closed, so every stdio process group bound to
// it is SIGKILLed immediately (on Windows, its Job Object is terminated with
// forcedShutdownExitCode) and a server that ignores SIGTERM cannot stall the
// shutdown. A connect goroutine whose dial completed concurrently is rejected by
// the generation guard in connectServer.
func (m *Manager) close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()

	m.mu.Lock()
	sessions := append([]*Session(nil), m.sessions...)
	m.mu.Unlock()

	// The shutdown context is derived from a detached manager context: the
	// manager context itself is already cancelled, so WithoutCancel gives the
	// per-session closes a fresh deadline to race. One stuck server therefore
	// cannot stall the rest, and Close never waits beyond shutdownGrace.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(m.ctx), shutdownGrace)
	defer shutdownCancel()

	errCh := make(chan error, len(sessions))
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(s *Session) {
			defer wg.Done()
			done := make(chan error, 1)
			go func() { done <- s.Close() }()
			select {
			case err := <-done:
				errCh <- err
			case <-shutdownCtx.Done():
				// The session did not finish within the grace; stop waiting for
				// it (its goroutine keeps tearing down in the background).
				errCh <- shutdownCtx.Err()
			}
		}(s)
	}
	wg.Wait()
	close(errCh)

	var unexpected []error
	for err := range errCh {
		if isExpectedShutdownErr(err) {
			continue
		}
		unexpected = append(unexpected, err)
	}
	switch len(unexpected) {
	case 0:
		return nil
	case 1:
		return unexpected[0]
	default:
		return errors.Join(unexpected...)
	}
}

// isExpectedShutdownErr reports whether err is a normal shutdown outcome:
// io.EOF from a server that exited on stdin close, context.Canceled from the
// cancelled manager context, "signal: killed" from reaping a process group
// the shutdown SIGKILLed (exec.Cmd WaitError), os.ErrProcessDone / a Unix
// "no such process" from exec.Cmd.Cancel racing a process that exited on its
// own during concurrent shutdown, or the Windows Job Object forced-termination
// exit status.
// A reachable typed process exit decides first: any *exec.ExitError the error
// exposes, directly, through its own As method, or along single Unwrap links,
// must itself be an expected status (SIGKILL on Unix, the Job Object sentinel
// on Windows), so a wrapper's Is, As, or text cannot hide a reachable exit
// status 1 or crash. The remaining checks read the whole chain, and any join
// reachable through single Unwrap links must have every branch accepted too.
// An exit error that is not reachable (held privately, or kept only as text
// through a %v verb) is invisible to the veto, and a non-process outcome under
// a marker wrapper keeps that whole-chain classification.
func isExpectedShutdownErr(err error) bool {
	if err == nil {
		return true
	}
	if !chainExitErrsAll(err, isShutdownExitStatus) {
		return false
	}
	expected := errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) || errors.Is(err, os.ErrProcessDone) ||
		isForcedTerminationErr(err) ||
		strings.Contains(err.Error(), "signal: killed") || isNoSuchProcessErr(err)
	return expected && joinBranchesAll(err, isExpectedShutdownErr)
}
