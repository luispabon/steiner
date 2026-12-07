//go:build windows

package usagestats

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// windowsHold is one locker holding a path in a test.
type windowsHold struct {
	locker fileLocker
	path   string
	held   bool
}

// release gives the path up once, so a cleanup and the test body can both call
// it safely.
func (h *windowsHold) release() error {
	if !h.held {
		return nil
	}
	h.held = false
	return h.locker.unlock(0, h.path)
}

func (h *windowsHold) mustRelease(t *testing.T) {
	t.Helper()
	if err := h.release(); err != nil {
		t.Fatalf("unlock %s: %v", h.path, err)
	}
}

// windowsWait is a lock started on a goroutine that is expected to block.
type windowsWait struct {
	locker   fileLocker
	path     string
	done     chan error
	received bool
}

// windowsLockTest owns the holds and waits one windows lock test creates. Its
// cleanup releases every hold and then drains every waiter even when an
// assertion fails early: an open handle would block t.TempDir removal, and a
// stranded waiter would outlive the test.
type windowsLockTest struct {
	t     *testing.T
	holds []*windowsHold
	waits []*windowsWait
}

// newWindowsLockTest registers the cleanup that releases this test's locks.
// Create it after the test's t.TempDir calls so its cleanup, which runs last
// registered first, releases the handles before the temp dir is removed.
func newWindowsLockTest(t *testing.T) *windowsLockTest {
	t.Helper()
	w := &windowsLockTest{t: t}
	t.Cleanup(w.cleanup)
	return w
}

// hold takes the lock now, failing the test when it cannot be taken.
func (w *windowsLockTest) hold(locker fileLocker, dataPath string) *windowsHold {
	w.t.Helper()
	if err := locker.lock(0, dataPath); err != nil {
		w.t.Fatalf("lock %s: %v", dataPath, err)
	}
	return w.track(&windowsHold{locker: locker, path: dataPath, held: true})
}

// start begins a lock that must wait for the path's current holder.
func (w *windowsLockTest) start(locker fileLocker, dataPath string) *windowsWait {
	w.t.Helper()
	wait := &windowsWait{locker: locker, path: dataPath, done: make(chan error, 1)}
	go func() { wait.done <- locker.lock(0, dataPath) }()
	w.waits = append(w.waits, wait)
	return wait
}

func (w *windowsLockTest) track(h *windowsHold) *windowsHold {
	w.holds = append(w.holds, h)
	return h
}

func (w *windowsLockTest) cleanup() {
	for i := len(w.holds) - 1; i >= 0; i-- {
		// Best effort: the failed assertion is already reported.
		_ = w.holds[i].release()
	}
	for _, wait := range w.waits {
		if wait.received {
			continue
		}
		select {
		case err := <-wait.done:
			if err == nil {
				// The test never collected this lock; release it so the handle
				// does not outlive the temp dir.
				_ = wait.locker.unlock(0, wait.path)
			}
		case <-time.After(5 * time.Second):
			w.t.Errorf("blocked lock waiter on %s did not finish after its holder was released", wait.path)
		}
	}
}

// blocked fails when the waiter's lock completes before d elapses, releasing a
// lock it did collect so the failed test leaves no handle behind.
func (wait *windowsWait) blocked(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case err := <-wait.done:
		wait.received = true
		if err == nil {
			if releaseErr := wait.locker.unlock(0, wait.path); releaseErr != nil {
				t.Errorf("release unexpectedly acquired lock on %s: %v", wait.path, releaseErr)
			}
		}
		t.Fatalf("lock on %s completed while another holder held it: %v", wait.path, err)
	case <-time.After(d):
	}
}

// acquired waits for the waiter's lock to succeed and returns its hold.
func (wait *windowsWait) acquired(w *windowsLockTest, d time.Duration) *windowsHold {
	w.t.Helper()
	select {
	case err := <-wait.done:
		wait.received = true
		if err != nil {
			w.t.Fatalf("lock on %s after wait: %v", wait.path, err)
		}
	case <-time.After(d):
		w.t.Fatalf("lock on %s never acquired within %s", wait.path, d)
	}
	return w.track(&windowsHold{locker: wait.locker, path: wait.path, held: true})
}

// TestWindowsFileLockerLocksSiblingPath proves the locker takes its byte-range
// lock on dataPath+".lock" rather than on the data file, and that a separate
// locker (standing in for another process) blocks on that sibling until the
// first releases it.
func TestWindowsFileLockerLocksSiblingPath(t *testing.T) {
	dataPath := filepath.Join(t.TempDir(), "cache-stats.json")
	w := newWindowsLockTest(t)

	first := newFileLocker()
	hold := w.hold(first, dataPath)
	if _, err := os.Stat(dataPath + ".lock"); err != nil {
		t.Fatalf("lock file stat: %v", err)
	}
	if _, err := os.Stat(dataPath); !os.IsNotExist(err) {
		t.Fatalf("locker touched the data file: %v", err)
	}

	second := newFileLocker()
	wait := w.start(second, dataPath)
	wait.blocked(t, 150*time.Millisecond)

	hold.mustRelease(t)
	wait.acquired(w, 5*time.Second).mustRelease(t)

	// The lock file is a stable sibling: it outlives every lock.
	if _, err := os.Stat(dataPath + ".lock"); err != nil {
		t.Fatalf("lock file removed after unlock: %v", err)
	}
	// A released locker owns nothing, so it locks the same path again.
	w.hold(first, dataPath).mustRelease(t)
	if err := first.unlock(0, dataPath); err == nil {
		t.Fatal("unlock without a held lock succeeded")
	}
}

// TestWindowsFileLockerSerializesHoldersInProcess proves concurrent locks from
// one locker queue instead of failing or waiting on themselves: store writes on
// a single store share one locker.
func TestWindowsFileLockerSerializesHoldersInProcess(t *testing.T) {
	dataPath := filepath.Join(t.TempDir(), "cache-stats.json")
	w := newWindowsLockTest(t)
	locker := newFileLocker()

	hold := w.hold(locker, dataPath)
	wait := w.start(locker, dataPath)
	wait.blocked(t, 150*time.Millisecond)

	hold.mustRelease(t)
	wait.acquired(w, 5*time.Second).mustRelease(t)
}

// TestWindowsStoreWriteWaitsForHeldSiblingLock proves writeBatch blocks on the
// sibling lock another holder owns, then persists once it is released.
func TestWindowsStoreWriteWaitsForHeldSiblingLock(t *testing.T) {
	path := storePathForTest(t)

	held, err := filelock.Acquire(context.Background(), path+".lock")
	if err != nil {
		t.Fatalf("acquire sibling lock: %v", err)
	}
	if held.Unsupported() {
		t.Fatalf("sibling lock unsupported: %s", held.Warning())
	}

	s := newStore(fixedClock(baseTime))
	done := make(chan error, 1)
	go func() {
		done <- s.writeBatch(map[bucketKey]*bucket{usageKey("a"): {Requests: 1, InputTokens: 10}})
	}()

	written := false
	t.Cleanup(func() {
		// Release first so a blocked writer can finish, then drain it.
		_ = held.Release() // best effort: a failed assertion is already reported
		if written {
			return
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("store write did not finish after the sibling lock was released")
		}
	})

	select {
	case err := <-done:
		written = true
		t.Fatalf("write returned while the sibling lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("store written while the sibling lock was held: %v", err)
	}

	if err := held.Release(); err != nil {
		t.Fatalf("release sibling lock: %v", err)
	}
	select {
	case err := <-done:
		written = true
		if err != nil {
			t.Fatalf("write after handoff: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("write never completed after the handoff")
	}

	if b := newStore(fixedClock(baseTime)).load()[usageKey("a")]; b == nil || b.Requests != 1 {
		t.Fatalf("persisted bucket = %+v, want 1 request", b)
	}
}

// stubStoreLock is a storeFileLock the test controls.
type stubStoreLock struct {
	unsupported bool
	released    bool
}

func (s *stubStoreLock) Unsupported() bool { return s.unsupported }

func (s *stubStoreLock) Release() error {
	s.released = true
	return nil
}

// stubAcquire replaces the locker's lock acquisition for this test and returns
// a func that restores the previous one early.
func stubAcquire(t *testing.T, acquire func(context.Context, string) (storeFileLock, error)) (restore func()) {
	t.Helper()
	old := acquireStoreLock
	acquireStoreLock = acquire
	restored := false
	restore = func() {
		if restored {
			return
		}
		restored = true
		acquireStoreLock = old
	}
	t.Cleanup(restore)
	return restore
}

// canRelock proves the locker let go of its per-path holder by taking the path
// again within a bounded wait, then releasing it.
func canRelock(t *testing.T, locker fileLocker, dataPath string) {
	t.Helper()
	w := newWindowsLockTest(t)
	w.start(locker, dataPath).acquired(w, 5*time.Second).mustRelease(t)
}

// storePathForTest isolates the store at a temp path for this test.
func storePathForTest(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cache-stats.json")
	oldPath := storePath
	t.Cleanup(func() { storePath = oldPath })
	storePath = func() string { return path }
	return path
}

// TestWindowsFileLockerFailsClosedOnUnsupportedLock proves windowsFileLocker
// turns an unsupported sibling lock into errLockingUnsupported, without the
// filelock warning that claims the write continues, and that writeBatch then
// persists nothing.
func TestWindowsFileLockerFailsClosedOnUnsupportedLock(t *testing.T) {
	path := storePathForTest(t)
	lock := &stubStoreLock{unsupported: true}
	restore := stubAcquire(t, func(context.Context, string) (storeFileLock, error) { return lock, nil })

	s := newStore(fixedClock(baseTime))
	err := s.writeBatch(map[bucketKey]*bucket{usageKey("a"): {Requests: 1}})
	if !errors.Is(err, errLockingUnsupported) {
		t.Fatalf("write error = %v, want errLockingUnsupported", err)
	}
	if !strings.Contains(err.Error(), path+".lock") {
		t.Errorf("write error = %v, want it to name the sibling lock path", err)
	}
	if strings.Contains(err.Error(), "continuing") {
		t.Errorf("fail-closed error claims the write continued: %v", err)
	}
	if !lock.released {
		t.Error("unsupported lock was not released")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("store written despite an unsupported lock: %v", statErr)
	}

	// The failed attempt must leave the locker free for the next write.
	restore()
	canRelock(t, s.locker, path)
}

// TestWindowsFileLockerFailsClosedOnAcquireError proves a distinct acquisition
// failure is wrapped as such, not as unsupported locking, and that writeBatch
// persists nothing.
func TestWindowsFileLockerFailsClosedOnAcquireError(t *testing.T) {
	path := storePathForTest(t)
	acquireErr := errors.New("open lock file: access denied")
	restore := stubAcquire(t, func(context.Context, string) (storeFileLock, error) { return nil, acquireErr })

	s := newStore(fixedClock(baseTime))
	err := s.writeBatch(map[bucketKey]*bucket{usageKey("a"): {Requests: 1}})
	if !errors.Is(err, acquireErr) {
		t.Fatalf("write error = %v, want it to wrap %v", err, acquireErr)
	}
	if errors.Is(err, errLockingUnsupported) {
		t.Errorf("acquisition failure reported as unsupported locking: %v", err)
	}
	if !strings.Contains(err.Error(), "acquire store lock") {
		t.Errorf("write error = %v, want the wrapped acquisition step", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("store written despite a failed lock acquisition: %v", statErr)
	}

	// The failed attempt must leave the locker free for the next write.
	restore()
	canRelock(t, s.locker, path)
}
