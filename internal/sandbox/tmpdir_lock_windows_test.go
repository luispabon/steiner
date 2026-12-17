//go:build windows

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// fakeTmpLockHandle is a filelock.Handle whose support and release result the
// test chooses, standing in for a filesystem that cannot lock.
type fakeTmpLockHandle struct {
	unsupported bool
	released    bool
	releaseErr  error
}

func (f *fakeTmpLockHandle) Release() error    { f.released = true; return f.releaseErr }
func (f *fakeTmpLockHandle) Unsupported() bool { return f.unsupported }
func (f *fakeTmpLockHandle) Warning() string   { return "fake lock unavailable" }

// failingTmpLockHandle is a filelock.Handle whose release reports err and counts
// attempts, standing in for a held handle that cannot be released.
type failingTmpLockHandle struct {
	releaseErr error
	releases   int
}

func (f *failingTmpLockHandle) Release() error {
	f.releases++
	return f.releaseErr
}
func (f *failingTmpLockHandle) Unsupported() bool { return false }
func (f *failingTmpLockHandle) Warning() string   { return "" }

// releasingTmpLockHandle releases the wrapped handle and then reports err, so a
// test can fail a release that still happens.
type releasingTmpLockHandle struct {
	filelock.Handle
	releaseErr error
}

func (h *releasingTmpLockHandle) Release() error {
	if err := h.Handle.Release(); err != nil {
		return err
	}
	return h.releaseErr
}

// countingTmpLockHandle counts releases while releasing the wrapped handle.
type countingTmpLockHandle struct {
	filelock.Handle
	releases int
}

func (h *countingTmpLockHandle) Release() error {
	h.releases++
	return h.Handle.Release()
}

// creatingFailTmpLockHandle creates its lock file on release and reports err,
// so a degraded handle's failed release leaves a real artifact behind.
type creatingFailTmpLockHandle struct {
	path       string
	releaseErr error
}

func (h *creatingFailTmpLockHandle) Release() error {
	if err := os.WriteFile(h.path, nil, 0o600); err != nil {
		return err
	}
	return h.releaseErr
}
func (h *creatingFailTmpLockHandle) Unsupported() bool { return true }
func (h *creatingFailTmpLockHandle) Warning() string   { return "fake lock unavailable" }

// stubTmpOwnerClose swaps the owner-close seam, still closing the real handle,
// and returns a function reporting the attempt count. err replaces the real
// close result for every handle, so a test can inject the failure Windows rarely
// reports.
func stubTmpOwnerClose(t *testing.T, err error) func() int {
	return stubTmpOwnerCloseMatching(t, err, func(*os.File) bool { return true })
}

// stubTmpOwnerCloseMatching is stubTmpOwnerClose for a test that injects the
// error only on selected handles. match decides which close receives err.
func stubTmpOwnerCloseMatching(t *testing.T, err error, match func(*os.File) bool) func() int {
	t.Helper()
	prev := tmpOwnerClose
	calls := 0
	tmpOwnerClose = func(owner *os.File) error {
		calls++
		closeErr := owner.Close()
		if match(owner) && err != nil {
			return err
		}
		return closeErr
	}
	t.Cleanup(func() { tmpOwnerClose = prev })
	return func() int { return calls }
}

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

func TestRemoveLockedOrphan_WarnsWhenLockFileRemovalFails(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, testTmpDirName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir orphan dir: %v", err)
	}
	past := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(dir, past, past); err != nil {
		t.Fatalf("age orphan dir: %v", err)
	}
	// A non-empty directory at the lock path makes os.Remove fail deterministically.
	lockPath := filepath.Join(t.TempDir(), "lock")
	if err := os.Mkdir(lockPath, 0o755); err != nil {
		t.Fatalf("mkdir lock path: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lockPath, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write lock path child: %v", err)
	}

	stubTmpLockProbe(t, func(string) (filelock.Handle, error) {
		return &fakeTmpLockHandle{}, nil
	})
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	removed := removeLockedOrphan(dir, func(string) string { return lockPath }, time.Now().Add(-time.Hour))
	if !removed {
		t.Error("removeLockedOrphan = false, want true after removing the orphan dir")
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("orphan dir survived removal, stat err=%v", err)
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Errorf("unremovable lock path was deleted: %v", err)
	}

	records := decodeSlogRecords(t, &logs)
	if len(records) != 1 {
		t.Fatalf("log records = %v, want exactly one WARN record", records)
	}
	record := records[0]
	if record["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", record["level"])
	}
	if record["msg"] != "cannot remove orphaned tmp dir lock file" {
		t.Errorf("msg = %v, want cannot remove orphaned tmp dir lock file", record["msg"])
	}
	if record["dir"] != dir {
		t.Errorf("dir = %v, want %s", record["dir"], dir)
	}
	if record["path"] != lockPath {
		t.Errorf("path = %v, want %s", record["path"], lockPath)
	}
	if errAttr, ok := record["error"].(string); !ok || errAttr == "" {
		t.Errorf("error = %v, want a non-empty error string", record["error"])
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
	restoreAcquire := stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return fake, nil
	})
	if removed := CleanupLockedTmpOrphans(parent, locksDir, time.Hour); removed != 0 {
		t.Errorf("sweep with an unsupported parent lock = %d, want 0", removed)
	}
	if _, err := os.Stat(tmpDir); err != nil {
		t.Errorf("unsupported parent lock removed the tmp dir: %v", err)
	}
	// The injection covers only the sweep: the teardown below takes the real
	// parent lock, which an unsupported fake would refuse.
	restoreAcquire()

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

func TestReleaseTmpDirOwnershipChecked_AttemptsBothReleases(t *testing.T) {
	ownerErr := errors.New("close owner denied")
	livenessErr := errors.New("release liveness denied")
	cases := []struct {
		name        string
		ownerErr    error
		livenessErr error
	}{
		{name: "clean"},
		{name: "owner", ownerErr: ownerErr},
		{name: "liveness", livenessErr: livenessErr},
		{name: "both", ownerErr: ownerErr, livenessErr: livenessErr},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubTmpOwnerClose(t, tc.ownerErr)
			owner, err := os.CreateTemp(t.TempDir(), "owner")
			if err != nil {
				t.Fatalf("create owner handle: %v", err)
			}
			liveness := &failingTmpLockHandle{releaseErr: tc.livenessErr}

			err = releaseTmpDirOwnershipChecked(tmpDirOwnership{owner: owner, liveness: liveness})

			if got := calls(); got != 1 {
				t.Errorf("owner close attempts = %d, want 1", got)
			}
			if liveness.releases != 1 {
				t.Errorf("liveness release attempts = %d, want 1", liveness.releases)
			}
			if tc.ownerErr != nil {
				if !errors.Is(err, tc.ownerErr) {
					t.Errorf("error = %v, want the owner close error", err)
				}
				if !strings.Contains(err.Error(), "close sandbox tmp dir owner") {
					t.Errorf("error = %v, want it to name the owner close", err)
				}
			}
			if tc.livenessErr != nil {
				if !errors.Is(err, tc.livenessErr) {
					t.Errorf("error = %v, want the liveness release error", err)
				}
				if !strings.Contains(err.Error(), "release sandbox tmp dir liveness lock") {
					t.Errorf("error = %v, want it to name the liveness release", err)
				}
			}
			if tc.ownerErr == nil && tc.livenessErr == nil && err != nil {
				t.Errorf("clean release error = %v, want nil", err)
			}
		})
	}
}

// TestAcquireTmpDirOwnershipWindows_PreviousReleaseFailureClearsOwnership
// proves a failed previous release is attempted once, clears both stored holds
// and skips the replacement, because the released handles are uncertain.
func TestAcquireTmpDirOwnershipWindows_PreviousReleaseFailureClearsOwnership(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, dir, owner := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	realLiveness := s.tmpLiveness
	t.Cleanup(func() { _ = realLiveness.Release() })
	livenessErr := errors.New("liveness release denied")
	liveness := &failingTmpLockHandle{releaseErr: livenessErr}
	s.tmpLiveness = liveness
	parentErr := errors.New("parent release denied")

	calls := 0
	restore := stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		calls++
		lock, err := filelock.Acquire(ctx, path)
		if err != nil {
			return nil, err
		}
		return &releasingTmpLockHandle{Handle: lock, releaseErr: parentErr}, nil
	})
	err := s.adoptTmpDirLockLocked()
	restore()

	if calls != 1 {
		t.Errorf("lock acquisitions = %d, want only the parent lock", calls)
	}
	for _, want := range []error{livenessErr, parentErr, ErrSandboxCleanup} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if liveness.releases != 1 {
		t.Errorf("previous liveness release attempts = %d, want 1", liveness.releases)
	}
	if _, statErr := owner.Stat(); !errHandleClosed(statErr) {
		t.Errorf("previous owner handle still open, Stat error = %v", statErr)
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Fatal("a failed previous release left ownership stored in the sandbox")
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Errorf("remove the tmp dir the sandbox no longer holds: %v", err)
	}
}

// TestAcquireTmpDirOwnershipWindows_ReplacementFailureJoinsParentRelease proves
// the replacement failure and the parent release failure survive together and
// that a later ensure reacquires both holds before binding.
func TestAcquireTmpDirOwnershipWindows_ReplacementFailureJoinsParentRelease(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, _, _ := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	lockErr := errors.New("liveness lock denied")
	parentErr := errors.New("parent release denied")

	calls := 0
	restore := stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		calls++
		if calls == 1 {
			lock, err := filelock.Acquire(ctx, path)
			if err != nil {
				return nil, err
			}
			return &releasingTmpLockHandle{Handle: lock, releaseErr: parentErr}, nil
		}
		return nil, lockErr
	})
	err := s.adoptTmpDirLockLocked()
	restore()

	if calls != 2 {
		t.Errorf("lock acquisitions = %d, want the parent and the rejected liveness locks", calls)
	}
	for _, want := range []error{lockErr, parentErr, ErrSandboxCleanup} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Fatal("a failed replacement left handles stored in the sandbox")
	}
	if errors.Is(err, errTmpOwnershipUncertain) {
		t.Fatalf("a replacement parent release failure is not terminal: %v", err)
	}
	if s.tmpReleaseErr != nil {
		t.Fatalf("a replacement parent release failure recorded a terminal error: %v", s.tmpReleaseErr)
	}

	bindable, err := s.ensureTmpDir()
	if err != nil || !bindable {
		t.Fatalf("ensure after the failure = (%v, %v), want (true, nil)", bindable, err)
	}
	if s.tmpLock == nil || s.tmpLiveness == nil {
		t.Fatal("ensure bound the tmp dir without both holds")
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

// TestInstallTmpDirOwnershipWindows_RejectsPathAndReleasesNext proves a rejected
// final identity releases the already-acquired handles once, keeps nothing and
// deletes nothing, including when the parent lock cannot be reacquired.
func TestInstallTmpDirOwnershipWindows_RejectsPathAndReleasesNext(t *testing.T) {
	t.Run("parent lock unavailable", func(t *testing.T) {
		parent, locksDir := t.TempDir(), t.TempDir()
		dir := filepath.Join(parent, testTmpDirName)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir tmp dir: %v", err)
		}
		owner, err := openTmpDirOwner(dir)
		if err != nil {
			t.Fatalf("open owner handle: %v", err)
		}
		lockErr := errors.New("parent lock denied")
		restore := stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
			return nil, lockErr
		})

		remaining, err := installTmpDirOwnershipWindows(t.TempDir(), locksDir, tmpDirOwnership{owner: owner, liveness: &failingTmpLockHandle{}}, tmpDirOwnership{})
		restore()

		if !errors.Is(err, errTmpDirNotOwned) || !errors.Is(err, lockErr) {
			t.Fatalf("error = %v, want errTmpDirNotOwned and the parent lock failure", err)
		}
		if errors.Is(err, ErrSandboxCleanup) {
			t.Errorf("error = %v, a parent lock failure alone is not an uncertain release", err)
		}
		if errors.Is(err, errTmpOwnershipUncertain) {
			t.Errorf("error = %v, a parent lock failure alone is not an uncertain ownership release", err)
		}
		if remaining.owner != nil || remaining.liveness != nil {
			t.Error("a rejected ownership was stored")
		}
		if _, statErr := owner.Stat(); !errHandleClosed(statErr) {
			t.Errorf("rejected owner handle still open, Stat error = %v", statErr)
		}
		if _, statErr := os.Lstat(dir); statErr != nil {
			t.Errorf("a rejected ownership deleted the path it never proved: %v", statErr)
		}
	})

	t.Run("parent lock reacquired", func(t *testing.T) {
		parent, locksDir := t.TempDir(), t.TempDir()
		dir := filepath.Join(parent, testTmpDirName)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir tmp dir: %v", err)
		}
		owner, err := openTmpDirOwner(dir)
		if err != nil {
			t.Fatalf("open owner handle: %v", err)
		}
		ownerErr := errors.New("close owner denied")
		calls := stubTmpOwnerClose(t, ownerErr)

		remaining, err := installTmpDirOwnershipWindows(t.TempDir(), locksDir, tmpDirOwnership{owner: owner, liveness: &failingTmpLockHandle{}}, tmpDirOwnership{})

		if !errors.Is(err, errTmpDirNotOwned) || !errors.Is(err, ownerErr) {
			t.Fatalf("error = %v, want errTmpDirNotOwned and the owner close error", err)
		}
		if !errors.Is(err, ErrSandboxCleanup) {
			t.Errorf("error = %v, want the rejected release marked as cleanup", err)
		}
		if !errors.Is(err, errTmpOwnershipUncertain) {
			t.Errorf("error = %v, want the rejected ownership marked as an uncertain release", err)
		}
		if remaining.owner != nil || remaining.liveness != nil {
			t.Error("a rejected ownership was stored")
		}
		if got := calls(); got != 1 {
			t.Errorf("owner close attempts = %d, want 1", got)
		}
		if _, statErr := os.Lstat(dir); statErr != nil {
			t.Errorf("a rejected ownership deleted the path it never proved: %v", statErr)
		}
	})

	t.Run("unsupported parent lock joined with a failed release", func(t *testing.T) {
		parent, locksDir := t.TempDir(), t.TempDir()
		dir := filepath.Join(parent, testTmpDirName)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir tmp dir: %v", err)
		}
		owner, err := openTmpDirOwner(dir)
		if err != nil {
			t.Fatalf("open owner handle: %v", err)
		}
		ownerErr := errors.New("close owner denied")
		stubTmpOwnerClose(t, ownerErr)
		unsupported := fmt.Errorf("file locking is not supported: %w", ErrTmpDirLockUnsupported)
		restore := stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
			return nil, unsupported
		})

		remaining, err := installTmpDirOwnershipWindows(t.TempDir(), locksDir, tmpDirOwnership{owner: owner, liveness: &failingTmpLockHandle{}}, tmpDirOwnership{})
		restore()

		if remaining.owner != nil || remaining.liveness != nil {
			t.Error("a rejected ownership was stored")
		}
		for _, want := range []error{errTmpDirNotOwned, ErrTmpDirLockUnsupported, ErrSandboxCleanup, errTmpOwnershipUncertain, ownerErr} {
			if !errors.Is(err, want) {
				t.Errorf("error = %v, want %v", err, want)
			}
		}
		s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", dir)
		s.tmpLocksDir = locksDir
		if got := s.tmpDirLockErrorLocked(err); got == nil || s.tmpLockUnsupported {
			t.Errorf("joined error handling = (%v, unsupported=%v), want a hard error without the fallback", got, s.tmpLockUnsupported)
		}
	})
}

// TestInstallTmpDirOwnershipWindows_DoesNotReleasePreviousAgain proves a
// successful adoption releases the previous liveness hold exactly once, during
// acquisition, and never again while installing the replacement.
func TestInstallTmpDirOwnershipWindows_DoesNotReleasePreviousAgain(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, _, _ := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	previous := &countingTmpLockHandle{Handle: s.tmpLiveness}
	s.tmpLiveness = previous

	if err := s.adoptTmpDirLockLocked(); err != nil {
		t.Fatalf("re-adopt: %v", err)
	}
	if previous.releases != 1 {
		t.Errorf("previous liveness releases = %d, want 1", previous.releases)
	}
	if s.tmpLiveness == filelock.Handle(previous) {
		t.Error("the replacement installed the released previous hold")
	}
	if s.tmpLock == nil || s.tmpLiveness == nil {
		t.Fatal("a successful adoption did not store both holds")
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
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

// TestReleaseTmpDirOwnershipWindows_UncertainReleaseKeepsPath proves a teardown
// that cannot prove both releases keeps the directory and its liveness lock
// file, even though both release attempts ran.
func TestReleaseTmpDirOwnershipWindows_UncertainReleaseKeepsPath(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	realLiveness := liveness
	t.Cleanup(func() { _ = realLiveness.Release() })
	ownerErr := errors.New("close owner denied")
	livenessErr := errors.New("release liveness denied")
	calls := stubTmpOwnerClose(t, ownerErr)
	fake := &failingTmpLockHandle{releaseErr: livenessErr}
	livenessPath := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)

	err := releaseTmpDirOwnershipWindows(tmpDirOwnership{owner: owner, liveness: fake}, dir, locksDir, true)

	for _, want := range []error{ownerErr, livenessErr, ErrSandboxCleanup, errTmpOwnershipUncertain} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if got := calls(); got != 1 {
		t.Errorf("owner close attempts = %d, want 1", got)
	}
	if fake.releases != 1 {
		t.Errorf("liveness release attempts = %d, want 1", fake.releases)
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("an uncertain release removed the tmp dir: %v", statErr)
	}
	if _, statErr := os.Lstat(livenessPath); statErr != nil {
		t.Errorf("an uncertain release removed the liveness lock file: %v", statErr)
	}
	if _, statErr := owner.Stat(); !errHandleClosed(statErr) {
		t.Errorf("owner handle still open after the checked release, Stat error = %v", statErr)
	}
}

// TestReleaseTmpDirOwnershipWindows_IdentityMismatchKeepsPath proves a teardown
// of a path this session does not own releases the local handles and leaves the
// path and its liveness lock file in place.
func TestReleaseTmpDirOwnershipWindows_IdentityMismatchKeepsPath(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	t.Cleanup(func() { _ = owner.Close() })
	otherOwner, err := openTmpDirOwner(t.TempDir())
	if err != nil {
		t.Fatalf("open owner of another dir: %v", err)
	}
	livenessPath := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)

	if err := releaseTmpDirOwnershipWindows(tmpDirOwnership{owner: otherOwner, liveness: liveness}, dir, locksDir, true); err != nil {
		t.Fatalf("release with a mismatched owner: %v", err)
	}

	if _, statErr := otherOwner.Stat(); !errHandleClosed(statErr) {
		t.Errorf("mismatched owner handle still open, Stat error = %v", statErr)
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("a mismatched teardown removed the tmp dir: %v", statErr)
	}
	if _, statErr := os.Lstat(livenessPath); statErr != nil {
		t.Errorf("a mismatched teardown removed the liveness lock file: %v", statErr)
	}
	probe, err := filelock.TryAcquireExisting(livenessPath)
	if err != nil {
		t.Fatalf("liveness lock was not released: %v", err)
	}
	_ = probe.Release()
}

// TestReleaseTmpDirOwnershipWindows_ParentReleaseFailureStillRemovesPath proves
// a clean handle release still removes the path, and a failed parent release is
// reported after it.
func TestReleaseTmpDirOwnershipWindows_ParentReleaseFailureStillRemovesPath(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	parentErr := errors.New("parent release denied")
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		lock, err := filelock.Acquire(ctx, path)
		if err != nil {
			return nil, err
		}
		return &releasingTmpLockHandle{Handle: lock, releaseErr: parentErr}, nil
	})

	err := releaseTmpDirOwnershipWindows(tmpDirOwnership{owner: owner, liveness: liveness}, dir, locksDir, true)

	if !errors.Is(err, parentErr) || !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("error = %v, want the parent release failure marked as cleanup", err)
	}
	if errors.Is(err, errTmpOwnershipUncertain) {
		t.Errorf("error = %v, a parent release failure alone is not an uncertain ownership release", err)
	}
	if _, statErr := os.Lstat(dir); !os.IsNotExist(statErr) {
		t.Errorf("a clean release did not remove the tmp dir, stat error = %v", statErr)
	}
	if _, statErr := os.Lstat(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); !os.IsNotExist(statErr) {
		t.Errorf("a clean release did not remove the liveness lock file, stat error = %v", statErr)
	}
}

// TestReleaseTmpDirOwnershipWindows_RemovalFailureKeepsLivenessFile proves a
// failed directory removal keeps the liveness lock file, so the sweep can still
// recognize the directory.
func TestReleaseTmpDirOwnershipWindows_RemovalFailureKeepsLivenessFile(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	dir, owner, liveness := createTestLockedTmpDir(t, parent, locksDir, testTmpDirName)
	blocker := filepath.Join(dir, "blocker.txt")
	if err := os.WriteFile(blocker, []byte("held"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	pathp, err := windows.UTF16PtrFromString(blocker)
	if err != nil {
		t.Fatalf("encode blocker path: %v", err)
	}
	handle, err := windows.CreateFile(pathp, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("open blocker without sharing: %v", err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	err = releaseTmpDirOwnershipWindows(tmpDirOwnership{owner: owner, liveness: liveness}, dir, locksDir, true)

	if err == nil {
		t.Fatal("expected removal to fail while a file is open without sharing")
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("a failed removal removed the directory: %v", statErr)
	}
	if _, statErr := os.Lstat(tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)); statErr != nil {
		t.Errorf("a failed removal deleted the liveness lock file: %v", statErr)
	}
}

// TestCleanupWindows_UncertainReleaseKeepsTmpDir proves the Sandbox records no
// ownership after an uncertain release, marks it as cleanup, and a later attempt
// neither acquires nor recreates.
func TestCleanupWindows_UncertainReleaseKeepsTmpDir(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, dir, _ := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	ownerErr := errors.New("close owner denied")
	stubTmpOwnerClose(t, ownerErr)
	acquires := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		acquires++
		return filelock.Acquire(ctx, path)
	})

	err := s.Cleanup()
	if !errors.Is(err, ownerErr) || !errors.Is(err, ErrSandboxCleanup) || !errors.Is(err, errTmpOwnershipUncertain) {
		t.Fatalf("Cleanup error = %v, want the owner close failure marked as an uncertain cleanup", err)
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Error("Cleanup left ownership stored after an uncertain release")
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("Cleanup deleted a tmp dir whose release failed: %v", statErr)
	}
	teardownAcquires := acquires
	if bindable, err := s.ensureTmpDir(); !errors.Is(err, errSandboxClosed) || bindable {
		t.Errorf("ensure after a terminal cleanup = (%v, %v), want (false, errSandboxClosed)", bindable, err)
	}
	if err := s.ResetTmp(); !errors.Is(err, errSandboxClosed) {
		t.Errorf("reset after a terminal cleanup = %v, want errSandboxClosed", err)
	}
	if acquires != teardownAcquires {
		t.Errorf("a later attempt acquired %d tmp locks, want none", acquires-teardownAcquires)
	}
}

// TestCreateLockedTmpDir_ParentReleaseFailureJoinsOwnershipRelease proves a
// failed parent release still releases the new ownership once and joins both
// failures.
func TestCreateLockedTmpDir_ParentReleaseFailureJoinsOwnershipRelease(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	parentErr := errors.New("parent release denied")
	livenessErr := errors.New("liveness release denied")
	calls := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		calls++
		if calls == 1 {
			lock, err := filelock.Acquire(ctx, path)
			if err != nil {
				return nil, err
			}
			return &releasingTmpLockHandle{Handle: lock, releaseErr: parentErr}, nil
		}
		return &failingTmpLockHandle{releaseErr: livenessErr}, nil
	})
	tmpDir := filepath.Join(parent, testTmpDirName)

	owner, liveness, err := CreateLockedTmpDir(context.Background(), tmpDir, locksDir)

	if owner != nil || liveness != nil {
		t.Fatal("a failed create returned ownership")
	}
	for _, want := range []error{parentErr, livenessErr, ErrSandboxCleanup, errTmpOwnershipUncertain} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if _, statErr := os.Lstat(tmpDir); statErr != nil {
		t.Errorf("a failed unwind deleted a directory whose handles it could not prove released: %v", statErr)
	}
}

// TestCreateLockedTmpDir_UnsupportedLivenessJoinsReleaseError proves a degraded
// liveness handle whose release fails is an uncertain ownership release: the
// created directory and the lock file the failed release created are preserved.
func TestCreateLockedTmpDir_UnsupportedLivenessJoinsReleaseError(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	releaseErr := errors.New("release unsupported lock denied")
	livenessPath := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)
	calls := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		calls++
		if calls == 1 {
			return filelock.Acquire(ctx, path)
		}
		return &creatingFailTmpLockHandle{path: livenessPath, releaseErr: releaseErr}, nil
	})
	tmpDir := filepath.Join(parent, testTmpDirName)

	owner, liveness, err := CreateLockedTmpDir(context.Background(), tmpDir, locksDir)

	if owner != nil || liveness != nil {
		t.Fatal("a failed create returned ownership")
	}
	for _, want := range []error{ErrTmpDirLockUnsupported, releaseErr, ErrSandboxCleanup, errTmpOwnershipUncertain} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if _, statErr := os.Lstat(tmpDir); statErr != nil {
		t.Errorf("an uncertain ownership release removed the created directory: %v", statErr)
	}
	if _, statErr := os.Lstat(livenessPath); statErr != nil {
		t.Errorf("an uncertain ownership release removed the created liveness lock file: %v", statErr)
	}
}

// TestCreateLockedTmpDir_UnsupportedParentReleaseIsCleanupOnly proves a degraded
// parent coordination handle's failed release stays cleanup-only and does not
// poison ownership recovery.
func TestCreateLockedTmpDir_UnsupportedParentReleaseIsCleanupOnly(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	releaseErr := errors.New("release unsupported parent lock denied")
	stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return &fakeTmpLockHandle{unsupported: true, releaseErr: releaseErr}, nil
	})
	tmpDir := filepath.Join(parent, testTmpDirName)

	owner, liveness, err := CreateLockedTmpDir(context.Background(), tmpDir, locksDir)

	if owner != nil || liveness != nil {
		t.Fatal("a failed create returned ownership")
	}
	for _, want := range []error{ErrTmpDirLockUnsupported, releaseErr, ErrSandboxCleanup} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if errors.Is(err, errTmpOwnershipUncertain) {
		t.Errorf("error = %v, a parent coordination release alone is not an uncertain ownership release", err)
	}
	if _, statErr := os.Lstat(tmpDir); !os.IsNotExist(statErr) {
		t.Errorf("a failed parent lock created its directory: %v", statErr)
	}
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, parent, parent, "", tmpDir)
	s.tmpLocksDir = locksDir
	if got := s.tmpDirLockErrorLocked(err); got == nil || s.tmpReleaseErr != nil {
		t.Errorf("parent-only release classification = (%v, terminal=%v), want hard and recoverable", got, s.tmpReleaseErr)
	}
}

// TestLockTmpDirOwnership_OwnerOpenFailureJoinsRelease proves an owner-open
// failure keeps the liveness release failure and reports it as cleanup.
func TestLockTmpDirOwnership_OwnerOpenFailureJoinsRelease(t *testing.T) {
	locksDir := t.TempDir()
	releaseErr := errors.New("liveness release denied")
	fake := &fakeTmpLockHandle{releaseErr: releaseErr}
	stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return fake, nil
	})
	missing := filepath.Join(t.TempDir(), "missing")

	if _, err := lockTmpDirOwnership(context.Background(), missing, filepath.Join(locksDir, "missing.lock")); !errors.Is(err, releaseErr) || !errors.Is(err, ErrSandboxCleanup) || !errors.Is(err, errTmpOwnershipUncertain) {
		t.Fatalf("error = %v, want the liveness release failure marked as an uncertain cleanup", err)
	}
	if !fake.released {
		t.Error("the unusable liveness lock was not released")
	}
}

// TestReleaseTmpDirOwnershipWindows_UnownedReleaseFailureMarksCleanup proves the
// early unowned teardown path still marks a failed checked release as cleanup
// and leaves the path alone.
func TestReleaseTmpDirOwnershipWindows_UnownedReleaseFailureMarksCleanup(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	dir := filepath.Join(parent, testTmpDirName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir tmp dir: %v", err)
	}
	owner, err := openTmpDirOwner(dir)
	if err != nil {
		t.Fatalf("open owner handle: %v", err)
	}
	ownerErr := errors.New("close owner denied")
	stubTmpOwnerClose(t, ownerErr)

	err = releaseTmpDirOwnershipWindows(tmpDirOwnership{owner: owner}, dir, locksDir, false)

	if !errors.Is(err, ownerErr) || !errors.Is(err, ErrSandboxCleanup) || !errors.Is(err, errTmpOwnershipUncertain) {
		t.Fatalf("error = %v, want the owner close failure marked as an uncertain cleanup", err)
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("an unowned teardown removed a path it never deleted: %v", statErr)
	}
}

// TestRecoverTmpDir_UncertainReleaseIsTerminal proves a failed previous release
// is terminal for the configured session: later ensure and reset attempts return
// it without acquiring, recreating or binding.
func TestRecoverTmpDir_UncertainReleaseIsTerminal(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, dir, _ := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	realLiveness := s.tmpLiveness
	t.Cleanup(func() { _ = realLiveness.Release() })
	livenessErr := errors.New("liveness release denied")
	s.tmpLiveness = &failingTmpLockHandle{releaseErr: livenessErr}
	acquires := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		acquires++
		return filelock.Acquire(ctx, path)
	})

	if err := s.adoptTmpDirLockLocked(); !errors.Is(err, livenessErr) || !errors.Is(err, ErrSandboxCleanup) || !errors.Is(err, errTmpOwnershipUncertain) {
		t.Fatalf("uncertain release error = %v, want the liveness failure marked as an uncertain cleanup", err)
	}
	if s.tmpReleaseErr == nil {
		t.Fatal("an uncertain release did not record a terminal recovery error")
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Fatal("an uncertain release reinstalled ownership")
	}
	failedAcquires := acquires

	if err := s.LockTmpDir(); !errors.Is(err, s.tmpReleaseErr) {
		t.Errorf("LockTmpDir after an uncertain release = %v, want the terminal error", err)
	}
	if acquires != failedAcquires {
		t.Errorf("LockTmpDir acquired a lock after an uncertain release")
	}

	if bindable, err := s.ensureTmpDir(); !errors.Is(err, s.tmpReleaseErr) || bindable {
		t.Errorf("ensure after an uncertain release = (%v, %v), want (false, terminal error)", bindable, err)
	}
	if err := s.ResetTmp(); !errors.Is(err, s.tmpReleaseErr) {
		t.Errorf("reset after an uncertain release = %v, want the terminal error", err)
	}
	if acquires != failedAcquires {
		t.Errorf("a later attempt acquired %d tmp locks, want none", acquires-failedAcquires)
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Error("a later attempt rebound ownership after an uncertain release")
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("a later attempt removed the retained tmp dir: %v", statErr)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Errorf("remove the retained tmp dir: %v", err)
	}
}

// TestRecoverTmpDir_ParentLockFailureIsNotTerminal proves a parent acquisition
// failure retains the held ownership and still allows later recovery.
func TestRecoverTmpDir_ParentLockFailureIsNotTerminal(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, _, _ := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	parentErr := errors.New("parent lock denied")
	restore := stubTmpLockAcquire(t, func(context.Context, string) (filelock.Handle, error) {
		return nil, parentErr
	})

	if err := s.adoptTmpDirLockLocked(); !errors.Is(err, parentErr) {
		t.Fatalf("parent lock failure error = %v, want %v", err, parentErr)
	}
	if s.tmpReleaseErr != nil {
		t.Fatalf("a parent lock failure recorded a terminal recovery error: %v", s.tmpReleaseErr)
	}
	if s.tmpLock == nil || s.tmpLiveness == nil {
		t.Fatal("a parent lock failure dropped the held ownership")
	}
	restore()

	if bindable, err := s.ensureTmpDir(); err != nil || !bindable {
		t.Fatalf("ensure after a parent lock failure = (%v, %v), want (true, nil)", bindable, err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

// TestCreateTmpDirLocked_UncertainOwnershipReleaseKeepsNewArtifacts proves the
// creation unwind retains the directory and a liveness lock file it just
// created when the owner open failure could not release that new liveness lock.
func TestCreateTmpDirLocked_UncertainOwnershipReleaseKeepsNewArtifacts(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	ownerErr := errors.New("open owner denied")
	livenessErr := errors.New("release liveness denied")
	livenessPath := tmpLivenessLockFor(t, locksDir, parent, testTmpDirName)
	if _, statErr := os.Lstat(livenessPath); !os.IsNotExist(statErr) {
		t.Fatalf("the liveness lock file already exists: %v", statErr)
	}
	prevOpen := tmpOwnerOpen
	tmpOwnerOpen = func(string) (*os.File, error) { return nil, ownerErr }
	t.Cleanup(func() { tmpOwnerOpen = prevOpen })
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		lock, err := filelock.Acquire(ctx, path)
		if err != nil {
			return nil, err
		}
		return &releasingTmpLockHandle{Handle: lock, releaseErr: livenessErr}, nil
	})
	_, dirLock, err := tmpLockPaths(locksDir, parent, resolveTmpDirParentPath)
	if err != nil {
		t.Fatalf("tmpLockPaths: %v", err)
	}
	tmpDir := filepath.Join(parent, testTmpDirName)

	_, err = createTmpDirLocked(context.Background(), tmpDir, dirLock)

	for _, want := range []error{ownerErr, livenessErr, ErrSandboxCleanup, errTmpOwnershipUncertain} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if _, statErr := os.Lstat(tmpDir); statErr != nil {
		t.Errorf("an uncertain ownership release removed the created directory: %v", statErr)
	}
	if _, statErr := os.Lstat(livenessPath); statErr != nil {
		t.Errorf("an uncertain ownership release removed the newly created liveness lock file: %v", statErr)
	}
}

// TestAdoptTmpDirLockLocked_RejectedInstallIsTerminal drives the real rejection
// path: acquisition succeeds, final identity validation rejects it, and the
// rejected release fails. It proves the joined identities are kept, the state is
// terminal, and every later adoption entry point is refused without acquiring.
func TestAdoptTmpDirLockLocked_RejectedInstallIsTerminal(t *testing.T) {
	parent, locksDir := t.TempDir(), t.TempDir()
	s, dir, priorOwner := sandboxWithAdoptedTmpDir(t, parent, locksDir)
	other := t.TempDir()
	var candidate *os.File
	prevOpen := tmpOwnerOpen
	tmpOwnerOpen = func(string) (*os.File, error) {
		owner, err := openTmpDirOwner(other)
		if err != nil {
			return nil, err
		}
		candidate = owner
		return owner, nil
	}
	t.Cleanup(func() { tmpOwnerOpen = prevOpen })
	candidateErr := errors.New("close rejected candidate denied")
	candidateCloses := 0
	stubTmpOwnerCloseMatching(t, candidateErr, func(owner *os.File) bool {
		if owner == candidate {
			candidateCloses++
			return true
		}
		return false
	})
	acquires := 0
	stubTmpLockAcquire(t, func(ctx context.Context, path string) (filelock.Handle, error) {
		acquires++
		return filelock.Acquire(ctx, path)
	})

	err := s.adoptTmpDirLockLocked()

	if _, statErr := priorOwner.Stat(); !errHandleClosed(statErr) {
		t.Fatalf("the prior owner release did not succeed, Stat error = %v", statErr)
	}
	if candidate == nil || candidateCloses != 1 {
		t.Fatalf("the rejected candidate was not closed exactly once: candidate=%v closes=%d", candidate, candidateCloses)
	}
	for _, want := range []error{errTmpDirNotOwned, candidateErr, ErrSandboxCleanup, errTmpOwnershipUncertain} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if s.tmpReleaseErr == nil {
		t.Fatal("a rejected install with a failed release did not record a terminal error")
	}
	if s.tmpLock != nil || s.tmpLiveness != nil {
		t.Fatal("a rejected install left ownership stored")
	}
	failedAcquires := acquires
	if err := s.LockTmpDir(); !errors.Is(err, s.tmpReleaseErr) {
		t.Errorf("LockTmpDir after a rejected install = %v, want the terminal error", err)
	}
	if bindable, err := s.ensureTmpDir(); bindable || !errors.Is(err, s.tmpReleaseErr) {
		t.Errorf("ensure after a rejected install = (%v, %v), want the terminal error", bindable, err)
	}
	if err := s.ResetTmp(); !errors.Is(err, s.tmpReleaseErr) {
		t.Errorf("reset after a rejected install = %v, want the terminal error", err)
	}
	if acquires != failedAcquires {
		t.Errorf("a later attempt acquired %d tmp locks, want none", acquires-failedAcquires)
	}
	if _, statErr := os.Lstat(dir); statErr != nil {
		t.Errorf("a later attempt removed the retained tmp dir: %v", statErr)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Errorf("remove the retained tmp dir: %v", err)
	}
}
