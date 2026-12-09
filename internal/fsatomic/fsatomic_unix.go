//go:build !windows

package fsatomic

import (
	"os"
	"time"
)

// renameReplace renames src over dst. Unix rename replaces the destination in
// one atomic step, so the call is not retried.
func renameReplace(src, dst string) error {
	return os.Rename(src, dst)
}

// SetRenameRetryBudgetForTest does nothing outside Windows, where the final
// rename is not retried. It returns a no-op restore so tests can call it on
// every platform.
func SetRenameRetryBudgetForTest(_ time.Duration) (restore func()) {
	return func() {}
}
