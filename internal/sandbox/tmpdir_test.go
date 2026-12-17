package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/filelock"
)

func TestEnsureTmpDir_WarnsOnceWhenReprovisioned(t *testing.T) {
	root := t.TempDir()
	tmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", "session")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir sandbox tmp: %v", err)
	}
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, root, root, "", tmpDir)
	var messages []string
	s.SetTmpReprovisionHandler(func(message string) { messages = append(messages, message) })

	if bindable, err := s.ensureTmpDir(); err != nil || !bindable {
		t.Fatalf("ensureTmpDir on a present dir = (%v, %v), want (true, nil)", bindable, err)
	}
	if len(messages) != 0 {
		t.Fatalf("handler fired without a re-provision: %v", messages)
	}

	if err := os.RemoveAll(tmpDir); err != nil {
		t.Fatalf("remove tmp dir: %v", err)
	}
	if bindable, err := s.ensureTmpDir(); err != nil || !bindable {
		t.Fatalf("ensureTmpDir after loss = (%v, %v), want (true, nil)", bindable, err)
	}
	if err := os.RemoveAll(tmpDir); err != nil {
		t.Fatalf("remove tmp dir again: %v", err)
	}
	if bindable, err := s.ensureTmpDir(); err != nil || !bindable {
		t.Fatalf("ensureTmpDir after second loss = (%v, %v), want (true, nil)", bindable, err)
	}

	if len(messages) != 1 {
		t.Fatalf("handler calls = %d (%v), want exactly 1", len(messages), messages)
	}
	if messages[0] != tmpReprovisionMessage {
		t.Errorf("handler message = %q, want %q", messages[0], tmpReprovisionMessage)
	}
}

// TestClassifyTmpDirOwnership_TmpDirReplaced covers the configured lock
// protocol holding less than both its handles: a real directory is replaced
// rather than treated as owned, while an unwired protocol still owns any real
// directory and a non-directory is never usable.
func TestClassifyTmpDirOwnership_TmpDirReplaced(t *testing.T) {
	tmpDir := t.TempDir()
	pathInfo, err := os.Lstat(tmpDir)
	if err != nil {
		t.Fatalf("lstat tmp dir: %v", err)
	}
	owner, err := os.Open(tmpDir)
	if err != nil {
		t.Fatalf("open tmp dir: %v", err)
	}
	defer func() { _ = owner.Close() }()
	other, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open other dir: %v", err)
	}
	defer func() { _ = other.Close() }()
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o644); err != nil {
		t.Fatalf("write non-directory: %v", err)
	}
	notDirInfo, err := os.Lstat(notDir)
	if err != nil {
		t.Fatalf("lstat non-directory: %v", err)
	}

	cases := []struct {
		name     string
		pathInfo os.FileInfo
		lock     *os.File
		locksDir string
		liveness filelock.Handle
		want     tmpDirState
	}{
		{name: "unwired protocol owns any real directory", pathInfo: pathInfo, want: tmpDirOwned},
		{name: "no lock under configured protocol is replaced", pathInfo: pathInfo, locksDir: t.TempDir(), want: tmpDirReplaced},
		{name: "owner without liveness is replaced", pathInfo: pathInfo, lock: owner, locksDir: t.TempDir(), want: tmpDirReplaced},
		{name: "owner of another directory is replaced", pathInfo: pathInfo, lock: other, want: tmpDirReplaced},
		{name: "owner of the directory is owned", pathInfo: pathInfo, lock: owner, want: tmpDirOwned},
		{name: "non-directory is unsafe", pathInfo: notDirInfo, lock: owner, want: tmpDirUnsafe},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyTmpDirOwnership(tc.pathInfo, tc.lock, tc.locksDir, tc.liveness); got != tc.want {
				t.Errorf("classifyTmpDirOwnership() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEnsureTmpDir_UnsupportedLockStillBinds(t *testing.T) {
	root := t.TempDir()
	tmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", "session")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir sandbox tmp: %v", err)
	}
	prev := tmpDirLockAcquire
	tmpDirLockAcquire = func(string) (*os.File, error) { return nil, errTmpDirLockUnsupported }
	t.Cleanup(func() { tmpDirLockAcquire = prev })

	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, root, root, "", tmpDir)
	if err := s.LockTmpDir(); err != nil {
		t.Fatalf("LockTmpDir with unsupported locking: %v", err)
	}
	bindable, err := s.ensureTmpDir()
	if err != nil || !bindable {
		t.Fatalf("ensureTmpDir with unsupported locking = (%v, %v), want (true, nil)", bindable, err)
	}
	if !s.tmpLockUnsupported || s.tmpLock != nil {
		t.Fatalf("expected unprotected state, got unsupported=%v lock=%v", s.tmpLockUnsupported, s.tmpLock)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("expected the unprotected tmp dir to be removed by Cleanup, stat err=%v", err)
	}
}

func TestWrapAndResetAfterCleanupReturnClosed(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	root := t.TempDir()
	tmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", "session")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir sandbox tmp: %v", err)
	}
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, "", tmpDir)
	if err := s.LockTmpDir(); err != nil {
		t.Fatalf("LockTmpDir: %v", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("second Cleanup must be a no-op, got: %v", err)
	}

	if _, err := s.WrapCommandMode(exec.CommandContext(context.Background(), "echo"), false); !errors.Is(err, errSandboxClosed) {
		t.Errorf("WrapCommandMode after Cleanup error = %v, want errSandboxClosed", err)
	}
	if err := s.ResetTmp(); !errors.Is(err, errSandboxClosed) {
		t.Errorf("ResetTmp after Cleanup error = %v, want errSandboxClosed", err)
	}
	if err := s.LockTmpDir(); !errors.Is(err, errSandboxClosed) {
		t.Errorf("LockTmpDir after Cleanup error = %v, want errSandboxClosed", err)
	}
}
