package sandbox

import (
	"errors"
	"fmt"
)

var (
	// errMXCAvailabilityAttached reports a second attach of an availability a
	// Sandbox already owns.
	errMXCAvailabilityAttached = errors.New("availability is already attached")
	// errMXCAvailabilityClosed reports an attach of an availability that was
	// already closed.
	errMXCAvailabilityClosed = errors.New("availability is closed")
)

// AttachAvailability makes a verified availability the session's MXC runtime and
// takes ownership of the launch files and session desktop it holds. Startup
// calls it last, after CreateLockedTmpDir and AdoptLockedTmpDir, so a runtime is
// attached only to a session that already owns its tmp directory lock.
//
// The availability is consumed only on success: an empty, already attached, or
// closed availability is refused, as is one whose launch fields are incomplete
// or whose lock directory is not the one this Sandbox adopted, and a Sandbox
// that already attached a runtime refuses a second one. An empty bash path is
// accepted and stored as it is: default Git Bash discovery may find nothing,
// and the startup probe runs after the attach. A refused availability stays
// with the caller, which releases it through Availability.Close. Once attached,
// Sandbox.Cleanup owns the teardown and Availability.Close releases nothing.
func (s *Sandbox) AttachAvailability(a Availability) error {
	if a.rt == nil {
		return errors.New("attach sandbox availability: availability is empty")
	}
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	if s.tmpClosed {
		return fmt.Errorf("attach sandbox availability: %w", errSandboxClosed)
	}
	if s.mxc != nil {
		return errors.New("attach sandbox availability: sandbox already has an attached runtime")
	}
	if err := s.checkAdoptedTmpLockLocked(a.rt); err != nil {
		return fmt.Errorf("attach sandbox availability: %w", err)
	}
	if err := a.rt.attach(a.bashPath); err != nil {
		return fmt.Errorf("attach sandbox availability: %w", err)
	}
	s.mxc = a.rt
	return nil
}

// checkAdoptedTmpLockLocked verifies that s holds the complete tmp dir
// ownership startup adopted, and that the runtime keeps its coordination lock
// files in exactly the adopted lock directory: cleanup and the startup orphan
// sweep agree on a session's lock files only while both name one directory. The
// caller must hold tmpMu.
func (s *Sandbox) checkAdoptedTmpLockLocked(rt *mxcRuntime) error {
	switch {
	case s.tmpLocksDir == "":
		return errors.New("session tmp dir lock directory is not adopted")
	case s.tmpLock == nil || s.tmpLiveness == nil:
		return errors.New("session tmp dir ownership is incomplete")
	case rt.files.LocksDir != s.tmpLocksDir:
		return fmt.Errorf("runtime lock directory %q is not the adopted %q", rt.files.LocksDir, s.tmpLocksDir)
	}
	return nil
}

// attach validates the runtime's launch fields and consumes it. The checks and
// the consumption run under the runtime lock, so a concurrent close either wins
// and the attach is refused, or loses and releases nothing.
func (rt *mxcRuntime) attach(bashPath string) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	switch {
	case rt.attached:
		return errMXCAvailabilityAttached
	case rt.closed:
		return errMXCAvailabilityClosed
	}
	if err := rt.checkComplete(); err != nil {
		return err
	}
	rt.bashPath = bashPath
	rt.attached = true
	return nil
}

// checkComplete refuses a runtime that does not carry everything a launch
// needs. Such a runtime would fail at wrap time, after the session already
// committed to the Windows route. The bash path is not checked: default Git
// Bash discovery may legitimately find nothing, and startup probes what it
// found only after the runtime is attached. The caller must hold rt.mu.
func (rt *mxcRuntime) checkComplete() error {
	switch {
	case rt.files.Dir == "" || rt.files.RunDir == "" || rt.files.LocksDir == "":
		return errors.New("runtime launch directories are incomplete")
	case rt.files.Launcher == nil || rt.files.Helper == nil:
		return errors.New("runtime held launch files are incomplete")
	case rt.desktopCloser == nil:
		return errors.New("runtime session desktop is not held")
	case rt.parentPID == 0 || rt.parentCreated == 0:
		return errors.New("runtime process identity is incomplete")
	case rt.privateStation && rt.desktop != "":
		return errors.New("runtime names a desktop on the private station path")
	}
	if rt.privateStation {
		return nil
	}
	if _, err := parseLaunchDesktop(rt.desktop); err != nil {
		return err
	}
	return nil
}

// closeUntransferred is Availability.Close for a runtime no Sandbox took over.
// Copies of the availability share the runtime, so the held resources close
// exactly once and every call reports the same outcome.
func (rt *mxcRuntime) closeUntransferred() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.attached {
		return nil
	}
	return rt.closeLocked()
}

// close releases the runtime's protected holds and session desktop exactly once
// and returns the same error on every call.
func (rt *mxcRuntime) close() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.closeLocked()
}

// closeLocked releases the launch files and then the session desktop, so the
// protected holds and the sealed policies inside them are gone before the
// desktop handle closes. The caller must hold rt.mu.
func (rt *mxcRuntime) closeLocked() error {
	if rt.closed {
		return rt.closeErr
	}
	rt.closed = true
	rt.closeErr = rt.closeLaunchResources()
	return rt.closeErr
}

// closeLaunchResources releases the held launch files, including their
// directories, and then the session desktop. Every failure is reported.
func (rt *mxcRuntime) closeLaunchResources() error {
	var errs []error
	if err := rt.files.Close(); err != nil {
		errs = append(errs, err)
	}
	if rt.desktopCloser != nil {
		if err := rt.desktopCloser.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close session desktop %q: %w", rt.desktop, err))
		}
	}
	return errors.Join(errs...)
}

// closeAttachedRuntime closes the attached runtime after Cleanup released the
// session tmp directory. The caller must hold tmpMu, which serialises attach
// against cleanup.
//
// A wrapped command that has not released its sealed policy may still be
// running against it, so the protected holds and that live seal stay open and
// the cleanup reports a hard failure instead of removing a seal in use. The
// runtime stays attached either way, so a later wrap stays on the MXC route and
// fails on the closed sandbox instead of falling back to an unsandboxed one.
func (s *Sandbox) closeAttachedRuntime() error {
	rt := s.mxc
	if rt == nil {
		return nil
	}
	if outstanding := s.outstandingMXCReleases(); outstanding > 0 {
		return fmt.Errorf("%w: %d wrapped command(s) have not released their sealed policy", ErrSandboxCleanup, outstanding)
	}
	if err := rt.close(); err != nil {
		return errors.Join(ErrSandboxCleanup, err)
	}
	return nil
}

// outstandingMXCReleases counts the wrapped commands whose sealed policy has
// not been released yet, which is how Cleanup sees a command still in its
// started wait.
func (s *Sandbox) outstandingMXCReleases() int {
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	return len(s.mxcPolicyReleases)
}
