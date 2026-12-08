package tool

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// skipOnWindows skips t on Windows, naming the POSIX-only behaviour and the
// platform so the reason reads correctly in a Windows run log.
func skipOnWindows(t *testing.T, reason string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip(reason + " on windows")
	}
}

// outsidePolicyPath returns an absolute path under the filesystem root (the
// drive root on Windows). That keeps it outside every t.TempDir policy root and
// outside the /tmp sandbox rewrite on every platform, because a temp-dir sibling
// would be rewritten into the sandbox when sandboxTmpDir is set. Nothing is
// created on disk.
func outsidePolicyPath(t *testing.T, name string) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	root := filepath.VolumeName(wd) + string(filepath.Separator)
	return filepath.Join(root, "steiner-test-outside", name)
}
