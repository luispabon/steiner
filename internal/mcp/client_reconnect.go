package mcp

import (
	"context"
	"errors"
	"io"
	"os/exec"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// reconnectAttempt is one reconnect transition's publication state. Outcome is
// written under mu before done is closed, so a waiter released by the close
// reads this attempt's outcome and can never observe a later attempt's.
type reconnectAttempt struct {
	done    chan struct{} // closed when the attempt resolves
	outcome error         // non-nil when the attempt ended unavailable
	// begin is the attempt's reconnecting transition, sequenced by
	// beginReconnectLocked under mu and reported by the worker outside it.
	begin StatusReport
}

// waitForReconnect blocks on the in-flight reconnect attempt, bounded by ctx
// (locked decision 3). It returns nil when no reconnect is pending or the
// reconnect succeeded, the attempt's outcome when it ended unavailable, and
// ctx.Err() when the caller gave up first.
func (s *Session) waitForReconnect(ctx context.Context) error {
	s.mu.Lock()
	attempt := s.reconnect
	s.mu.Unlock()
	if attempt == nil {
		return nil
	}
	return waitReconnectAttempt(ctx, attempt)
}

// waitReconnectAttempt blocks on one attempt's outcome future, bounded by ctx.
// The attempt publishes its outcome before closing done, so the channel close
// happens-before the receive here: a released waiter observes its own attempt's
// outcome even after the next attempt started, without taking the mutex. A
// cancelled ctx returns ctx.Err() and leaves the attempt untouched.
func waitReconnectAttempt(ctx context.Context, attempt *reconnectAttempt) error {
	select {
	case <-attempt.done:
		return attempt.outcome
	case <-ctx.Done():
		return ctx.Err()
	}
}

// beginReconnectLocked starts a reconnect transition unless one is already
// running or the consecutive-failure cap was reached (locked decision 2).
// Callers must hold mu. It returns the transition, whose future is also the
// ownership token for resolving it: the worker started with that attempt is the
// only one allowed to publish it (D16: the failed call is never replayed). A nil
// return means no transition started and no worker should run. The attempt's
// reconnecting report is sequenced here, in transition order, and reported by
// the worker outside the lock.
func (s *Session) beginReconnectLocked() *reconnectAttempt {
	if s.reconnect != nil {
		return nil
	}
	if s.consecutiveFailures >= maxReconnectAttempts {
		return nil // cap reached: server unavailable, no further workers
	}
	s.reconnect = &reconnectAttempt{
		done:  make(chan struct{}),
		begin: s.nextStatusLocked(ServerStatusReconnecting, nil),
	}
	return s.reconnect
}

// ownsReconnectLocked reports whether attempt is the in-flight reconnect
// transition. Callers must hold mu. Resolution is token-checked so a duplicate,
// superseded, or stale resolution can never publish an outcome for, or close the
// future of, a transition it did not begin.
func (s *Session) ownsReconnectLocked(attempt *reconnectAttempt) bool {
	return s.reconnect == attempt
}

// resolveReconnect publishes an attempt's outcome: recording it on the attempt,
// ending the in-flight transition, sequencing the terminal report, and closing
// the future happen in one critical section, so a waiter released by the close
// always observes this attempt's outcome. A token that no longer owns the
// transition is a no-op. Must not be called with the session mutex held, so
// status reporting stays outside the lock.
func (s *Session) resolveReconnect(attempt *reconnectAttempt, outcome error, status ServerStatus) {
	s.mu.Lock()
	if !s.ownsReconnectLocked(attempt) {
		s.mu.Unlock()
		return
	}
	s.reconnect = nil
	attempt.outcome = outcome
	report := s.nextStatusLocked(status, outcome)
	close(attempt.done)
	s.mu.Unlock()
	s.reportStatus(report)
}

// nextStatusLocked records one status transition and returns its report.
// Callers must hold mu. Assigning the sequence inside the lock orders the
// reports by the transitions they describe, not by when a slow callback
// delivers them.
func (s *Session) nextStatusLocked(status ServerStatus, err error) StatusReport {
	s.statusSeq++
	return StatusReport{Seq: s.statusSeq, Status: status, Err: err}
}

// commitReconnect adopts the freshly connected session of the attempt that began
// with attempt as its token. The SDK swap, the sequencing of the connected
// report, and the publication of the successful outcome happen in one critical
// section, so callers released by the closed future and Call snapshots taken
// afterwards both see the new session; the replaced session is returned for the
// caller to close outside the lock, and so is the connected report, which the
// caller delivers outside the lock. It reports committed=false when the manager
// context is cancelled, the session was closed, or attempt no longer owns the
// transition, leaving the live session, failure cap, and future untouched; the
// caller then closes next and resolves the abort through resolveReconnect.
func (s *Session) commitReconnect(attempt *reconnectAttempt, next *mcpsdk.ClientSession, cmd *exec.Cmd) (old *mcpsdk.ClientSession, report StatusReport, committed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.managerCtx.Err() != nil || s.closed || !s.ownsReconnectLocked(attempt) {
		return nil, StatusReport{}, false
	}
	old = s.sdk
	s.sdk = next
	s.cmd = cmd
	s.protocolVersion = next.InitializeResult().ProtocolVersion
	s.consecutiveFailures = 0 // a successful reconnect resets the cap
	s.reconnect = nil
	report = s.nextStatusLocked(ServerStatusConnected, nil)
	close(attempt.done)
	return old, report, true
}

// reportStatus forwards a reconnect status transition to the owner, if any. It
// must be called without the session mutex held.
func (s *Session) reportStatus(report StatusReport) {
	if s.onStatus != nil {
		s.onStatus(report)
	}
}

// closeOldSession closes a replaced SDK session in the background so the swap
// never blocks on teardown of a dead server; the SDK's Close is internally
// bounded (5s process-reap wait) so the goroutine cannot hang forever.
func closeOldSession(old *mcpsdk.ClientSession) {
	go func() {
		_ = old.Close()
	}()
}

// isTransportError reports whether err indicates the transport to the MCP
// server broke, as opposed to a tool-level, application, or context error.
// JSON-RPC application errors and context.Canceled/DeadlineExceeded are NOT
// transport errors; a server that died mid-call surfaces ErrConnectionClosed
// (with the underlying io error), and an HTTP session loss surfaces
// ErrSessionMissing.
func isTransportError(err error) bool {
	return errors.Is(err, mcpsdk.ErrConnectionClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, mcpsdk.ErrSessionMissing)
}
