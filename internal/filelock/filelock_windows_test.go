//go:build windows

package filelock

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const helperEnv = "STEINER_FILELOCK_HELPER"
const helperModeEnv = "STEINER_FILELOCK_HELPER_MODE"

func TestWindowsLockHelper(t *testing.T) {
	path := os.Getenv(helperEnv)
	if path == "" {
		return
	}
	var (
		lock *Lock
		err  error
	)
	if os.Getenv(helperModeEnv) == "shared" {
		lock, err = AcquireShared(context.Background(), path)
	} else {
		lock, err = Acquire(context.Background(), path)
	}
	if err != nil {
		t.Fatalf("helper acquire error = %v", err)
	}
	if lock.Unsupported() {
		t.Fatal("helper acquire returned unsupported lock")
	}
	if _, err := io.WriteString(os.Stdout, "locked\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(os.Stdin)
	command, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(command) != "release" {
		t.Fatalf("helper command = %q, %v", command, err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(os.Stdout, "released\n"); err != nil {
		t.Fatal(err)
	}
	command, err = reader.ReadString('\n')
	if err != nil || strings.TrimSpace(command) != "exit" {
		t.Fatalf("helper command = %q, %v", command, err)
	}
}

// TestWindowsUnsupportedLockClosesFile checks the unsupported path releases the
// lock file handle. Windows refuses to delete a file whose open handle lacks
// FILE_SHARE_DELETE, so a successful os.Remove is the behavioural probe.
func TestWindowsUnsupportedLockClosesFile(t *testing.T) {
	// Negative control: the probe must fail while a live Lock holds the file, or
	// a successful removal proves nothing. It drives Acquire rather than opening
	// its own handle so a share-delete change in the lock file open fails here.
	t.Run("held lock blocks removal", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "index.json.lock")
		lock, err := Acquire(context.Background(), path)
		if err != nil {
			t.Fatalf("Acquire() error = %v", err)
		}
		if lock.Unsupported() {
			t.Fatal("Unsupported() = true, want a real lock for the control")
		}
		err = os.Remove(path)
		releaseErr := lock.Release()
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("os.Remove() while the lock is held error = %v, want a sharing violation", err)
		}
		if releaseErr != nil {
			t.Fatalf("Release() error = %v", releaseErr)
		}
		if err := os.Remove(path); err != nil {
			t.Fatalf("os.Remove() after Release() error = %v, want the probe to pass once the lock is released", err)
		}
	})

	t.Run("unsupported result releases the file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "index.json.lock")
		lock, err := acquireWindows(context.Background(), path, lockExclusive, func(windows.Handle, uint32, uint32, uint32, uint32, *windows.Overlapped) error {
			return windows.ERROR_NOT_SUPPORTED
		})
		if err != nil {
			t.Fatalf("acquireWindows() error = %v", err)
		}
		if !lock.Unsupported() {
			t.Fatal("Unsupported() = false")
		}
		if !strings.Contains(lock.Warning(), path) || !strings.Contains(lock.Warning(), windows.ERROR_NOT_SUPPORTED.Error()) {
			t.Errorf("Warning() = %q, want path and unsupported cause", lock.Warning())
		}
		if err := os.Remove(path); err != nil {
			t.Errorf("os.Remove() after unsupported result error = %v, want the lock file handle closed", err)
		}
	})
}

// TestWindowsAcquireExpiredContext checks ctx bounds only the wait for a
// contended lock: an already-cancelled ctx still takes a free lock.
func TestWindowsAcquireExpiredContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lock, err := Acquire(ctx, path)
	if err != nil {
		t.Fatalf("Acquire() with expired ctx error = %v", err)
	}
	if lock.Unsupported() {
		t.Fatal("Unsupported() = true, want a real lock")
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
}

// TestWindowsAcquireLockErrorMapping pins the per-attempt ordering: the lock
// attempt runs before ctx is consulted, unsupported error codes degrade to an
// unsupported Lock, and every other failure closes the file and stays an error.
func TestWindowsAcquireLockErrorMapping(t *testing.T) {
	genericErr := errors.New("lock attempt failed")
	tests := []struct {
		name            string
		expiredContext  bool
		lockErr         error
		wantUnsupported bool
		wantErrIs       error
		wantErrPrefix   string
	}{
		{name: "expired context takes a free lock"},
		{name: "not supported", lockErr: windows.ERROR_NOT_SUPPORTED, wantUnsupported: true},
		{name: "call not implemented", lockErr: windows.ERROR_CALL_NOT_IMPLEMENTED, wantUnsupported: true},
		{name: "contention with expired context", expiredContext: true, lockErr: windows.ERROR_LOCK_VIOLATION, wantErrIs: context.Canceled, wantErrPrefix: "wait for lock file: "},
		{name: "invalid function stays an error", lockErr: windows.ERROR_INVALID_FUNCTION, wantErrIs: windows.ERROR_INVALID_FUNCTION, wantErrPrefix: "lock file: "},
		{name: "generic failure stays an error", lockErr: genericErr, wantErrIs: genericErr, wantErrPrefix: "lock file: "},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.json.lock")
			ctx := context.Background()
			if test.expiredContext {
				expired, cancel := context.WithCancel(ctx)
				cancel()
				ctx = expired
			}
			calls := 0
			lock, err := acquireWindows(ctx, path, lockExclusive, func(h windows.Handle, flags, reserved, low, high uint32, overlapped *windows.Overlapped) error {
				calls++
				if test.lockErr != nil {
					return test.lockErr
				}
				return windows.LockFileEx(h, flags, reserved, low, high, overlapped)
			})
			if calls != 1 {
				t.Errorf("lockFileEx calls = %d, want 1", calls)
			}
			switch {
			case test.wantUnsupported:
				if err != nil {
					t.Fatalf("acquireWindows() error = %v", err)
				}
				if lock == nil || !lock.Unsupported() {
					t.Fatal("lock is nil or supported, want an unsupported lock")
				}
			case test.wantErrIs != nil:
				if err == nil || !errors.Is(err, test.wantErrIs) {
					t.Fatalf("acquireWindows() error = %v, want %v", err, test.wantErrIs)
				}
				if !strings.HasPrefix(err.Error(), test.wantErrPrefix) {
					t.Errorf("acquireWindows() error = %v, want the %q prefix", err, test.wantErrPrefix)
				}
			default:
				if err != nil {
					t.Fatalf("acquireWindows() error = %v", err)
				}
				if lock == nil || lock.Unsupported() {
					t.Fatal("lock is nil or unsupported, want a real lock")
				}
			}
			if lock != nil {
				if err := lock.Release(); err != nil {
					t.Fatalf("Release() error = %v", err)
				}
			}
			// An open handle without FILE_SHARE_DELETE blocks removal, so a
			// successful os.Remove proves the failure paths closed the file.
			if err := os.Remove(path); err != nil {
				t.Errorf("os.Remove() after acquireWindows() error = %v, want the lock file handle closed", err)
			}
		})
	}
}

func TestWindowsTryAcquireExistingDoesNotCreateMissingLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	lock, err := TryAcquireExisting(path)
	if err == nil {
		t.Fatal("TryAcquireExisting() error = nil, want fs.ErrNotExist for a missing lock file")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("TryAcquireExisting() error = %v, want fs.ErrNotExist", err)
	}
	if lock != nil {
		t.Errorf("TryAcquireExisting() lock = %v, want nil on error", lock)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat after TryAcquireExisting() error = %v, want the lock file still missing", err)
	}
}

// TestWindowsTryAcquireExistingAcquiresFreeLock also covers non-reentrancy and
// that the persistent lock file survives Release, so a later probe finds it
// again.
func TestWindowsTryAcquireExistingAcquiresFreeLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	setup, err := Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if setup.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	if err := setup.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	lock, err := TryAcquireExisting(path)
	if err != nil {
		t.Fatalf("TryAcquireExisting() error = %v", err)
	}
	if lock.Unsupported() {
		t.Fatal("TryAcquireExisting() reported an unsupported lock for a free lock file")
	}
	if got := lock.Warning(); got != "" {
		t.Errorf("Warning() = %q, want empty for a held lock", got)
	}
	if contender, err := TryAcquireExisting(path); !errors.Is(err, ErrLocked) {
		if contender != nil {
			_ = contender.Release()
		}
		t.Errorf("TryAcquireExisting() while held error = %v, want ErrLocked", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock file removed by Release: %v", err)
	}
	after, err := TryAcquireExisting(path)
	if err != nil {
		t.Fatalf("TryAcquireExisting() after Release() error = %v", err)
	}
	if err := after.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
}

// TestWindowsTryAcquireExistingLockErrorMapping pins the per-attempt ordering:
// one attempt runs before nothing else, contention becomes ErrLocked,
// unsupported error codes degrade to an unsupported Lock, every other failure
// stays an error, and every failed path closes the file.
func TestWindowsTryAcquireExistingLockErrorMapping(t *testing.T) {
	genericErr := errors.New("lock attempt failed")
	tests := []struct {
		name            string
		lockErr         error
		wantUnsupported bool
		wantErrIs       error
		wantErrPrefix   string
	}{
		{name: "free", lockErr: nil},
		{name: "contention", lockErr: windows.ERROR_LOCK_VIOLATION, wantErrIs: ErrLocked, wantErrPrefix: "lock file "},
		{name: "not supported", lockErr: windows.ERROR_NOT_SUPPORTED, wantUnsupported: true},
		{name: "call not implemented", lockErr: windows.ERROR_CALL_NOT_IMPLEMENTED, wantUnsupported: true},
		{name: "invalid function stays an error", lockErr: windows.ERROR_INVALID_FUNCTION, wantErrIs: windows.ERROR_INVALID_FUNCTION, wantErrPrefix: "lock file: "},
		{name: "generic failure stays an error", lockErr: genericErr, wantErrIs: genericErr, wantErrPrefix: "lock file: "},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.json.lock")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatalf("write lock file: %v", err)
			}
			calls := 0
			lock, err := tryAcquireExistingWindows(path, func(h windows.Handle, flags, reserved, low, high uint32, overlapped *windows.Overlapped) error {
				calls++
				if test.lockErr != nil {
					return test.lockErr
				}
				return windows.LockFileEx(h, flags, reserved, low, high, overlapped)
			})
			if calls != 1 {
				t.Errorf("lockFileEx calls = %d, want exactly 1 non-blocking attempt", calls)
			}
			switch {
			case test.wantUnsupported:
				if err != nil {
					t.Fatalf("tryAcquireExistingWindows() error = %v", err)
				}
				if lock == nil || !lock.Unsupported() {
					t.Fatal("lock is nil or supported, want an unsupported lock")
				}
				if !strings.Contains(lock.Warning(), path) {
					t.Errorf("Warning() = %q, want it to name %q", lock.Warning(), path)
				}
			case test.wantErrIs != nil:
				if err == nil || !errors.Is(err, test.wantErrIs) {
					t.Fatalf("tryAcquireExistingWindows() error = %v, want %v", err, test.wantErrIs)
				}
				if !strings.HasPrefix(err.Error(), test.wantErrPrefix) {
					t.Errorf("tryAcquireExistingWindows() error = %v, want the %q prefix", err, test.wantErrPrefix)
				}
				if lock != nil {
					t.Errorf("lock = %v, want nil on error", lock)
				}
			default:
				if err != nil {
					t.Fatalf("tryAcquireExistingWindows() error = %v", err)
				}
				if lock == nil || lock.Unsupported() {
					t.Fatal("lock is nil or unsupported, want a real lock")
				}
			}
			if lock != nil {
				if err := lock.Release(); err != nil {
					t.Fatalf("Release() error = %v", err)
				}
			}
			// An open handle without FILE_SHARE_DELETE blocks removal, so a
			// successful os.Remove proves the failure paths closed the file.
			if err := os.Remove(path); err != nil {
				t.Errorf("os.Remove() after tryAcquireExistingWindows() error = %v, want the lock file handle closed", err)
			}
		})
	}
}

// TestWindowsTryAcquireExistingSeesSubprocessHolder proves the probe excludes a
// lock another process holds, then takes it once that process releases.
func TestWindowsTryAcquireExistingSeesSubprocessHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	_, stdin, lines, done := startWindowsHolder(t, path, "exclusive")

	lock, err := TryAcquireExisting(path)
	if !errors.Is(err, ErrLocked) {
		if lock != nil {
			_ = lock.Release()
		}
		t.Fatalf("TryAcquireExisting() while a subprocess holds the lock error = %v, want ErrLocked", err)
	}
	if lock != nil {
		t.Errorf("TryAcquireExisting() lock = %v, want nil on contention", lock)
	}

	if _, err := io.WriteString(stdin, "release\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-lines:
		if strings.TrimSpace(line) != "released" {
			t.Fatalf("holder output = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("holder did not release lock")
	}

	lock, err = TryAcquireExisting(path)
	if err != nil {
		t.Fatalf("TryAcquireExisting() after the holder released error = %v", err)
	}
	if lock.Unsupported() {
		t.Fatal("Unsupported() = true, want a real lock")
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	if _, err := io.WriteString(stdin, "exit\n"); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("holder exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("holder process did not finish")
	}
}

func startWindowsHolder(t *testing.T, path, mode string) (*exec.Cmd, io.WriteCloser, <-chan string, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWindowsLockHelper$")
	cmd.Env = append(os.Environ(), helperEnv+"="+path, helperModeEnv+"="+mode)
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		t.Fatal(err)
	}
	cmd.Stdout = stdoutWriter
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		_ = stdoutWriter.Close()
		_ = stdout.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("holder process did not exit")
		}
	})
	if err := stdoutWriter.Close(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 4)
	go func() {
		reader := bufio.NewReader(stdout)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			lines <- line
		}
	}()
	select {
	case line := <-lines:
		if strings.TrimSpace(line) != "locked" {
			t.Fatalf("holder readiness = %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("holder did not acquire lock")
	}
	return cmd, stdin, lines, done
}

func TestWindowsSubprocessExclusionCancellationHandoffAndTermination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	_, stdin, lines, done := startWindowsHolder(t, path, "exclusive")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := Acquire(ctx, path); err == nil {
		t.Fatal("Acquire() passed while subprocess held lock")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Acquire() error = %v, want deadline exceeded", err)
	}
	waiting := make(chan error, 1)
	contended := make(chan struct{}, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		lock, err := acquireWindows(ctx, path, lockExclusive, func(h windows.Handle, flags, reserved, low, high uint32, overlapped *windows.Overlapped) error {
			err := windows.LockFileEx(h, flags, reserved, low, high, overlapped)
			if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
				select {
				case contended <- struct{}{}:
				default:
				}
			}
			return err
		})
		if err == nil {
			err = lock.Release()
		}
		waiting <- err
	}()
	select {
	case <-contended:
	case <-time.After(5 * time.Second):
		t.Fatal("contender did not observe lock contention")
	}
	if _, err := io.WriteString(stdin, "release\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-lines:
		if strings.TrimSpace(line) != "released" {
			t.Fatalf("holder output = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("holder did not release lock")
	}
	select {
	case err := <-waiting:
		if err != nil {
			t.Fatalf("Acquire() after live holder release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("contender did not acquire after holder released while still alive")
	}
	if _, err := io.WriteString(stdin, "exit\n"); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("holder exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("holder process did not finish")
	}

	terminated, termIn, _, termDone := startWindowsHolder(t, path, "exclusive")
	if err := terminated.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = termIn.Close()
	select {
	case err := <-termDone:
		if err == nil {
			t.Fatal("terminated holder exited without error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminated holder did not exit")
	}
	reacquireCtx, reacquireCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer reacquireCancel()
	after, err := Acquire(reacquireCtx, path)
	if err != nil {
		t.Fatalf("Acquire() after holder termination: %v", err)
	}
	if err := after.Release(); err != nil {
		t.Fatalf("Release(): %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("persistent lock file missing: %v", err)
	}
}

func TestAcquireRequiredReturnsNilHandleOnOpenError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-dir", "index.json.lock")
	handle, err := AcquireRequired(context.Background(), path)
	if err == nil {
		t.Fatal("AcquireRequired() error = nil, want an error for a missing parent directory")
	}
	if handle != nil {
		t.Errorf("AcquireRequired() handle = %v, want nil on error", handle)
	}
}
