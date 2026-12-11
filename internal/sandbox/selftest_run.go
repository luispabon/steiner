package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

const (
	// selftestRunDeadline bounds one plain self-test launch as startup sees it;
	// an earlier caller deadline wins. It matches the fixture and Bash probe
	// bounds.
	selftestRunDeadline = 20 * time.Second
	// selftestRunDrainDelay is both the wrapped command's WaitDelay and the
	// grace startup gives an owner that is still settling a timed-out launch.
	selftestRunDrainDelay = time.Second
)

// selftestRunResult is one plain launch's outcome. It is published on a
// buffered channel only after the owner released the wrapped command, so an
// early caller never observes or races a still-owned buffer.
type selftestRunResult struct {
	stdout string
	stderr string
	err    error
}

// execute wraps cmd for one policy mode and runs it under a per-attempt
// deadline. One owner goroutine holds d.run, the bounded output buffers, the
// only Wait and the wrapped command's policy release; it publishes an immutable
// result only after that release. If the deadline or the caller ends first, the
// caller waits at most selftestRunDrainDelay for the owner and then fails closed
// with the context error without touching buffers the owner still owns. The
// owner keeps the seal released later, and deferred MXC teardown waits for it.
func (d selftestDeps) execute(ctx context.Context, s *Sandbox, cmd *exec.Cmd, readOnly bool) (string, string, error) {
	stdout := &selftestBuffer{limit: selftestOutputLimit}
	stderr := &selftestBuffer{limit: selftestOutputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	wrapped, err := d.wrap(cmd, readOnly)
	if err != nil {
		return stdout.String(), stderr.String(), err
	}
	// WaitDelay bounds only the inherited-pipe drain once the process exits; it
	// does not bound Process.Wait, Start or a failed kill.
	wrapped.WaitDelay = d.runDrain

	runCtx, cancel := context.WithTimeout(ctx, d.runTimeout)
	defer cancel()
	done := make(chan selftestRunResult, 1)
	go func() {
		runErr := d.run(runCtx, wrapped)
		s.ReleaseCommandResources(wrapped)
		done <- selftestRunResult{stdout: stdout.String(), stderr: stderr.String(), err: runErr}
	}()

	select {
	case result := <-done:
		// A completion that races an observed deadline or cancellation is not a
		// natural exit, so it must never qualify the DLL-init retry.
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return result.stdout, result.stderr, ctxErr
		}
		return result.stdout, result.stderr, result.err
	case <-runCtx.Done():
		select {
		case result := <-done:
			return result.stdout, result.stderr, runCtx.Err()
		case <-time.After(d.runDrain):
			return "", "", runCtx.Err()
		}
	}
}

// runSelftestCommand starts cmd and waits for it once, killing it when ctx ends.
// The context bounds the caller's wait; WaitDelay set by the caller bounds only
// inherited-pipe drain. A meaningful kill error is kept with the context error
// once the runner settles.
func runSelftestCommand(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start self-test command: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		var killErr error
		if cmd.Process != nil {
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				killErr = err
			}
		}
		<-done
		return errors.Join(ctx.Err(), killErr)
	}
}
