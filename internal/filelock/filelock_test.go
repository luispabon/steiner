package filelock

import (
	"errors"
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
