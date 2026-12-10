//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/filelock"
)

const (
	testTmpDirName      = "0123456789abcdef"
	testOtherTmpDirName = "fedcba9876543210"

	// windowsUntrustedMountPoint is ERROR_UNTRUSTED_MOUNT_POINT (448, 0x1C0),
	// which x/sys does not name. Opening a path below a reparse point the system
	// does not trust, such as a junction on some volumes, fails with it.
	windowsUntrustedMountPoint = syscall.Errno(448)
)

// fakeTmpLockHandle is a filelock.Handle whose support the test chooses,
// standing in for a filesystem that cannot lock.
type fakeTmpLockHandle struct {
	unsupported bool
	released    bool
}

func (f *fakeTmpLockHandle) Release() error    { f.released = true; return nil }
func (f *fakeTmpLockHandle) Unsupported() bool { return f.unsupported }
func (f *fakeTmpLockHandle) Warning() string   { return "fake lock unavailable" }

// stubTmpLockAcquire swaps the coordination lock acquisition seam and returns
// the restore function for tests that must acquire again before the test ends.
func stubTmpLockAcquire(t *testing.T, fn func(context.Context, string) (filelock.Handle, error)) (restore func()) {
	t.Helper()
	prev := tmpLockAcquire
	tmpLockAcquire = fn
	restore = func() { tmpLockAcquire = prev }
	t.Cleanup(restore)
	return restore
}

// stubTmpLockProbe swaps the orphan sweep's liveness probe seam.
func stubTmpLockProbe(t *testing.T, fn func(string) (filelock.Handle, error)) {
	t.Helper()
	prev := tmpLockProbe
	tmpLockProbe = fn
	t.Cleanup(func() { tmpLockProbe = prev })
}

// errHandleClosed reports whether err is a stat on a closed file handle. Windows
// reports a closed handle as an invalid handle, not as os.ErrClosed.
func errHandleClosed(err error) bool {
	return errors.Is(err, os.ErrClosed) || errors.Is(err, windows.ERROR_INVALID_HANDLE)
}

// tmpLivenessLockFor returns the liveness lock path the protocol uses for name.
func tmpLivenessLockFor(t *testing.T, locksDir, parent, name string) string {
	t.Helper()
	_, dirLock, err := tmpLockPaths(locksDir, parent, resolveTmpDirParentPath)
	if err != nil {
		t.Fatalf("tmpLockPaths: %v", err)
	}
	return dirLock(name)
}

// createTestLockedTmpDir creates a session tmp directory through the protocol.
func createTestLockedTmpDir(t *testing.T, parent, locksDir, name string) (string, *os.File, filelock.Handle) {
	t.Helper()
	dir := filepath.Join(parent, name)
	owner, liveness, err := CreateLockedTmpDir(context.Background(), dir, locksDir)
	if err != nil {
		t.Fatalf("CreateLockedTmpDir(%s): %v", dir, err)
	}
	return dir, owner, liveness
}

func TestCreateLockedTmpDir_HoldsOwnerAndLiveness(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	if liveness.Unsupported() {
		t.Fatal("expected a real liveness lock")
	}
	info, err := os.Lstat(tmpDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("created tmp dir missing, info=%v err=%v", info, err)
	}
	ownerInfo, err := owner.Stat()
	if err != nil {
		t.Fatalf("owner handle stat: %v", err)
	}
	if !os.SameFile(info, ownerInfo) {
		t.Error("owner handle does not name the created tmp dir")
	}

	probe, err := filelock.TryAcquireExisting(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName))
	if !errors.Is(err, filelock.ErrLocked) {
		t.Errorf("live tmp dir liveness probe error = %v, want ErrLocked", err)
	}
	if probe != nil {
		_ = probe.Release()
	}

	if err := os.Remove(tmpDir); err == nil {
		t.Error("expected an empty but held tmp dir to resist deletion")
	}
	if err := os.Rename(tmpDir, tmpDir+".moved"); err == nil {
		t.Error("expected a held tmp dir to resist rename")
	}

	if err := RemoveLockedTmpDir(owner, liveness, tmpDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected the tmp dir to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !os.IsNotExist(err) {
		t.Errorf("expected the liveness lock file to be removed, stat err=%v", err)
	}
}

func TestCreateLockedTmpDir_LeavesCollisionUntouched(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir := filepath.Join(parent, testTmpDirName)
	if err := os.Mkdir(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir collision: %v", err)
	}
	keep := filepath.Join(tmpDir, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write collision file: %v", err)
	}

	owner, liveness, err := CreateLockedTmpDir(context.Background(), tmpDir, locksDir)
	if !errors.Is(err, ErrTmpDirExists) {
		t.Fatalf("CreateLockedTmpDir error = %v, want ErrTmpDirExists", err)
	}
	if owner != nil || liveness != nil {
		t.Error("expected no ownership for a collision")
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "keep" {
		t.Errorf("collision contents changed: data=%q err=%v", data, err)
	}
	if _, err := os.Stat(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !os.IsNotExist(err) {
		t.Errorf("expected no liveness lock for a collision, stat err=%v", err)
	}
}

func TestCreateLockedTmpDir_RejectsUnsupportedParentLock(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	fake := &fakeTmpLockHandle{unsupported: true}
	stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return fake, nil
	})

	tmpDir := filepath.Join(parent, testTmpDirName)
	owner, liveness, err := CreateLockedTmpDir(context.Background(), tmpDir, locksDir)
	if !errors.Is(err, ErrTmpDirLockUnsupported) {
		t.Fatalf("CreateLockedTmpDir error = %v, want ErrTmpDirLockUnsupported", err)
	}
	if !strings.Contains(err.Error(), "file locking is not supported for") {
		t.Errorf("CreateLockedTmpDir error = %v, want the unsupported-locking message", err)
	}
	if owner != nil || liveness != nil {
		t.Error("expected no ownership when the parent lock is unsupported")
	}
	if !fake.released {
		t.Error("expected the degraded parent lock to be released")
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected no tmp dir after an unsupported parent lock, stat err=%v", err)
	}
}

func TestCreateLockedTmpDir_RemovesDirWhenLivenessUnsupported(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	fake := &fakeTmpLockHandle{unsupported: true}
	calls := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		calls++
		if calls == 1 {
			return filelock.Acquire(ctx, path)
		}
		return fake, nil
	})

	tmpDir := filepath.Join(parent, testTmpDirName)
	owner, liveness, err := CreateLockedTmpDir(context.Background(), tmpDir, locksDir)
	if !errors.Is(err, ErrTmpDirLockUnsupported) {
		t.Fatalf("CreateLockedTmpDir error = %v, want ErrTmpDirLockUnsupported", err)
	}
	if owner != nil || liveness != nil {
		t.Error("expected no ownership when the liveness lock is unsupported")
	}
	if !fake.released {
		t.Error("expected the degraded liveness lock to be released")
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected the created dir to be removed, stat err=%v", err)
	}

	// The parent lock must be released even on the failure path.
	parentLock, _, err := tmpLockPaths(locksDir, parent, resolveTmpDirParentPath)
	if err != nil {
		t.Fatalf("tmpLockPaths: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(ctx, parentLock)
	if err != nil {
		t.Fatalf("parent lock still held after a failed create: %v", err)
	}
	_ = lock.Release()
}

// TestTmpDirLockChildProcess performs one filesystem operation named by the
// environment, so the parent test can observe what a separate process may do
// with a held tmp directory.
func TestTmpDirLockChildProcess(t *testing.T) {
	if os.Getenv("STEINER_TMP_LOCK_CHILD") != "1" {
		t.Skip("helper process only")
	}
	path := os.Getenv("STEINER_TMP_LOCK_CHILD_PATH")
	var err error
	switch os.Getenv("STEINER_TMP_LOCK_CHILD_OP") {
	case "remove":
		err = os.Remove(path)
	case "removeall":
		err = os.RemoveAll(path)
	case "rename":
		err = os.Rename(path, path+".child-moved")
	default:
		fmt.Fprintln(os.Stderr, "unknown child operation")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runTmpDirLockChild(t *testing.T, op, path string) error {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=TestTmpDirLockChildProcess")
	cmd.Env = append(os.Environ(),
		"STEINER_TMP_LOCK_CHILD=1",
		"STEINER_TMP_LOCK_CHILD_OP="+op,
		"STEINER_TMP_LOCK_CHILD_PATH="+path,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("child %s of the held tmp dir failed as expected: %v (%s)", op, err, strings.TrimSpace(string(out)))
	}
	return err
}

func TestCreateLockedTmpDir_DeniesChildProcessDeletion(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)

	for _, op := range []string{"remove", "removeall", "rename"} {
		if err := runTmpDirLockChild(t, op, tmpDir); err == nil {
			t.Errorf("child %s of the held tmp dir succeeded, want a sharing violation", op)
		}
	}
	if info, err := os.Lstat(tmpDir); err != nil || !info.IsDir() {
		t.Errorf("held tmp dir missing after the child attempts, info=%v err=%v", info, err)
	}
	if _, err := os.Lstat(tmpDir + ".child-moved"); !os.IsNotExist(err) {
		t.Errorf("expected no renamed child path, stat err=%v", err)
	}

	if err := RemoveLockedTmpDir(owner, liveness, tmpDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
}

func TestCleanupLockedTmpOrphans_KeepsLiveAndUnlockedUnknownDirs(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	liveDir, liveOwner, liveLiveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	crashedDir, crashedOwner, crashedLiveness := createTestLockedTmpDir(t, parent, locksDir, testOtherTmpDirName)
	// A crashed runtime leaves its directory behind with a free liveness lock.
	_ = crashedOwner.Close()
	_ = crashedLiveness.Release()
	noLockDir := filepath.Join(parent, "0000000000000000")
	if err := os.Mkdir(noLockDir, 0o755); err != nil {
		t.Fatalf("mkdir lockless dir: %v", err)
	}

	past := time.Now().Add(-72 * time.Hour)
	for _, dir := range []string{liveDir, crashedDir, noLockDir} {
		if err := os.Chtimes(dir, past, past); err != nil {
			t.Fatalf("age %s: %v", dir, err)
		}
	}

	if removed := CleanupLockedTmpOrphans(parent, locksDir, time.Hour); removed != 1 {
		t.Fatalf("CleanupLockedTmpOrphans = %d, want 1 (the crashed session)", removed)
	}
	if _, err := os.Stat(crashedDir); !os.IsNotExist(err) {
		t.Errorf("crashed tmp dir survived the sweep, stat err=%v", err)
	}
	if _, err := os.Stat(tmpLivenessLockFor(t, locksDir, parent, testOtherTmpDirName)); !os.IsNotExist(err) {
		t.Errorf("crashed tmp dir liveness lock survived the sweep, stat err=%v", err)
	}
	for _, keep := range []string{liveDir, noLockDir} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("sweep removed %s: %v", keep, err)
		}
	}

	if err := RemoveLockedTmpDir(liveOwner, liveLiveness, liveDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
}

func TestCleanupLockedTmpOrphans_SkipsUnsupportedLocks(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	past := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(tmpDir, past, past); err != nil {
		t.Fatalf("age tmp dir: %v", err)
	}

	stubTmpLockProbe(t, func(string) (filelock.Handle, error) {
		return &fakeTmpLockHandle{unsupported: true}, nil
	})
	if removed := CleanupLockedTmpOrphans(parent, locksDir, time.Hour); removed != 0 {
		t.Errorf("sweep with an unsupported liveness probe = %d, want 0", removed)
	}
	if _, err := os.Stat(tmpDir); err != nil {
		t.Errorf("unsupported probe removed the tmp dir: %v", err)
	}

	fake := &fakeTmpLockHandle{unsupported: true}
	stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return fake, nil
	})
	if removed := CleanupLockedTmpOrphans(parent, locksDir, time.Hour); removed != 0 {
		t.Errorf("sweep with an unsupported parent lock = %d, want 0", removed)
	}
	if _, err := os.Stat(tmpDir); err != nil {
		t.Errorf("unsupported parent lock removed the tmp dir: %v", err)
	}

	if err := RemoveLockedTmpDir(owner, liveness, tmpDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
}

func TestCleanupLockedTmpOrphans_RaceWithCreateAndRecreate(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	liveDir, liveOwner, liveLiveness := createTestLockedTmpDir(t, parent, locksDir, "live-session")
	past := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(liveDir, past, past); err != nil {
		t.Fatalf("age live tmp dir: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				CleanupLockedTmpOrphans(parent, locksDir, time.Hour)
			}
		}
	}()

	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("%016x", i)
		dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, name)
		if err := os.RemoveAll(dir); err == nil {
			t.Errorf("a live session tmp dir %s was removed while it was held", dir)
		}
		if err := RemoveLockedTmpDir(owner, liveness, dir, locksDir); err != nil {
			t.Fatalf("RemoveLockedTmpDir(%s): %v", dir, err)
		}
	}
	close(stop)
	wg.Wait()

	info, err := os.Lstat(liveDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("the live session tmp dir did not survive the sweeps, info=%v err=%v", info, err)
	}
	ownerInfo, err := liveOwner.Stat()
	if err == nil && !os.SameFile(info, ownerInfo) {
		t.Error("the live session tmp dir was replaced during the sweeps")
	}
	if _, err := filelock.TryAcquireExisting(tmpLivenessLockFor(t, locksDir, parent, "live-session")); !errors.Is(err, filelock.ErrLocked) {
		t.Errorf("the live session lost its liveness lock, probe error = %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatalf("read tmp parent: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "live-session" {
		t.Errorf("tmp parent holds %d leftover entries, want only the live session", len(entries))
	}

	if err := RemoveLockedTmpDir(liveOwner, liveLiveness, liveDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
}

func TestResetTmp_KeepsHeldTmpDirIdentity(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	if err := s.AdoptLockedTmpDir(owner, liveness, locksDir); err != nil {
		t.Fatalf("AdoptLockedTmpDir: %v", err)
	}
	before, err := os.Lstat(tmpDir)
	if err != nil {
		t.Fatalf("lstat tmp dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatalf("write tmp file: %v", err)
	}

	if err := s.ResetTmp(); err != nil {
		t.Fatalf("ResetTmp: %v", err)
	}
	after, err := os.Lstat(tmpDir)
	if err != nil {
		t.Fatalf("lstat tmp dir after reset: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("expected ResetTmp to keep the same directory identity")
	}
	if entries, err := os.ReadDir(tmpDir); err != nil || len(entries) != 0 {
		t.Errorf("expected an empty tmp dir, entries=%d err=%v", len(entries), err)
	}
	if _, err := filelock.TryAcquireExisting(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !errors.Is(err, filelock.ErrLocked) {
		t.Errorf("expected the dir to stay locked, probe error = %v", err)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected Cleanup to remove the tmp dir, stat err=%v", err)
	}
	if _, err := os.Stat(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !os.IsNotExist(err) {
		t.Errorf("expected Cleanup to delete the liveness lock file, stat err=%v", err)
	}
}

func TestResetTmp_RecreatesMissingTmpDir(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir := filepath.Join(parent, testTmpDirName)
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	s.tmpLocksDir = locksDir

	if err := s.ResetTmp(); err != nil {
		t.Fatalf("ResetTmp: %v", err)
	}
	if info, err := os.Lstat(tmpDir); err != nil || !info.IsDir() {
		t.Fatalf("expected the tmp dir to be recreated, info=%v err=%v", info, err)
	}
	if s.tmpLock == nil || s.tmpLiveness == nil {
		t.Fatal("expected the recreated tmp dir to be locked")
	}
	if _, err := filelock.TryAcquireExisting(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !errors.Is(err, filelock.ErrLocked) {
		t.Errorf("recreated tmp dir is not locked, probe error = %v", err)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected Cleanup to remove the recreated tmp dir, stat err=%v", err)
	}
}

// TestResetTmp_RecreatesMissingTmpDirWithoutLocksDir keeps the pre-protocol
// Windows behaviour while the lock protocol is unwired: a lost tmp directory is
// recreated, together with any missing parent directories, and the session
// carries on unprotected instead of failing.
func TestResetTmp_RecreatesMissingTmpDirWithoutLocksDir(t *testing.T) {
	root := t.TempDir()
	tmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", testTmpDirName)
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, root, root, "", tmpDir)

	if bindable, err := s.ensureTmpDir(); err != nil || !bindable {
		t.Fatalf("ensureTmpDir on a missing tmp dir = (%v, %v), want (true, nil)", bindable, err)
	}
	if info, err := os.Lstat(tmpDir); err != nil || !info.IsDir() {
		t.Fatalf("expected the tmp dir to be recreated, info=%v err=%v", info, err)
	}
	if !s.tmpLockUnsupported || s.tmpLock != nil || s.tmpLiveness != nil {
		t.Fatalf("expected an unprotected recreated dir, unsupported=%v lock=%v liveness=%v", s.tmpLockUnsupported, s.tmpLock, s.tmpLiveness)
	}
	if err := s.ResetTmp(); err != nil {
		t.Fatalf("ResetTmp: %v", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected Cleanup to remove the unprotected tmp dir, stat err=%v", err)
	}
}

// TestEnsureTmpDir_ConfiguredUnsupportedLockFailsClosed proves that a session
// wired to the Windows lock protocol never degrades to the pre-protocol
// unprotected directory: when the filesystem cannot lock, the acquisition error
// propagates and the tmp dir is not bound.
func TestEnsureTmpDir_ConfiguredUnsupportedLockFailsClosed(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir := filepath.Join(parent, testTmpDirName)
	if err := os.Mkdir(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir tmp dir: %v", err)
	}
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	s.tmpLocksDir = locksDir
	stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return &fakeTmpLockHandle{unsupported: true}, nil
	})

	bindable, err := s.ensureTmpDir()
	if !errors.Is(err, ErrTmpDirLockUnsupported) {
		t.Fatalf("ensureTmpDir with an unsupported configured lock = (%v, %v), want ErrTmpDirLockUnsupported", bindable, err)
	}
	if bindable {
		t.Error("a configured session reported an unlocked tmp dir bindable")
	}
	if s.tmpLockUnsupported {
		t.Error("a configured session recorded the lock failure as the unwired unsupported state")
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Errorf("a failed configured lock left ownership stored: lock=%v liveness=%v", s.tmpLock, s.tmpLiveness)
	}
	bound, err := s.commandTmpDir(false)
	if !errors.Is(err, ErrTmpDirLockUnsupported) || bound != "" {
		t.Errorf("commandTmpDir = (%q, %v), want no tmp dir bind and ErrTmpDirLockUnsupported", bound, err)
	}
}

// TestRecoverTmpDir_ParentLockFailureKeepsHeldOwnership checks that a recovery
// which cannot take the parent lock leaves the session's existing ownership in
// place instead of dropping handles it never released.
func TestRecoverTmpDir_ParentLockFailureKeepsHeldOwnership(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, _, owner := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	liveness := s.tmpLiveness

	lockErr := errors.New("parent lock denied")
	restore := stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return nil, lockErr
	})
	if err := s.adoptTmpDirLockLocked(); !errors.Is(err, lockErr) {
		t.Fatalf("re-lock with a denied parent lock error = %v, want %v", err, lockErr)
	}
	restore()

	if s.tmpLock != owner || s.tmpLiveness != liveness {
		t.Fatal("a failed parent lock dropped the session's held ownership")
	}
	if _, err := owner.Stat(); err != nil {
		t.Errorf("owner handle was released by a failed re-lock: %v", err)
	}
	if _, err := filelock.TryAcquireExisting(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !errors.Is(err, filelock.ErrLocked) {
		t.Errorf("liveness lock was lost to a failed re-lock, probe error = %v", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

// TestRecoverTmpDir_ReplacementFailureClearsStaleOwnership checks that a
// recovery which released the previous hold and then failed to take the
// replacement leaves the sandbox holding nothing, rather than closed handles it
// would report as a live hold, and that the next ensure re-adopts the directory
// with both holds before it binds.
func TestRecoverTmpDir_ReplacementFailureClearsStaleOwnership(t *testing.T) {
	t.Run("released handles are not stored", func(t *testing.T) {
		parent, locksDir := t.TempDir(), t.TempDir()
		s, dir, owner := sandboxWithAdoptedTmpDir(t, parent, locksDir)
		livenessLock := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)

		lockErr := errors.New("liveness lock denied")
		calls := 0
		restore := stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
			calls++
			if calls == 1 {
				return filelock.Acquire(ctx, path)
			}
			return nil, lockErr
		})
		if err := s.adoptTmpDirLockLocked(); !errors.Is(err, lockErr) {
			t.Fatalf("re-lock with a denied liveness lock error = %v, want %v", err, lockErr)
		}
		restore()

		if s.tmpLock != nil || s.tmpLiveness != nil {
			t.Fatal("a failed replacement left released handles stored in the sandbox")
		}
		if _, err := owner.Stat(); !errHandleClosed(err) {
			t.Errorf("previous owner handle still open after a failed replacement, Stat error = %v", err)
		}
		probe, err := filelock.TryAcquireExisting(livenessLock)
		if err != nil {
			t.Fatalf("previous liveness lock survived a failed replacement: %v", err)
		}
		_ = probe.Release()

		if err := s.Cleanup(); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the tmp dir the sandbox no longer holds: %v", err)
		}
	})

	t.Run("retry binds only with both holds", func(t *testing.T) {
		parent, locksDir := t.TempDir(), t.TempDir()
		dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
		// A crashed session leaves its directory behind with a free lock.
		_ = owner.Close()
		_ = liveness.Release()
		s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", dir)
		s.tmpLocksDir = locksDir

		lockErr := errors.New("liveness lock denied")
		calls := 0
		restore := stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
			calls++
			if calls%2 == 1 {
				return filelock.Acquire(ctx, path)
			}
			return nil, lockErr
		})
		if bindable, err := s.ensureTmpDir(); !errors.Is(err, lockErr) || bindable {
			t.Fatalf("ensure with a denied liveness lock = (%v, %v), want no bind and %v", bindable, err, lockErr)
		}
		restore()
		if s.tmpLock != nil || s.tmpLiveness != nil {
			t.Fatal("a failed adoption left handles stored in the sandbox")
		}

		bindable, err := s.ensureTmpDir()
		if err != nil || !bindable {
			t.Fatalf("ensure after the failure = (%v, %v), want (true, nil)", bindable, err)
		}
		if s.tmpLock == nil || s.tmpLiveness == nil {
			t.Fatal("ensure bound the tmp dir without both holds")
		}
		if _, err := filelock.TryAcquireExisting(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !errors.Is(err, filelock.ErrLocked) {
			t.Errorf("re-adopted tmp dir is not locked, probe error = %v", err)
		}
		if err := s.Cleanup(); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
	})
}

// TestAcquireTmpDirOwnershipWindows_FailedAdoptionKeepsLivenessFile checks that
// an adoption which cannot open the owner handle leaves the directory's existing
// liveness lock file alone, so the orphan sweep still recognizes the directory.
func TestAcquireTmpDirOwnershipWindows_FailedAdoptionKeepsLivenessFile(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	dir := filepath.Join(parent, testTmpDirName)
	livenessPath := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)
	// A crashed session leaves its liveness lock file behind without a directory
	// at the path, so opening the owner handle fails.
	lock, err := filelock.Acquire(context.Background(), livenessPath)
	if err != nil {
		t.Fatalf("create the existing liveness lock file: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release the existing liveness lock file: %v", err)
	}

	if _, err := acquireTmpDirOwnershipWindows(dir, locksDir, tmpDirOwnership{}); err == nil {
		t.Fatal("expected adoption of a missing tmp dir to fail")
	}
	if _, err := os.Lstat(livenessPath); err != nil {
		t.Errorf("a failed adoption removed the existing liveness lock file: %v", err)
	}
}

// TestTmpDirLockAcquire_UsesOneBoundedWait checks that internal recovery
// acquisitions run against one short deadline instead of waiting without bound,
// without making the suite wait for the real timeout.
func TestTmpDirLockAcquire_UsesOneBoundedWait(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	configured := tmpLockWaitTimeout
	tmpLockWaitTimeout = 20 * time.Millisecond
	t.Cleanup(func() { tmpLockWaitTimeout = configured })

	var contexts []context.Context
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		contexts = append(contexts, ctx)
		if len(contexts) == 1 {
			return filelock.Acquire(ctx, path)
		}
		<-ctx.Done()
		return nil, fmt.Errorf("wait for lock file: %w", ctx.Err())
	})

	tmpDir := filepath.Join(parent, testTmpDirName)
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	s.tmpLocksDir = locksDir
	start := time.Now()
	err := s.ResetTmp()
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ResetTmp with a held parent lock error = %v, want a deadline", err)
	}
	if elapsed > 10*time.Second {
		t.Errorf("bounded lock wait took %v, want it to end at the configured deadline", elapsed)
	}
	if len(contexts) != 2 {
		t.Fatalf("lock acquisitions = %d, want the parent lock and the liveness lock", len(contexts))
	}
	if contexts[0] != contexts[1] {
		t.Error("parent and liveness acquisitions did not share one bounded context")
	}
	if _, ok := contexts[0].Deadline(); !ok {
		t.Error("internal lock acquisition ran without a deadline")
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("a failed recovery left its half-created tmp dir behind, stat err=%v", err)
	}
}

func TestAdoptLockedTmpDir_RejectsMismatchedOwner(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	otherOwner, err := openTmpDirOwner(t.TempDir())
	if err != nil {
		t.Fatalf("open owner of another dir: %v", err)
	}
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	if err := s.AdoptLockedTmpDir(otherOwner, liveness, locksDir); !errors.Is(err, errTmpDirNotOwned) {
		t.Fatalf("AdoptLockedTmpDir error = %v, want errTmpDirNotOwned", err)
	}
	if s.tmpLock != nil || s.tmpLiveness != nil || s.tmpLocksDir != "" {
		t.Error("a rejected adoption must leave the sandbox unmodified")
	}
	_ = otherOwner.Close()

	if err := RemoveLockedTmpDir(owner, liveness, tmpDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
}

func TestAdoptLockedTmpDir_RejectsUnsupportedLiveness(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	tmpDir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	if err := s.AdoptLockedTmpDir(owner, &fakeTmpLockHandle{unsupported: true}, locksDir); err == nil {
		t.Fatal("expected an unsupported liveness lock to be rejected")
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Error("a rejected adoption must leave the sandbox unmodified")
	}

	if err := RemoveLockedTmpDir(owner, liveness, tmpDir, locksDir); err != nil {
		t.Fatalf("RemoveLockedTmpDir: %v", err)
	}
}

// TestTmpDirStateLocked_RejectsJunction checks that a junction standing in for
// the session tmp dir is never adopted, emptied or removed: the protocol
// follows no reparse point.
func TestTmpDirStateLocked_RejectsJunction(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	target := t.TempDir()
	keep := filepath.Join(target, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write junction target file: %v", err)
	}
	link := filepath.Join(parent, testTmpDirName)
	if out, err := exec.CommandContext(context.Background(), "cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", link)
	if err := s.ResetTmp(); err != nil {
		t.Fatalf("ResetTmp: %v", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "keep" {
		t.Errorf("ResetTmp followed the junction: data=%q err=%v", data, err)
	}
	if bindable, err := s.ensureTmpDir(); err != nil || bindable {
		t.Errorf("ensureTmpDir on a junction = (%v, %v), want (false, nil)", bindable, err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("Cleanup followed the junction: %v", err)
	}

	owner, err := openTmpDirOwner(target)
	if err != nil {
		t.Fatalf("open junction target: %v", err)
	}
	defer func() { _ = owner.Close() }()
	adopter := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", link)
	if err := adopter.AdoptLockedTmpDir(owner, &fakeTmpLockHandle{}, locksDir); !errors.Is(err, errTmpDirNotOwned) {
		t.Errorf("AdoptLockedTmpDir through a junction error = %v, want errTmpDirNotOwned", err)
	}
}

// sandboxWithAdoptedTmpDir creates a locked tmp directory and adopts it, so a
// test can drive teardown through the Sandbox path.
func sandboxWithAdoptedTmpDir(t *testing.T, parent, locksDir string) (*Sandbox, string, *os.File) {
	t.Helper()
	dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", dir)
	if err := s.AdoptLockedTmpDir(owner, liveness, locksDir); err != nil {
		t.Fatalf("AdoptLockedTmpDir: %v", err)
	}
	return s, dir, owner
}

func TestCleanupWindows_TakesParentLockBeforeClosingHandles(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, dir, owner := sandboxWithAdoptedTmpDir(t, parent, locksDir)

	parentLockCalls := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		parentLockCalls++
		if _, err := owner.Stat(); err != nil {
			t.Errorf("owner handle was closed before the parent lock was taken: %v", err)
		}
		return filelock.Acquire(ctx, path)
	})

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if parentLockCalls != 1 {
		t.Errorf("parent lock acquisitions during teardown = %d, want 1", parentLockCalls)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("expected the tmp dir to be removed, stat err=%v", err)
	}
}

func TestCleanupWindows_FailsClosedWhenParentLockUnavailable(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, dir, owner := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	livenessLock := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)

	lockErr := errors.New("parent lock denied")
	stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return nil, lockErr
	})

	if err := s.Cleanup(); !errors.Is(err, lockErr) {
		t.Fatalf("Cleanup error = %v, want the parent lock failure", err)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Errorf("teardown that could not lock the parent removed the tmp dir: %v", err)
	}
	if _, err := os.Lstat(livenessLock); err != nil {
		t.Errorf("teardown that could not lock the parent removed the liveness lock file: %v", err)
	}
	if _, err := owner.Stat(); !errHandleClosed(err) {
		t.Errorf("owner handle still open after a failed teardown: Stat error = %v", err)
	}
	probe, err := filelock.TryAcquireExisting(livenessLock)
	if err != nil {
		t.Fatalf("liveness lock file is not free after a failed teardown: %v", err)
	}
	_ = probe.Release()
}

// tmpParentLockFor returns the parent lock path the protocol uses for parent.
func tmpParentLockFor(t *testing.T, locksDir, parent string) string {
	t.Helper()
	parentLock, _, err := tmpLockPaths(locksDir, parent, resolveTmpDirParentPath)
	if err != nil {
		t.Fatalf("tmpLockPaths: %v", err)
	}
	return parentLock
}

// windowsShortPath returns the 8.3 short form of path, skipping the test when
// the volume does not generate short names.
func windowsShortPath(t *testing.T, path string) string {
	t.Helper()
	longp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("encode path: %v", err)
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(longp, &buf[0], uint32(len(buf)))
	if err != nil || int(n) >= len(buf) {
		t.Skipf("8.3 short names unavailable: n=%d err=%v", n, err)
	}
	short := windows.UTF16ToString(buf[:n])
	if strings.EqualFold(short, path) {
		t.Skip("volume does not generate 8.3 short names")
	}
	return short
}

func TestResolveTmpDirParentPath_UnifiesAliases(t *testing.T) {
	parent := t.TempDir()
	locksDir := t.TempDir()
	want, err := resolveTmpDirParentPath(parent)
	if err != nil {
		t.Fatalf("resolveTmpDirParentPath: %v", err)
	}
	if strings.HasPrefix(want, `\\?\`) {
		t.Errorf("resolved path keeps the long-path prefix: %q", want)
	}

	t.Run("case alias", func(t *testing.T) {
		upper, err := resolveTmpDirParentPath(strings.ToUpper(parent))
		if err != nil {
			t.Skipf("case alias unavailable on this volume: %v", err)
		}
		if upper != want {
			t.Errorf("case alias resolved to %q, want %q", upper, want)
		}
		if got, expected := tmpParentLockFor(t, locksDir, strings.ToUpper(parent)), tmpParentLockFor(t, locksDir, parent); got != expected {
			t.Errorf("case alias parent lock = %q, want %q", got, expected)
		}
	})

	t.Run("junction alias", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "parent-link")
		if out, err := exec.CommandContext(context.Background(), "cmd", "/c", "mklink", "/J", link, parent).CombinedOutput(); err != nil {
			t.Skipf("mklink /J unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		linked, err := resolveTmpDirParentPath(link)
		if errors.Is(err, windowsUntrustedMountPoint) {
			t.Skipf("junction traversal is rejected on this Windows configuration: %v", err)
		}
		if err != nil {
			t.Fatalf("resolve junction alias: %v", err)
		}
		if linked != want {
			t.Errorf("junction alias resolved to %q, want %q", linked, want)
		}
		if got, expected := tmpParentLockFor(t, locksDir, link), tmpParentLockFor(t, locksDir, parent); got != expected {
			t.Errorf("junction alias parent lock = %q, want %q", got, expected)
		}
	})

	t.Run("8.3 alias", func(t *testing.T) {
		short := windowsShortPath(t, parent)
		resolved, err := resolveTmpDirParentPath(short)
		if err != nil {
			t.Fatalf("resolve 8.3 alias %q: %v", short, err)
		}
		if resolved != want {
			t.Errorf("8.3 alias resolved to %q, want %q", resolved, want)
		}
	})
}
