package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestSelftestRunHelperProcess is the child used by the runner tests. With no
// role it does nothing; the other roles give the parent a real process that
// exits, one that outlives it holding the output pipe, and one that never
// finishes on its own.
func TestSelftestRunHelperProcess(t *testing.T) {
	switch os.Getenv("SANDBOX_SELFTEST_RUN_HELPER") {
	case "sleep":
		time.Sleep(10 * time.Second)
	case "descendant":
		time.Sleep(time.Second)
	case "parent":
		descendant := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestSelftestRunHelperProcess$")
		descendant.Env = append(os.Environ(), "SANDBOX_SELFTEST_RUN_HELPER=descendant")
		descendant.Stdout = os.Stdout
		descendant.Stderr = os.Stderr
		if err := descendant.Start(); err != nil {
			t.Fatalf("start descendant: %v", err)
		}
	}
}

// TestSelftestExecuteBoundsStalledOwner proves startup stops waiting after the
// deadline plus the drain grace even when the runner never settles, does not
// read the still-owned buffers, and leaves the policy release to the owner.
func TestSelftestExecuteBoundsStalledOwner(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.releaseCh = make(chan struct{}, 1)
	deps := h.deps()
	deps.runTimeout = 25 * time.Millisecond
	deps.runDrain = 25 * time.Millisecond
	deps = deps.withDefaults(h.sbx)
	blocked := make(chan struct{})
	deps.run = func(_ context.Context, cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, "partial\n")
		<-blocked
		return context.DeadlineExceeded
	}
	var wrapped *exec.Cmd
	deps.wrap = wrappingRecorder(h, &wrapped)

	start := time.Now()
	stdout, stderr, err := deps.execute(t.Context(), h.sbx, selftestBashCommand(h.bashPath()), false)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("execute() took %s, want the deadline plus drain grace", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("execute() error = %v, want context.DeadlineExceeded", err)
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("execute() returned %q/%q, want no buffers the owner still owns", stdout, stderr)
	}
	if wrapped == nil || wrapped.WaitDelay != deps.runDrain {
		t.Fatalf("wrapped WaitDelay = %v, want %s", wrapped, deps.runDrain)
	}
	if h.released != 0 {
		t.Fatalf("released = %d before the owner settled, want 0", h.released)
	}

	close(blocked)
	select {
	case <-h.releaseCh:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner never released the policy after settling")
	}
	if h.released != 1 {
		t.Fatalf("released = %d after the owner settled, want 1", h.released)
	}
}

// TestSelftestExecuteSettlesWithinGrace checks that an owner that reacts to the
// deadline keeps its buffers readable and releases before the caller returns.
func TestSelftestExecuteSettlesWithinGrace(t *testing.T) {
	h := newEnforcementTestHarness(t)
	deps := h.deps()
	deps.runTimeout = 20 * time.Millisecond
	deps.runDrain = time.Second
	deps = deps.withDefaults(h.sbx)
	deps.run = func(ctx context.Context, cmd *exec.Cmd) error {
		<-ctx.Done()
		_, _ = io.WriteString(cmd.Stderr, "settled\n")
		return ctx.Err()
	}

	stdout, stderr, err := deps.execute(t.Context(), h.sbx, selftestBashCommand(h.bashPath()), false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("execute() error = %v, want context.DeadlineExceeded", err)
	}
	if stdout != "" || stderr != "settled\n" {
		t.Fatalf("execute() returned %q/%q, want the settled buffers", stdout, stderr)
	}
	if h.released != 1 || h.released != h.wrapped {
		t.Fatalf("released = %d, wrapped = %d, want one release before return", h.released, h.wrapped)
	}
}

// TestSelftestRunDrainsInheritedPipesWithWaitDelay proves the wrapped command's
// WaitDelay turns an inherited-pipe hold into a bounded failure instead of a
// hang. It does not claim to bound Process.Wait itself.
func TestSelftestRunDrainsInheritedPipesWithWaitDelay(t *testing.T) {
	var output selftestBuffer
	cmd := helperCommand("parent")
	cmd.Stdout = &output
	cmd.Stderr = &output
	cmd.WaitDelay = 100 * time.Millisecond

	start := time.Now()
	err := runSelftestCommand(context.Background(), cmd)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("runSelftestCommand() took %s, want WaitDelay to end it", elapsed)
	}
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("runSelftestCommand() error = %v, want exec.ErrWaitDelay", err)
	}
}

// TestSelftestRunCancellationKillsAndWaitsOnce checks the runner's own kill and
// settled wait: a process that never finishes is killed and the context error
// is returned.
func TestSelftestRunCancellationKillsAndWaitsOnce(t *testing.T) {
	cmd := helperCommand("sleep")
	cmd.WaitDelay = time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := runSelftestCommand(ctx, cmd)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("runSelftestCommand() took %s, want the kill and wait to settle", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runSelftestCommand() error = %v, want context.DeadlineExceeded", err)
	}
}

// TestSelftestExecuteHoldsResultBehindBlockedRelease proves a completed run is
// not published while its policy release is blocked: the caller still returns on
// the deadline plus grace, the buffers stay private, and a later release
// finishes exactly once.
func TestSelftestExecuteHoldsResultBehindBlockedRelease(t *testing.T) {
	h := newEnforcementTestHarness(t)
	deps := h.deps()
	deps.runTimeout = 20 * time.Millisecond
	deps.runDrain = 30 * time.Millisecond
	deps = deps.withDefaults(h.sbx)
	deps.run = func(_ context.Context, cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, "done\n")
		return nil
	}
	releaseBlock := make(chan struct{})
	releaseEntered := make(chan struct{})
	releaseDone := make(chan struct{})
	released := 0
	var wrapped *exec.Cmd
	base := h.wrap
	deps.wrap = func(cmd *exec.Cmd, readOnly bool) (*exec.Cmd, error) {
		result, err := base(cmd, readOnly)
		if err != nil {
			return nil, err
		}
		wrapped = result
		h.sbx.trackMXCRelease(result, func() error {
			close(releaseEntered)
			<-releaseBlock
			released++
			close(releaseDone)
			return nil
		})
		return result, nil
	}

	start := time.Now()
	stdout, stderr, err := deps.execute(t.Context(), h.sbx, selftestBashCommand(h.bashPath()), false)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("execute() took %s, want the deadline plus grace", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("execute() error = %v, want context.DeadlineExceeded", err)
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("execute() returned %q/%q, want the result held behind the release", stdout, stderr)
	}
	select {
	case <-releaseEntered:
	default:
		t.Fatal("execute() returned before the owner entered the blocked release")
	}
	select {
	case <-releaseDone:
		t.Fatal("the release finished before the test unblocked it")
	default:
	}

	close(releaseBlock)
	select {
	case <-releaseDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner never finished the blocked release")
	}
	if released != 1 {
		t.Fatalf("released = %d after the release finished, want 1", released)
	}
	h.sbx.ReleaseCommandResources(wrapped)
	if released != 1 {
		t.Fatalf("released = %d after a repeated release, want exactly 1", released)
	}
}

func helperCommand(role string) *exec.Cmd {
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestSelftestRunHelperProcess$")
	cmd.Env = append(os.Environ(), "SANDBOX_SELFTEST_RUN_HELPER="+role)
	return cmd
}

// wrappingRecorder records the wrapped command the runner receives.
func wrappingRecorder(h *enforcementTestHarness, wrapped **exec.Cmd) func(*exec.Cmd, bool) (*exec.Cmd, error) {
	base := h.wrap
	return func(cmd *exec.Cmd, readOnly bool) (*exec.Cmd, error) {
		result, err := base(cmd, readOnly)
		*wrapped = result
		return result, err
	}
}
