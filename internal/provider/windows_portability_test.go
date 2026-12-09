package provider

import (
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
