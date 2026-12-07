//go:build !windows

package fsatomic

import "os"

// renameReplace renames src over dst. Unix rename replaces the destination in
// one atomic step, so the call is not retried.
func renameReplace(src, dst string) error {
	return os.Rename(src, dst)
}
