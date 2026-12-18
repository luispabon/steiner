//go:build unix && !aix

package filelock

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const helperEnv = "STEINER_FILELOCK_HELPER"
const helperModeEnv = "STEINER_FILELOCK_HELPER_MODE"

// TestUnixLockHelper is the subprocess entry point for the holder tests. The
// parent sets helperEnv to the lock path and helperModeEnv to "shared" or
// "exclusive", then drives the holder over stdin.
func TestUnixLockHelper(t *testing.T) {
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

func startUnixHolder(t *testing.T, path, mode string) (*exec.Cmd, io.WriteCloser, <-chan string, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUnixLockHelper$")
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

func TestAcquireSharedCoexistsIndependentHandles(t *testing.T) {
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

func TestSharedLockBlocksExclusiveTry(t *testing.T) {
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

func TestExclusiveLockMakesAcquireSharedWait(t *testing.T) {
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

func TestTryAcquireCreatesRestrictiveLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	lock, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("TryAcquire() error = %v", err)
	}
	defer func() {
		if err := lock.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
	}()
	if lock.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("lock file mode = %o, want 600", got)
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
}

func TestTryAcquireMakesOneAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	calls := 0
	fd := -1
	flock := func(gotFD, _ int) error {
		calls++
		fd = gotFD
		return unix.EWOULDBLOCK
	}
	lock, err := tryAcquire(path, flock)
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("tryAcquire() error = %v, want ErrLocked", err)
	}
	if lock != nil {
		t.Errorf("tryAcquire() lock = %v, want nil on contention", lock)
	}
	if calls != 1 {
		t.Errorf("flock calls = %d, want exactly 1 non-blocking attempt", calls)
	}
	assertDescriptorClosed(t, fd)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("stat lock file after tryAcquire() error = %v, want the created lock file to stay", err)
	}
}

func TestLockModeThreadsFlockFlags(t *testing.T) {
	tests := []struct {
		name    string
		call    func(path string, flock flockFunc) (*Lock, error)
		wantHow int
	}{
		{
			name: "Acquire",
			call: func(path string, flock flockFunc) (*Lock, error) {
				return acquire(context.Background(), path, lockExclusive, flock)
			},
			wantHow: unix.LOCK_EX | unix.LOCK_NB,
		},
		{
			name: "AcquireShared",
			call: func(path string, flock flockFunc) (*Lock, error) {
				return acquire(context.Background(), path, lockShared, flock)
			},
			wantHow: unix.LOCK_SH | unix.LOCK_NB,
		},
		{
			name:    "TryAcquire",
			call:    tryAcquire,
			wantHow: unix.LOCK_EX | unix.LOCK_NB,
		},
		{
			name:    "TryAcquireExisting",
			call:    tryAcquireExisting,
			wantHow: unix.LOCK_EX | unix.LOCK_NB,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worktree.lock")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatalf("write lock file: %v", err)
			}
			var gotHow []int
			flock := func(_ int, how int) error {
				gotHow = append(gotHow, how)
				return nil
			}
			lock, err := tt.call(path, flock)
			if err != nil {
				t.Fatalf("%s() error = %v", tt.name, err)
			}
			if len(gotHow) != 1 {
				t.Fatalf("flock calls = %d, want 1", len(gotHow))
			}
			if gotHow[0] != tt.wantHow {
				t.Errorf("%s() flock flags = %#x, want %#x", tt.name, gotHow[0], tt.wantHow)
			}
			if err := lock.Release(); err != nil {
				t.Errorf("Release() error = %v", err)
			}
		})
	}
}

func TestAcquireSharedDegradesWhenLockingUnsupported(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "no locks available", err: unix.ENOLCK},
		{name: "operation not supported", err: unix.EOPNOTSUPP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worktree.lock")
			fd := -1
			flock := func(gotFD, _ int) error {
				fd = gotFD
				return tt.err
			}
			lock, err := acquire(context.Background(), path, lockShared, flock)
			if err != nil {
				t.Fatalf("acquire() error = %v, want no error for an unsupported lock", err)
			}
			if !lock.Unsupported() {
				t.Fatal("Unsupported() = false, want true when the filesystem cannot lock")
			}
			warning := lock.Warning()
			if !strings.Contains(warning, path) || !strings.Contains(warning, tt.err.Error()) {
				t.Errorf("Warning() = %q, want the path and the unsupported cause", warning)
			}
			assertDescriptorClosed(t, fd)
			if err := lock.Release(); err != nil {
				t.Errorf("Release() error = %v", err)
			}
		})
	}
}

func TestTryAcquireDegradesWhenLockingUnsupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	fd := -1
	lock, err := tryAcquire(path, func(gotFD, _ int) error {
		fd = gotFD
		return unix.ENOLCK
	})
	if err != nil {
		t.Fatalf("tryAcquire() error = %v, want no error for an unsupported lock", err)
	}
	if !lock.Unsupported() {
		t.Fatal("Unsupported() = false, want true when the filesystem cannot lock")
	}
	warning := lock.Warning()
	if !strings.Contains(warning, path) || !strings.Contains(warning, unix.ENOLCK.Error()) {
		t.Errorf("Warning() = %q, want the path and the unsupported cause", warning)
	}
	assertDescriptorClosed(t, fd)
	if err := lock.Release(); err != nil {
		t.Errorf("Release() error = %v", err)
	}
}

func TestTryAcquireReportsOtherLockErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	fd := -1
	lock, err := tryAcquire(path, func(gotFD, _ int) error {
		fd = gotFD
		return unix.EIO
	})
	if !errors.Is(err, unix.EIO) {
		t.Fatalf("tryAcquire() error = %v, want it to wrap EIO", err)
	}
	if lock != nil {
		t.Errorf("tryAcquire() lock = %v, want nil on error", lock)
	}
	assertDescriptorClosed(t, fd)
}

func TestAcquireSharedSeesSubprocessSharedHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	_, stdin, lines, done := startUnixHolder(t, path, "shared")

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

func TestSharedHolderDeathHandsOffLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree.lock")
	cmd, stdin, _, done := startUnixHolder(t, path, "shared")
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
