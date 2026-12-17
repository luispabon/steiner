package filelock

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// *Lock is the production Handle, so ReleaseFunc accepts a real lock.
var _ Handle = (*Lock)(nil)

// fakeHandle is a Handle whose capabilities the test chooses, standing in for
// the degraded Lock a platform or filesystem without advisory locking returns.
type fakeHandle struct {
	unsupported bool
	warning     string
	releaseErr  error
	releases    int
}

func (f *fakeHandle) Unsupported() bool { return f.unsupported }
func (f *fakeHandle) Warning() string   { return f.warning }

func (f *fakeHandle) Release() error {
	f.releases++
	return f.releaseErr
}

func TestReleaseFuncReleasesOnCallAndStaysSilentForExclusiveLock(t *testing.T) {
	handle := &fakeHandle{}
	var warnings []string
	release := ReleaseFunc(handle, func(warning string) { warnings = append(warnings, warning) })

	if handle.releases != 0 {
		t.Errorf("releases before the returned closure ran = %d, want 0", handle.releases)
	}
	release()
	if handle.releases != 1 {
		t.Errorf("releases = %d, want 1", handle.releases)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none for an exclusive lock", warnings)
	}
}

// TestReleaseFuncDiscardsReleaseError pins the policy that a release failure is
// dropped rather than returned or logged: the closure has no error return, and a
// close failure only leaks the descriptor until process exit.
func TestReleaseFuncDiscardsReleaseError(t *testing.T) {
	handle := &fakeHandle{releaseErr: errors.New("close lock file: input/output error")}

	ReleaseFunc(handle, func(string) {})()

	if handle.releases != 1 {
		t.Errorf("releases = %d, want 1: the closure must still attempt the release", handle.releases)
	}
}

// TestReleaseReturnsUnlockErrorAndSecondReleaseIsNil pins that a failing
// unlock is reported from Release, runs once, and stays no-op on the second
// call.
func TestReleaseReturnsUnlockErrorAndSecondReleaseIsNil(t *testing.T) {
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "index.json.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	unlockErr := errors.New("unlock failed")
	unlocks := 0
	lock := &Lock{
		file: file,
		unlock: func() error {
			unlocks++
			return unlockErr
		},
	}

	err = lock.Release()
	if !errors.Is(err, unlockErr) {
		t.Errorf("Release() error = %v, want it to wrap %v", err, unlockErr)
	}
	if err != nil && !strings.HasPrefix(err.Error(), "unlock lock file: ") {
		t.Errorf("Release() error = %q, want the \"unlock lock file: \" prefix", err)
	}
	if unlocks != 1 {
		t.Errorf("unlock calls = %d, want 1", unlocks)
	}

	if err := lock.Release(); err != nil {
		t.Errorf("second Release() error = %v, want nil", err)
	}
	if unlocks != 1 {
		t.Errorf("unlock calls after the second Release = %d, want 1", unlocks)
	}
}

// TestReleaseReportsCloseAndUnlockErrors pins that when both the close and the
// unlock fail, Release reports both, close first, so no unlock failure is lost.
func TestReleaseReportsCloseAndUnlockErrors(t *testing.T) {
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "index.json.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	// Closing now makes the Release close fail on every platform.
	if err := file.Close(); err != nil {
		t.Fatalf("close lock file: %v", err)
	}
	unlockErr := errors.New("unlock failed")
	unlocks := 0
	lock := &Lock{
		file: file,
		unlock: func() error {
			unlocks++
			return unlockErr
		},
	}

	err = lock.Release()
	if !errors.Is(err, fs.ErrClosed) {
		t.Errorf("Release() error = %v, want it to wrap fs.ErrClosed", err)
	}
	if !errors.Is(err, unlockErr) {
		t.Errorf("Release() error = %v, want it to wrap %v", err, unlockErr)
	}
	if err != nil && !strings.HasPrefix(err.Error(), "close lock file: ") {
		t.Errorf("Release() error = %q, want the \"close lock file: \" prefix", err)
	}
	if err != nil && !strings.Contains(err.Error(), "unlock lock file: ") {
		t.Errorf("Release() error = %q, want it to report the unlock failure too", err)
	}
	if unlocks != 1 {
		t.Errorf("unlock calls = %d, want 1: Release still attempts the unlock after the close fails", unlocks)
	}

	if err := lock.Release(); err != nil {
		t.Errorf("second Release() error = %v, want nil", err)
	}
	if unlocks != 1 {
		t.Errorf("unlock calls after the second Release = %d, want 1", unlocks)
	}
}

// TestLockChmodChangesHeldFileMode pins that Chmod changes the lock file mode
// through the held descriptor.
func TestLockChmodChangesHeldFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("loosen lock file: %v", err)
	}
	lock := &Lock{file: file}
	if err := lock.Chmod(0o600); err != nil {
		t.Fatalf("Chmod() error = %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("lock file mode = %o, want 600", perm)
	}
}

// TestLockChmodReportsNoHeldFile pins that Chmod on a lock without an open
// descriptor, such as an unsupported or released lock, fails instead of
// silently doing nothing.
func TestLockChmodReportsNoHeldFile(t *testing.T) {
	tests := []struct {
		name string
		lock *Lock
	}{
		{name: "unsupported", lock: unsupportedLock("/tmp/index.json.lock", errors.New("platform has no flock"))},
		{name: "released", lock: &Lock{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.lock.Chmod(0o600); err == nil {
				t.Error("Chmod() error = nil, want an error for a lock with no open file")
			}
		})
	}
}

// TestLockChmodReportsClosedFileError pins that a descriptor-level chmod
// failure is returned to the caller.
func TestLockChmodReportsClosedFileError(t *testing.T) {
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "index.json.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close lock file: %v", err)
	}
	lock := &Lock{file: file}
	if err := lock.Chmod(0o600); !errors.Is(err, fs.ErrClosed) {
		t.Errorf("Chmod() error = %v, want it to wrap fs.ErrClosed", err)
	}
}

func TestAcquireRequiredReturnsHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	handle, err := AcquireRequired(context.Background(), path)
	if err != nil {
		t.Fatalf("AcquireRequired() error = %v", err)
	}
	if handle == nil {
		t.Fatal("AcquireRequired() handle = nil, want a Handle")
	}
	if err := handle.Release(); err != nil {
		t.Errorf("Release() error = %v", err)
	}
}

func TestReleaseWarnOnceWarnsOncePerOnceValue(t *testing.T) {
	var once sync.Once
	var warnings []string
	warn := func(warning string) { warnings = append(warnings, warning) }
	first := &fakeHandle{unsupported: true, warning: "file lock /tmp/x.lock unavailable: no locks available"}
	second := &fakeHandle{unsupported: true, warning: "file lock /tmp/y.lock unavailable: no locks available"}

	ReleaseWarnOnce(first, warn, &once)()
	ReleaseWarnOnce(second, warn, &once)()

	if len(warnings) != 1 || warnings[0] != first.warning {
		t.Fatalf("warnings = %v, want [%q]", warnings, first.warning)
	}
	if first.releases != 1 || second.releases != 1 {
		t.Errorf("releases = %d and %d, want 1 each", first.releases, second.releases)
	}

	var nextOnce sync.Once
	third := &fakeHandle{unsupported: true, warning: "file lock /tmp/z.lock unavailable: no locks available"}
	ReleaseWarnOnce(third, warn, &nextOnce)()
	if len(warnings) != 2 || warnings[1] != third.warning {
		t.Errorf("warnings after fresh once = %v, want the third warning appended", warnings)
	}
}

func TestReleaseFuncWarnsForEveryUnsupportedLock(t *testing.T) {
	first := &fakeHandle{unsupported: true, warning: "file lock /tmp/x.lock unavailable: no locks available"}
	second := &fakeHandle{unsupported: true, warning: "file lock /tmp/y.lock unavailable: no locks available"}
	var warnings []string
	warn := func(warning string) { warnings = append(warnings, warning) }

	ReleaseFunc(first, warn)()
	ReleaseFunc(second, warn)()

	want := []string{first.warning, second.warning}
	if len(warnings) != len(want) {
		t.Fatalf("warnings = %v, want %v: deduplication belongs to the caller", warnings, want)
	}
	for i := range want {
		if warnings[i] != want[i] {
			t.Errorf("warnings[%d] = %q, want %q", i, warnings[i], want[i])
		}
	}
	if first.releases != 1 || second.releases != 1 {
		t.Errorf("releases = %d and %d, want 1 each: an unsupported lock still closes its file", first.releases, second.releases)
	}
}
