package interactive

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"
)

// mustSymlink creates link pointing at target. Windows only grants symlink
// creation with developer mode or elevation, so a privilege refusal skips the
// calling test there; every other error fails it.
func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if symlinkNeedsPrivilege(err) {
			t.Skipf("symlinks need developer mode or elevation on windows: %v", err)
		}
		t.Fatalf("symlink %s: %v", link, err)
	}
}

// symlinkNeedsPrivilege reports whether err is the access denial Windows returns
// when the process lacks SeCreateSymbolicLinkPrivilege. ERROR_PRIVILEGE_NOT_HELD
// is 1314; other platforms keep treating every symlink error as a failure.
func symlinkNeedsPrivilege(err error) bool {
	return runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314))
}

func TestSymlinkNeedsPrivilege(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "generic permission error",
			err:  &os.LinkError{Op: "symlink", Old: "target", New: "link", Err: syscall.EPERM},
			want: false,
		},
		{
			name: "ERROR_PRIVILEGE_NOT_HELD",
			err:  &os.LinkError{Op: "symlink", Old: "target", New: "link", Err: syscall.Errno(1314)},
			want: runtime.GOOS == "windows",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := symlinkNeedsPrivilege(tt.err); got != tt.want {
				t.Errorf("symlinkNeedsPrivilege(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}
