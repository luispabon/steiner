package filelock

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

// TestReleaseReportsCloseErrorBeforeUnlockError pins the current precedence:
// when both the close and the unlock fail, Release reports only the close
// failure and does not join the unlock failure.
func TestReleaseReportsCloseErrorBeforeUnlockError(t *testing.T) {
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
	if errors.Is(err, unlockErr) {
		t.Errorf("Release() error = %v, want only the close failure: the unlock failure is not joined", err)
	}
	if err != nil && !strings.HasPrefix(err.Error(), "close lock file: ") {
		t.Errorf("Release() error = %q, want the \"close lock file: \" prefix", err)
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
