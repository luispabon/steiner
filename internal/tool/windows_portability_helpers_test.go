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

// policyVolumePath returns an absolute path under the filesystem root (the
// drive root on Windows) joined with name. Such a path is outside every
// t.TempDir root and outside the /tmp sandbox rewrite, which only matches paths
// under /tmp: a temp-dir sibling would be rewritten into the sandbox when the
// temp dir sits under /tmp. Tests use it for paths the policy must treat as
// outside the project and, when the root itself must not sit under /tmp, as a
// policy root. Nothing may be created or written at the returned path: on
// Windows it sits at a volume root.
func policyVolumePath(t *testing.T, name string) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	root := filepath.VolumeName(wd) + string(filepath.Separator)
	return filepath.Join(root, "steiner-test-outside", name)
}
