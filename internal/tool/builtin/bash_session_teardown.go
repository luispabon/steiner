// Adapted from github.com/deepnoodle-ai/dive (MIT License)
package builtin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"
	"time"
)

// expireOwnedCapturesLocked stops the bounded failure window: the shell's Wait
// is snapshotted, the read ends this session owns are closed and the captures
// still draining are joined. The lock must be held.
func (s *BashSession) expireOwnedCapturesLocked(captures *sync.WaitGroup) {
	s.expireWaitLocked()
	s.closeStreamsLocked()
	joinCaptureGoroutines(captures, bashProcessGrace)
}

// expireWaitLocked records that the bounded window ended before the shell's
// Wait did, so teardown does not read a later natural exit as the call's own
// evidence. The lock must be held.
func (s *BashSession) expireWaitLocked() {
	if !s.waitOwner.finished() {
		s.exitGraceExpired = true
	}
}

// awaitNaturalExit gives the shell a short bounded grace to exit on its own
// after a failed initial write, so teardown collects its natural status instead
// of killing it. A context that is already done returns at once.
func (s *BashSession) awaitNaturalExit(ctx context.Context) {
	owner := s.waitOwner
	if owner == nil || owner.finished() {
		return
	}
	timer := time.NewTimer(bashProcessGrace)
	defer timer.Stop()
	select {
	case <-owner.done:
	case <-ctx.Done():
	case <-timer.C:
		s.expireWaitLocked()
	}
}

// Restart kills and restarts the bash process, clearing all session state.
func (s *BashSession) Restart(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restartLocked(ctx)
}

// restartAfterCancel restarts the session with the lock already held after
// ctx was cancelled mid-command, so a dead session doesn't linger unusable.
// Best-effort: logs a warning rather than surfacing the restart failure,
// since the caller already has a cancellation error to return.
func (s *BashSession) restartAfterCancel(ctx context.Context) {
	if err := s.restartLocked(ctx); err != nil {
		slog.Warn("restart bash session", "error", err)
	}
}

// restartLocked performs the restart with the lock already held.
func (s *BashSession) restartLocked(_ context.Context) error {
	if s.cmd != nil {
		_ = s.stopLocked()
		if err := s.closeBashTree(); err != nil {
			slog.Warn("bash session: close process tree", "error", err)
		}
		s.releaseHeldCommandResources()
		s.closeStreamsLocked()
	}
	s.cmd = nil
	s.stdin = nil
	s.stdoutR = nil
	s.stderrR = nil
	s.started = false

	if s.ownStreams {
		// A Windows sandboxed call never launches a replacement shell; the
		// call ends and the next one starts a fresh session.
		return nil
	}
	return s.launchLocked(bashLaunchRestart)
}

// Close shuts down the bash process. Later calls have nothing left to close.
func (s *BashSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started || s.cmd == nil {
		return s.closeBashTree()
	}

	err := s.stopLocked()
	treeErr := s.closeBashTree()
	s.releaseHeldCommandResources()
	s.closeStreamsLocked()
	s.started = false
	s.cmd = nil
	s.stdin = nil
	s.stdoutR = nil
	s.stderrR = nil

	if treeErr != nil {
		return fmt.Errorf("bash session: close process tree: %w", treeErr)
	}
	// Ignore "signal: killed" because it is expected from our Kill call.
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil
		}
		return fmt.Errorf("bash session: close: %w", err)
	}
	return nil
}

// stopLocked stops the shell and returns Wait's error. A session that owns its
// streams collects the single Wait owner rather than waiting twice, and leaves
// a shell that already exited alone so its natural status survives. The lock
// must be held.
func (s *BashSession) stopLocked() error {
	_ = s.stdin.Close()
	owner := s.waitOwner
	if owner == nil {
		killBashProcess(s.cmd, s.tree)
		return s.cmd.Wait()
	}
	s.waitOwner = nil
	// A natural status only counts when the call's bounded window was still
	// observing it; an expired window is not evidence of a startup exit.
	if owner.finished() && !s.exitGraceExpired {
		s.shellNatural = true
	} else {
		if !owner.finished() {
			killBashProcess(s.cmd, s.tree)
		}
		s.shellNatural = false
	}
	<-owner.done
	s.shellStatus, s.shellStatusKnown = owner.status, owner.known
	return owner.err
}

// closeStreamsLocked closes the read ends the session owns. Closing them
// unblocks captures whose writers are descendants that outlive the shell. The
// lock must be held.
func (s *BashSession) closeStreamsLocked() {
	if s.stdoutFile != nil {
		_ = s.stdoutFile.Close()
		s.stdoutFile = nil
	}
	if s.stderrFile != nil {
		_ = s.stderrFile.Close()
		s.stderrFile = nil
	}
}

// bashWaitResult is the outcome of the session's single Wait owner. The fields
// are written before done closes and read only after it, so no lock is needed.
type bashWaitResult struct {
	done   chan struct{}
	err    error
	status int
	known  bool
}

// finished reports whether the owner has published its result.
func (w *bashWaitResult) finished() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// startBashWait reaps cmd asynchronously so the shell's exit status is observed
// independently of its streams, and teardown collects that same result instead
// of waiting again.
func startBashWait(cmd *exec.Cmd) *bashWaitResult {
	w := &bashWaitResult{done: make(chan struct{})}
	go func() {
		w.err = cmd.Wait()
		if cmd.ProcessState != nil {
			w.status, w.known = cmd.ProcessState.ExitCode(), true
		}
		close(w.done)
	}()
	return w
}

// releaseHeldCommandResources invokes the release transferred at start, once
// the shell process has been reaped. The lock must be held.
func (s *BashSession) releaseHeldCommandResources() {
	release := s.releaseAfterWait
	s.releaseAfterWait = nil
	if release != nil {
		release()
	}
}

func (s *BashSession) closeBashTree() error {
	if s.tree == nil {
		return nil
	}
	err := s.tree.Close()
	s.tree = nil
	return err
}
