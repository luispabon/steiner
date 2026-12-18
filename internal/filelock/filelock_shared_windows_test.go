//go:build windows

package filelock

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsAcquireSharedCoexistsIndependentHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	first, err := AcquireShared(context.Background(), path)
	if err != nil {
		t.Fatalf("first AcquireShared() error = %v", err)
	}
	defer func() {
		if err := first.Release(); err != nil {
			t.Errorf("first Release() error = %v", err)
		}
	}()
	if first.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	second, err := AcquireShared(context.Background(), path)
	if err != nil {
		t.Fatalf("second AcquireShared() error = %v", err)
	}
	defer func() {
		if err := second.Release(); err != nil {
			t.Errorf("second Release() error = %v", err)
		}
	}()
	if second.Unsupported() {
		t.Fatal("second AcquireShared() reported an unsupported lock")
	}
	if got := first.Warning(); got != "" {
		t.Errorf("first Warning() = %q, want empty for a held shared lock", got)
	}
	if got := second.Warning(); got != "" {
		t.Errorf("second Warning() = %q, want empty for a held shared lock", got)
	}
}

func TestWindowsSharedLockBlocksExclusiveTry(t *testing.T) {
	tests := []struct {
		name string
		try  func(string) (*Lock, error)
	}{
		{name: "TryAcquire", try: TryAcquire},
		{name: "TryAcquireExisting", try: TryAcquireExisting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worktree.lock")
			holder, err := AcquireShared(context.Background(), path)
			if err != nil {
				t.Fatalf("AcquireShared() error = %v", err)
			}
			defer func() {
				if err := holder.Release(); err != nil {
					t.Errorf("Release() error = %v", err)
				}
			}()
			if holder.Unsupported() {
				t.Skip("platform cannot lock files")
			}
			lock, err := tt.try(path)
			if !errors.Is(err, ErrLocked) {
				if lock != nil {
					_ = lock.Release()
				}
				t.Fatalf("%s() while a shared lock is held error = %v, want ErrLocked", tt.name, err)
			}
			if lock != nil {
				t.Errorf("%s() lock = %v, want nil on contention", tt.name, lock)
			}
		})
	}
}

func TestWindowsExclusiveLockMakesAcquireSharedWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	holder, err := Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	defer func() {
		if err := holder.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
	}()
	if holder.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	lock, err := AcquireShared(ctx, path)
	if err == nil {
		if err := lock.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
		t.Fatal("AcquireShared() while an exclusive lock is held returned no error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("AcquireShared() error = %v, want context.DeadlineExceeded while the lock is held", err)
	}
}

func TestWindowsTryAcquireCreatesLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	lock, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("TryAcquire() error = %v", err)
	}
	if lock.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat lock file created by TryAcquire(): %v", err)
	}
	if contender, err := TryAcquire(path); !errors.Is(err, ErrLocked) {
		if contender != nil {
			_ = contender.Release()
		}
		t.Errorf("second TryAcquire() error = %v, want ErrLocked", err)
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
	if err := os.Remove(path); err != nil {
		t.Errorf("os.Remove() after Release() error = %v, want the lock file handle closed", err)
	}
}

func TestWindowsLockModeThreadsLockFileExFlags(t *testing.T) {
	tests := []struct {
		name      string
		call      func(path string, lockFileEx lockFileExFunc) (*Lock, error)
		wantFlags uint32
	}{
		{
			name: "Acquire",
			call: func(path string, lockFileEx lockFileExFunc) (*Lock, error) {
				return acquireWindows(context.Background(), path, lockExclusive, lockFileEx)
			},
			wantFlags: windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY,
		},
		{
			name: "AcquireShared",
			call: func(path string, lockFileEx lockFileExFunc) (*Lock, error) {
				return acquireWindows(context.Background(), path, lockShared, lockFileEx)
			},
			wantFlags: windows.LOCKFILE_FAIL_IMMEDIATELY,
		},
		{
			name:      "TryAcquire",
			call:      tryAcquireWindows,
			wantFlags: windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY,
		},
		{
			name:      "TryAcquireExisting",
			call:      tryAcquireExistingWindows,
			wantFlags: windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worktree.lock")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatalf("write lock file: %v", err)
			}
			var gotFlags []uint32
			lock, err := tt.call(path, func(h windows.Handle, flags, reserved, low, high uint32, overlapped *windows.Overlapped) error {
				gotFlags = append(gotFlags, flags)
				return windows.LockFileEx(h, flags, reserved, low, high, overlapped)
			})
			if err != nil {
				t.Fatalf("%s() error = %v", tt.name, err)
			}
			if len(gotFlags) != 1 {
				t.Fatalf("lockFileEx calls = %d, want 1", len(gotFlags))
			}
			if gotFlags[0] != tt.wantFlags {
				t.Errorf("%s() lockFileEx flags = %#x, want %#x", tt.name, gotFlags[0], tt.wantFlags)
			}
			if err := lock.Release(); err != nil {
				t.Errorf("Release() error = %v", err)
			}
		})
	}
}

func TestWindowsTryAndSharedLockErrorMapping(t *testing.T) {
	genericErr := errors.New("lock attempt failed")
	tests := []struct {
		name            string
		try             bool
		expiredContext  bool
		lockErr         error
		wantUnsupported bool
		wantErrIs       error
		wantErrPrefix   string
	}{
		{name: "try free", try: true},
		{name: "try contention", try: true, lockErr: windows.ERROR_LOCK_VIOLATION, wantErrIs: ErrLocked, wantErrPrefix: "lock file "},
		{name: "try not supported", try: true, lockErr: windows.ERROR_NOT_SUPPORTED, wantUnsupported: true},
		{name: "try call not implemented", try: true, lockErr: windows.ERROR_CALL_NOT_IMPLEMENTED, wantUnsupported: true},
		{name: "try invalid function stays an error", try: true, lockErr: windows.ERROR_INVALID_FUNCTION, wantErrIs: windows.ERROR_INVALID_FUNCTION, wantErrPrefix: "lock file: "},
		{name: "try generic failure stays an error", try: true, lockErr: genericErr, wantErrIs: genericErr, wantErrPrefix: "lock file: "},
		{name: "shared free"},
		{name: "shared unavailable degrades", lockErr: windows.ERROR_NOT_SUPPORTED, wantUnsupported: true},
		{name: "shared contention with expired context", expiredContext: true, lockErr: windows.ERROR_LOCK_VIOLATION, wantErrIs: context.Canceled, wantErrPrefix: "wait for lock file: "},
		{name: "shared generic failure stays an error", lockErr: genericErr, wantErrIs: genericErr, wantErrPrefix: "lock file: "},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worktree.lock")
			ctx := context.Background()
			if test.expiredContext {
				expired, cancel := context.WithCancel(ctx)
				cancel()
				ctx = expired
			}
			calls := 0
			fake := func(h windows.Handle, flags, reserved, low, high uint32, overlapped *windows.Overlapped) error {
				calls++
				if test.lockErr != nil {
					return test.lockErr
				}
				return windows.LockFileEx(h, flags, reserved, low, high, overlapped)
			}
			var lock *Lock
			var err error
			if test.try {
				lock, err = tryAcquireWindows(path, fake)
			} else {
				lock, err = acquireWindows(ctx, path, lockShared, fake)
			}
			if calls != 1 {
				t.Errorf("lockFileEx calls = %d, want 1", calls)
			}
			switch {
			case test.wantUnsupported:
				if err != nil {
					t.Fatalf("acquire error = %v", err)
				}
				if lock == nil || !lock.Unsupported() {
					t.Fatal("lock is nil or supported, want an unsupported lock")
				}
				if !strings.Contains(lock.Warning(), path) {
					t.Errorf("Warning() = %q, want it to name %q", lock.Warning(), path)
				}
			case test.wantErrIs != nil:
				if err == nil || !errors.Is(err, test.wantErrIs) {
					t.Fatalf("acquire error = %v, want %v", err, test.wantErrIs)
				}
				if !strings.HasPrefix(err.Error(), test.wantErrPrefix) {
					t.Errorf("acquire error = %v, want the %q prefix", err, test.wantErrPrefix)
				}
				if lock != nil {
					t.Errorf("lock = %v, want nil on error", lock)
				}
			default:
				if err != nil {
					t.Fatalf("acquire error = %v", err)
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
				t.Errorf("os.Remove() after acquire error = %v, want the lock file handle closed", err)
			}
		})
	}
}

func TestWindowsAcquireSharedSeesSubprocessSharedHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	_, stdin, lines, done := startWindowsHolder(t, path, "shared")

	shared, err := AcquireShared(context.Background(), path)
	if err != nil {
		t.Fatalf("AcquireShared() while a subprocess holds a shared lock error = %v", err)
	}
	if shared.Unsupported() {
		_ = shared.Release()
		t.Skip("platform cannot lock files")
	}
	if contender, err := TryAcquire(path); !errors.Is(err, ErrLocked) {
		if contender != nil {
			_ = contender.Release()
		}
		t.Errorf("TryAcquire() while a subprocess holds a shared lock error = %v, want ErrLocked", err)
	}
	if contender, err := TryAcquireExisting(path); !errors.Is(err, ErrLocked) {
		if contender != nil {
			_ = contender.Release()
		}
		t.Errorf("TryAcquireExisting() while a subprocess holds a shared lock error = %v, want ErrLocked", err)
	}
	if err := shared.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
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

	lock, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("TryAcquire() after the holder released error = %v", err)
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

func TestWindowsSharedHolderDeathHandsOffLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	cmd, stdin, _, done := startWindowsHolder(t, path, "shared")
	if contender, err := TryAcquire(path); !errors.Is(err, ErrLocked) {
		if contender != nil {
			_ = contender.Release()
		}
		t.Fatalf("TryAcquire() while the shared holder lives error = %v, want ErrLocked", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("killed holder exited without error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("killed holder did not exit")
	}

	lock, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("TryAcquire() after the shared holder died error = %v", err)
	}
	if lock.Unsupported() {
		t.Fatal("Unsupported() = true, want a real lock")
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
}
