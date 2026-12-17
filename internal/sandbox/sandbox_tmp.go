package sandbox

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/filelock"
)

// errSandboxClosed reports use of a Sandbox after Cleanup.
var errSandboxClosed = errors.New("sandbox is closed")

// errTmpDirNotOwned reports a tmp dir path that is not a real directory this
// Sandbox may use, such as a symlink or a non-directory.
var errTmpDirNotOwned = errors.New("sandbox tmp dir is not owned by this session")

// tmpReprovisionMessage is the user-facing warning for a lost sandbox /tmp.
const tmpReprovisionMessage = "sandbox /tmp was lost and has been recreated; files written to it before the loss are gone"

// SetTmpReprovisionHandler registers a callback invoked at most once when the
// sandbox tmp directory is lost mid-session and a fresh directory is adopted in
// its place: either recreated after deletion or re-locked after a tool
// recreated the path.
func (s *Sandbox) SetTmpReprovisionHandler(handler func(string)) {
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	s.tmpReprovisionHandler = handler
}

// LockTmpDir pins the session tmp directory with a non-blocking advisory lock
// that startup orphan cleanup in other runtimes respects, so the directory is
// not deleted while this runtime is alive. It is a no-op when tmpDir is empty
// and degrades to an unprotected directory where advisory directory locks are
// unavailable.
func (s *Sandbox) LockTmpDir() error {
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	if s.tmpClosed {
		return errSandboxClosed
	}
	if s.tmpReleaseErr != nil {
		return s.tmpReleaseErr
	}
	if s.tmpDir == "" || s.tmpLock != nil || s.tmpLockUnsupported {
		return nil
	}
	if err := s.adoptTmpDirLockLocked(); err != nil {
		return fmt.Errorf("lock sandbox tmp dir: %w", err)
	}
	return nil
}

// ensureTmpDir validates the session tmp directory before it is bound and
// recovers it when it was lost. bindable is false when the path is not a
// directory this Sandbox may use, which callers must not bind. The warning is
// emitted after tmpMu is released.
func (s *Sandbox) ensureTmpDir() (bindable bool, err error) {
	s.tmpMu.Lock()
	bindable, recovered, err := s.ensureTmpDirLocked()
	tmpDir := s.tmpDir
	var notify func(string)
	if recovered && !s.tmpWarned {
		s.tmpWarned = true
		notify = s.tmpReprovisionHandler
	}
	s.tmpMu.Unlock()
	if recovered {
		slog.Warn("sandbox tmp dir re-provisioned", "path", tmpDir)
	}
	if notify != nil {
		notify(tmpReprovisionMessage)
	}
	return bindable, err
}

// ensureTmpDirLocked recovers a lost tmp directory and reports whether the
// directory may be bound. recovered is true when a fresh directory was adopted,
// which means previously written files are gone. After an uncertain ownership
// release it returns the terminal release error instead of acquiring, recreating
// or binding. The caller must hold tmpMu.
func (s *Sandbox) ensureTmpDirLocked() (bindable, recovered bool, err error) {
	if s.tmpClosed {
		return false, false, errSandboxClosed
	}
	if s.tmpReleaseErr != nil {
		return false, false, s.tmpReleaseErr
	}
	if s.tmpDir == "" {
		return true, false, nil
	}
	state, err := s.tmpDirStateLocked()
	if err != nil {
		return false, false, err
	}
	switch state {
	case tmpDirMissing:
		if err := s.reprovisionTmpDirLocked(); err != nil {
			return false, false, err
		}
		return true, true, nil
	case tmpDirReplaced:
		// A tool recreated the path, so its contents are new. Adopt the free
		// lock on the replacement instead of failing the session for good.
		if err := s.adoptTmpDirLockLocked(); err != nil {
			return false, false, err
		}
		return true, true, nil
	case tmpDirUnsafe:
		// Never adopt or delete a path this session does not own.
		return false, false, nil
	default:
		return true, false, nil
	}
}

// reprovisionTmpDirLocked recreates a missing tmp directory and takes a fresh
// lock on it. Previous contents are not restored. The caller must hold tmpMu.
func (s *Sandbox) reprovisionTmpDirLocked() error {
	if s.tmpReleaseErr != nil {
		return s.tmpReleaseErr
	}
	previous := s.tmpDirOwnershipLocked()
	next, err := tmpDirOwnershipSeams.Recreate(s.root, s.tmpDir, s.tmpLocksDir, previous)
	if err != nil {
		s.restoreTmpDirOwnershipLocked(next)
		return s.tmpDirLockErrorLocked(err)
	}
	return s.installTmpDirOwnershipLocked(next, previous)
}

// adoptTmpDirLockLocked takes ownership of s.tmpDir, verifies the hold still
// names the path, and replaces any previous hold. A platform without a usable
// tmp dir lock is recorded as unprotected rather than rejected. The caller must
// hold tmpMu.
func (s *Sandbox) adoptTmpDirLockLocked() error {
	if s.tmpReleaseErr != nil {
		return s.tmpReleaseErr
	}
	previous := s.tmpDirOwnershipLocked()
	next, err := tmpDirOwnershipSeams.Acquire(s.tmpDir, s.tmpLocksDir, previous)
	if err != nil {
		s.restoreTmpDirOwnershipLocked(next)
		return s.tmpDirLockErrorLocked(err)
	}
	return s.installTmpDirOwnershipLocked(next, previous)
}

// recordTmpRecoveryFailureLocked retains the first uncertain ownership release
// as the session's terminal recovery error. A cleanup failure that did not touch
// ownership stays hard but recoverable. The caller must hold tmpMu.
func (s *Sandbox) recordTmpRecoveryFailureLocked(err error) error {
	if s.tmpReleaseErr == nil && errors.Is(err, errTmpOwnershipUncertain) {
		s.tmpReleaseErr = err
	}
	return err
}

// restoreTmpDirOwnershipLocked records the hold that remains after a failed
// acquisition, so a hold the platform already released is not stored as if it
// still protected the directory. The caller must hold tmpMu.
func (s *Sandbox) restoreTmpDirOwnershipLocked(remaining tmpDirOwnership) {
	s.tmpLock, s.tmpLiveness = remaining.owner, remaining.liveness
}

// tmpDirOwnershipLocked returns the holds the Sandbox currently has on its tmp
// directory. The caller must hold tmpMu.
func (s *Sandbox) tmpDirOwnershipLocked() tmpDirOwnership {
	return tmpDirOwnership{owner: s.tmpLock, liveness: s.tmpLiveness}
}

// tmpDirLockErrorLocked handles a failed tmp dir lock acquisition. A failed
// ownership release outranks the degraded-lock fallback and is retained as
// terminal: the handle it touched may still be open, so the caller must never
// continue unprotected and later recovery must not reacquire or replace it.
// Other cleanup failures stay hard without stopping recovery. A platform that
// cannot lock degrades to an unprotected directory only while the lock protocol
// is unwired; a configured session, which only the Windows protocol sets through
// AdoptLockedTmpDir, returns the original error so the caller never binds a tmp
// dir whose liveness cannot be determined. Any other error is returned. The
// caller must hold tmpMu.
func (s *Sandbox) tmpDirLockErrorLocked(err error) error {
	err = s.recordTmpRecoveryFailureLocked(err)
	if errors.Is(err, ErrSandboxCleanup) {
		return err
	}
	if errors.Is(err, errTmpDirLockUnsupported) {
		if s.tmpLocksDir != "" {
			return err
		}
		s.tmpLockUnsupported = true
		slog.Warn("sandbox tmp dir locking unsupported; running without orphan-cleanup protection", "path", s.tmpDir, "error", err)
		return nil
	}
	return err
}

// installTmpDirOwnershipLocked verifies that next names s.tmpDir, adopts it and
// records the ownership the platform says remains. A path that is a symlink or
// junction, is not a directory, or is a different directory than the one held is
// refused, because such a hold protects nothing worth adopting. The caller must
// hold tmpMu.
func (s *Sandbox) installTmpDirOwnershipLocked(next, previous tmpDirOwnership) error {
	remaining, err := tmpDirOwnershipSeams.Install(s.tmpDir, s.tmpLocksDir, next, previous)
	s.tmpLock, s.tmpLiveness = remaining.owner, remaining.liveness
	return s.recordTmpRecoveryFailureLocked(err)
}

// tmpDirState describes what the held lock says about s.tmpDir.
type tmpDirState int

const (
	tmpDirMissing tmpDirState = iota
	tmpDirOwned
	tmpDirReplaced
	tmpDirUnsafe
)

// tmpDirStateLocked classifies s.tmpDir relative to the lock this Sandbox
// holds. The caller must hold tmpMu.
func (s *Sandbox) tmpDirStateLocked() (tmpDirState, error) {
	pathInfo, err := os.Lstat(s.tmpDir)
	if err != nil {
		if os.IsNotExist(err) {
			return tmpDirMissing, nil
		}
		return tmpDirUnsafe, fmt.Errorf("inspect sandbox tmp dir: %w", err)
	}
	return classifyTmpDirOwnership(pathInfo, s.tmpLock, s.tmpLocksDir, s.tmpLiveness), nil
}

// classifyTmpDirOwnership classifies a real tmp dir path against the lock held
// on it.
func classifyTmpDirOwnership(pathInfo os.FileInfo, lock *os.File, locksDir string, liveness filelock.Handle) tmpDirState {
	if !tmpDirIsRealDirectory(pathInfo) {
		return tmpDirUnsafe
	}
	if lock == nil || (locksDir != "" && liveness == nil) {
		if locksDir == "" {
			// Without a lock there is no inode to compare against: an
			// unprotected or hand-built Sandbox owns any real directory at its
			// tmpDir path.
			return tmpDirOwned
		}
		// A configured lock protocol holding less than both its handles does not
		// protect the directory, so it is re-adopted rather than treated as
		// owned and bound unprotected.
		return tmpDirReplaced
	}
	lockedInfo, err := lock.Stat()
	// Inode-number reuse after the original directory was deleted is a
	// theoretical ambiguity for os.SameFile; the held lock remains the primary
	// ownership signal.
	if err != nil || !os.SameFile(lockedInfo, pathInfo) {
		return tmpDirReplaced
	}
	return tmpDirOwned
}

// mxcTeardownState tracks the one final MXC teardown that Cleanup starts. Its
// zero value means Cleanup has not run.
type mxcTeardownState int

const (
	// mxcTeardownPending means Cleanup closed admission and waits for the last
	// MXC owner before the deferred teardown.
	mxcTeardownPending mxcTeardownState = iota + 1
	// mxcTeardownRunning means one goroutine claimed the teardown and is
	// performing it.
	mxcTeardownRunning
	// mxcTeardownDone means the teardown completed and its error is recorded.
	mxcTeardownDone
)

// mxcTeardown holds the resources one final teardown releases, captured when it
// is claimed so the work itself runs without tmpMu.
type mxcTeardown struct {
	tmpDir    string
	locksDir  string
	ownership tmpDirOwnership
	owned     bool
	runtime   *mxcRuntime
}

// Cleanup closes MXC admission and tears the session down. It removes the
// session-scoped tmp directory and releases its locks first, then closes the
// attached runtime's protected holds and session desktop. It is terminal: after
// it runs, WrapCommandMode, AttachAvailability, ResetTmp and LockTmpDir return
// errSandboxClosed.
//
// Admission closes before the owner count is tested. While an admitted wrap, a
// registered policy or a release in progress still owns the runtime, cleanup
// retains the tmp dir and every runtime hold and returns ErrSandboxCleanup; the
// last owner performs the same teardown once when it finishes. Repeated Cleanup
// on an attached runtime returns the recorded teardown error once complete and
// ErrSandboxCleanup while teardown is still in progress; a sandbox with no
// attached runtime keeps returning nil. The directory is only removed when it
// is a real directory still owned by this Sandbox, so a replacement created
// after the original disappeared is left untouched unless it was adopted first.
// Windows performs the teardown under the parent lock and deletes the tmp dir's
// liveness lock file; when that lock cannot be taken the teardown releases only
// its handles and reports the error instead of removing anything unlocked. The
// tmp dir step is a no-op when tmpDir is empty. Every failure is joined.
func (s *Sandbox) Cleanup() error {
	s.tmpMu.Lock()
	if s.tmpClosed {
		err := s.repeatedCleanupLocked()
		s.tmpMu.Unlock()
		return err
	}
	s.tmpClosed = true
	if owners := s.mxcOwners; owners > 0 {
		s.mxcTeardown = mxcTeardownPending
		s.tmpMu.Unlock()
		return fmt.Errorf("%w: %d MXC owner(s) have not finished", ErrSandboxCleanup, owners)
	}
	plan := s.claimTeardownLocked()
	s.tmpMu.Unlock()
	err := s.runTeardown(plan)
	s.completeTeardown(err)
	return err
}

// repeatedCleanupLocked answers a Cleanup after the first one. An attached
// runtime is terminal, so a completed teardown returns its recorded result and
// one still pending or running reports the hard busy failure. A sandbox with no
// attached runtime keeps the legacy nil. The caller must hold tmpMu.
func (s *Sandbox) repeatedCleanupLocked() error {
	if s.mxc == nil {
		return nil
	}
	if s.mxcTeardown == mxcTeardownDone {
		return s.mxcTeardownErr
	}
	return fmt.Errorf("%w: sandbox teardown is still in progress", ErrSandboxCleanup)
}

// claimTeardownLocked captures the resources the final teardown releases and
// marks it running. The caller must hold tmpMu and have verified there are no
// MXC owners.
func (s *Sandbox) claimTeardownLocked() mxcTeardown {
	plan := mxcTeardown{
		tmpDir:    s.tmpDir,
		locksDir:  s.tmpLocksDir,
		ownership: s.tmpDirOwnershipLocked(),
		runtime:   s.mxc,
	}
	if s.tmpDir != "" && (s.root == "" || safeDirectoryPath(s.root, s.tmpDir) == nil) {
		state, err := s.tmpDirStateLocked()
		plan.owned = err == nil && state == tmpDirOwned
	}
	s.tmpLock, s.tmpLiveness = nil, nil
	s.mxcTeardown = mxcTeardownRunning
	return plan
}

// runTeardown releases the captured tmp directory and then the runtime, so the
// launch files and desktop outlive the tmp dir. Both steps are attempted and
// every failure is joined. It runs outside tmpMu.
func (s *Sandbox) runTeardown(plan mxcTeardown) error {
	err := tmpDirOwnershipSeams.Release(plan.ownership, plan.tmpDir, plan.locksDir, plan.owned)
	if plan.runtime == nil {
		return err
	}
	if closeErr := plan.runtime.close(); closeErr != nil {
		err = errors.Join(err, ErrSandboxCleanup, closeErr)
	}
	return err
}

// completeTeardown records the final teardown result and marks it done.
func (s *Sandbox) completeTeardown(err error) {
	s.tmpMu.Lock()
	s.mxcTeardownErr = err
	s.mxcTeardown = mxcTeardownDone
	s.tmpMu.Unlock()
}

// ResetTmp removes all entries inside tmpDir but keeps the directory and its
// liveness lock. A missing tmpDir is re-provisioned silently and an unlocked
// replacement is adopted first; a path this Sandbox cannot use is left
// untouched. After an uncertain ownership release it returns the terminal
// release error without acquiring or recreating. No-op when tmpDir is empty.
func (s *Sandbox) ResetTmp() error {
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	if s.tmpClosed {
		return errSandboxClosed
	}
	if s.tmpReleaseErr != nil {
		return s.tmpReleaseErr
	}
	if s.tmpDir == "" {
		return nil
	}
	state, err := s.tmpDirStateLocked()
	if err != nil {
		return err
	}
	switch state {
	case tmpDirMissing:
		return s.reprovisionTmpDirLocked()
	case tmpDirReplaced:
		if err := s.adoptTmpDirLockLocked(); err != nil {
			return err
		}
	case tmpDirUnsafe:
		slog.Warn("sandbox tmp dir reset skipped: unsafe path", "path", s.tmpDir)
		return nil
	}
	if s.root != "" && safeDirectoryPath(s.root, s.tmpDir) != nil {
		slog.Warn("sandbox tmp dir reset skipped: not a safe directory below the sandbox root", "path", s.tmpDir)
		return nil
	}
	entries, err := os.ReadDir(s.tmpDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read sandbox tmp dir: %w", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(s.tmpDir, e.Name())); err != nil {
			return fmt.Errorf("remove sandbox tmp entry: %w", err)
		}
	}
	return nil
}
