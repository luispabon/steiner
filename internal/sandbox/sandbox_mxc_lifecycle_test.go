package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// mxcLifecycleSession builds a session whose tmp dir lock and runtime holds are
// observable, so a teardown can be checked for retention and one-time closure.
func mxcLifecycleSession(t *testing.T) (*Sandbox, attachTestFiles, string) {
	t.Helper()
	s, _, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}
	return s, files, tmpDir
}

// barrierDeps returns the standard MXC wrap deps with EnsureTmp replaced by the
// caller's barrier or failure hook, which is where the wrap pauses after the
// runtime and tmp checks and before sealing.
func barrierDeps(f func(*Sandbox) (bool, error)) *mxcTestDeps {
	d := mxcTestModeDeps(mxcModeCase{})
	d.deps.EnsureTmp = f
	return d
}

// TestMXCWrapPausedAfterEnsureTmpBlocksCleanup proves that a Cleanup which
// starts while an admitted wrap is paused past its tmp check refuses, keeps the
// tmp dir and the runtime holds, and rejects new wraps; only the paused wrap's
// own failure may then perform the single deferred teardown.
func TestMXCWrapPausedAfterEnsureTmpBlocksCleanup(t *testing.T) {
	s, files, tmpDir := mxcLifecycleSession(t)
	// wrapDeadline bounds every wait on the paused wrap. It is generous enough
	// for a loaded host yet finite, so a regression reports instead of hanging.
	const wrapDeadline = 30 * time.Second
	entered := make(chan struct{})
	resume := make(chan struct{})
	var releaseOnce sync.Once
	// release resumes the paused hook exactly once, whether the resume is the
	// normal one, an early failure or the cleanup join.
	release := func() { releaseOnce.Do(func() { close(resume) }) }
	realRoot := s.root
	// MXC grants are Windows paths, so grant construction rejects a POSIX
	// session root before it reaches any grant entry. Only the grant step sees
	// the fixture root; the real root comes back before validation so the
	// deferred teardown still owns and removes the real tmp dir.
	grantRoot := realRoot
	if runtime.GOOS != "windows" {
		grantRoot = mxcWrapTestRoot
	}
	d := barrierDeps(func(*Sandbox) (bool, error) {
		close(entered)
		<-resume
		s.root = grantRoot
		return true, nil
	})
	// A read-only wrap reads the plan dirs after the pause and after it captures
	// the project root, so the hook below observes the resumed wrap at its grant
	// step, records that the tmp dir survived until then, restores the real root
	// for the rest of the wrap, and returns a plan dir that is not a Windows
	// absolute path, which fails that grant step the same way on every host.
	tmpDirAtGrants := false
	d.deps.PlanDirs = func(string) []string {
		s.root = realRoot
		_, statErr := os.Lstat(tmpDir)
		tmpDirAtGrants = statErr == nil
		return []string{"relative-plan-dir"}
	}
	type wrapResult struct {
		cmd *exec.Cmd
		err error
	}
	done := make(chan wrapResult, 1)
	finished := make(chan struct{})
	go func() {
		cmd, err := s.wrapMXCWith(exec.CommandContext(context.Background(), "bash"), true, nil, d.deps)
		done <- wrapResult{cmd: cmd, err: err}
		close(finished)
	}()
	// waitFinished reports whether the worker finished within the deadline.
	waitFinished := func(deadline time.Duration) bool {
		select {
		case <-finished:
			return true
		case <-time.After(deadline):
			return false
		}
	}
	// join records the one result of a finished worker. A wrap that
	// unexpectedly succeeded has handed its owner to a sealed policy, so
	// releasing it here keeps the single teardown reachable instead of
	// abandoning the owner.
	var (
		resumed  wrapResult
		received bool
	)
	join := func() wrapResult {
		if received {
			return resumed
		}
		resumed, received = <-done, true
		if resumed.err == nil && resumed.cmd != nil {
			s.ReleaseCommandResources(resumed.cmd)
		}
		return resumed
	}
	// This cleanup runs before the session's own cleanups, so the worker is
	// joined before the session resources it uses go away.
	t.Cleanup(func() {
		release()
		if !waitFinished(wrapDeadline) {
			t.Errorf("the paused wrap did not finish within %s of the resume", wrapDeadline)
			return
		}
		join()
	})

	select {
	case <-entered:
	case <-finished:
		release()
		t.Fatalf("the wrap returned %v before it paused at its tmp check", join().err)
	case <-time.After(wrapDeadline):
		release()
		t.Fatalf("the wrap did not pause at its tmp check within %s", wrapDeadline)
	}

	err := s.Cleanup()
	if !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("Cleanup while a wrap is admitted = %v, want ErrSandboxCleanup", err)
	}
	if _, statErr := os.Lstat(tmpDir); statErr != nil {
		t.Errorf("Cleanup removed the tmp dir an admitted wrap still needs: %v", statErr)
	}
	files.assertCloses(t, 0)
	if _, err := s.wrapMXCWith(exec.CommandContext(context.Background(), "bash"), false, nil, newMXCTestDeps().deps); !errors.Is(err, errSandboxClosed) {
		t.Errorf("wrap after Cleanup started = %v, want errSandboxClosed", err)
	}

	release()
	if !waitFinished(wrapDeadline) {
		t.Fatalf("the resumed wrap did not finish within %s", wrapDeadline)
	}
	resumedErr := join().err
	if resumedErr == nil {
		t.Fatal("the resumed wrap succeeded, want its grant failure")
	}
	if !strings.Contains(resumedErr.Error(), "mxc grants plan writable dir") {
		t.Errorf("the resumed wrap failed with %v, want its plan grant failure", resumedErr)
	}
	if !tmpDirAtGrants {
		t.Error("the resumed wrap reached its grants after the tmp dir it was admitted for was gone")
	}
	if d.sealCalls != 0 {
		t.Errorf("the failed resumed wrap sealed %d policies, want none", d.sealCalls)
	}
	files.assertCloses(t, 1)
	if _, statErr := os.Lstat(tmpDir); !os.IsNotExist(statErr) {
		t.Errorf("the last failed wrap did not tear the tmp dir down, stat error = %v", statErr)
	}
	s.tmpMu.Lock()
	owners, state := s.mxcOwners, s.mxcTeardown
	s.tmpMu.Unlock()
	if owners != 0 || state != mxcTeardownDone {
		t.Errorf("owner count/teardown state = %d/%v, want 0/done", owners, state)
	}
}

func TestMXCAdmittedWrapSurvivesCleanupUntilRelease(t *testing.T) {
	s := mxcTestSandbox()
	rt, files := attachTestRuntime(t.TempDir())
	s.mxc = rt
	entered := make(chan struct{})
	resume := make(chan struct{})
	d := barrierDeps(func(*Sandbox) (bool, error) {
		close(entered)
		<-resume
		return true, nil
	})
	type wrapResult struct {
		cmd *exec.Cmd
		err error
	}
	done := make(chan wrapResult, 1)
	go func() {
		wrapped, err := s.wrapMXCWith(exec.CommandContext(context.Background(), "bash"), false, nil, d.deps)
		done <- wrapResult{cmd: wrapped, err: err}
	}()
	<-entered

	if err := s.Cleanup(); !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("Cleanup while a wrap is admitted = %v, want ErrSandboxCleanup", err)
	}
	files.assertCloses(t, 0)

	close(resume)
	result := <-done
	if result.err != nil {
		t.Fatalf("the admitted wrap failed after cleanup began: %v", result.err)
	}
	if result.cmd == nil {
		t.Fatal("the admitted wrap returned no command")
	}
	files.assertCloses(t, 0)

	s.ReleaseCommandResources(result.cmd)
	if d.releases != 1 {
		t.Errorf("policy releases = %d, want 1", d.releases)
	}
	files.assertCloses(t, 1)
	if err := s.Cleanup(); err != nil {
		t.Errorf("Cleanup after the recorded teardown = %v, want the recorded nil", err)
	}
	files.assertCloses(t, 1)
}

func TestMXCReleasePausedKeepsOwnerUntilItReturns(t *testing.T) {
	s, files, tmpDir := mxcLifecycleSession(t)
	cmd := exec.CommandContext(context.Background(), "true")
	entered := make(chan struct{})
	resume := make(chan struct{})
	released := 0
	if _, err := s.admitMXC(); err != nil {
		t.Fatalf("admitMXC: %v", err)
	}
	s.trackMXCRelease(cmd, func() error {
		close(entered)
		<-resume
		released++
		return nil
	})
	done := make(chan struct{})
	go func() {
		s.ReleaseCommandResources(cmd)
		close(done)
	}()
	<-entered

	if err := s.Cleanup(); !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("Cleanup while a release is claimed = %v, want ErrSandboxCleanup", err)
	}
	if _, statErr := os.Lstat(tmpDir); statErr != nil {
		t.Errorf("Cleanup removed the tmp dir a release is still using: %v", statErr)
	}
	files.assertCloses(t, 0)

	s.ReleaseCommandResources(cmd)
	close(resume)
	<-done
	if released != 1 {
		t.Errorf("policy releases = %d, want 1", released)
	}
	files.assertCloses(t, 1)
	if _, statErr := os.Lstat(tmpDir); !os.IsNotExist(statErr) {
		t.Errorf("the completed release did not tear the tmp dir down, stat error = %v", statErr)
	}
	if err := s.Cleanup(); err != nil {
		t.Errorf("Cleanup after the recorded teardown = %v, want the recorded nil", err)
	}
}

func TestMXCReentrantCleanupFromWrapHookDefersTeardown(t *testing.T) {
	s, files, tmpDir := mxcLifecycleSession(t)
	var cleanupErr error
	d := barrierDeps(func(sb *Sandbox) (bool, error) {
		cleanupErr = sb.Cleanup()
		return true, errors.New("stop after reentrant cleanup")
	})

	_, err := s.wrapMXCWith(exec.CommandContext(context.Background(), "bash"), false, nil, d.deps)
	if err == nil {
		t.Fatal("the wrap succeeded, want its hook failure")
	}
	if !errors.Is(cleanupErr, ErrSandboxCleanup) {
		t.Errorf("reentrant Cleanup = %v, want ErrSandboxCleanup", cleanupErr)
	}
	files.assertCloses(t, 1)
	if _, statErr := os.Lstat(tmpDir); !os.IsNotExist(statErr) {
		t.Errorf("the last owner did not tear the tmp dir down, stat error = %v", statErr)
	}
}

func TestMXCCleanupRecordsTeardownErrorForRepeat(t *testing.T) {
	s, _, _ := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	files.launcher.err = errors.New("launcher handle busy")
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}

	err := s.Cleanup()
	if !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("Cleanup = %v, want ErrSandboxCleanup", err)
	}
	again := s.Cleanup()
	if !errors.Is(again, ErrSandboxCleanup) {
		t.Fatalf("repeated Cleanup = %v, want the recorded ErrSandboxCleanup", again)
	}
	if !strings.Contains(again.Error(), "launcher handle busy") {
		t.Errorf("repeated Cleanup error %q lost the recorded cause", again)
	}
	files.assertCloses(t, 1)
}

func TestMXCCleanupWhileTeardownClaimedIsBusy(t *testing.T) {
	s, _, _ := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}
	s.tmpMu.Lock()
	s.tmpClosed = true
	s.mxcTeardown = mxcTeardownRunning
	s.tmpMu.Unlock()

	err := s.Cleanup()
	if !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("Cleanup while teardown is claimed = %v, want ErrSandboxCleanup", err)
	}
	files.assertCloses(t, 0)
}
