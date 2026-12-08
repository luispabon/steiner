package builtin

import (
	"os"
	"testing"
)

// mustMkdir creates dir and any missing parents.
func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

// mustSymlink creates link pointing at target. Windows only grants symlink
// creation with developer mode or elevation, so a privilege refusal skips the
// calling test there; every other error fails it.
func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if symlinkNeedsPrivilege(err) {
			t.Skipf("symlinks need developer mode or elevation on windows: %v", err)
		}
		t.Fatal(err)
	}
}
