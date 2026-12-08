//go:build windows

package builtin

import (
	"errors"
	"syscall"
)

// symlinkNeedsPrivilege reports whether err is the access denial Windows
// returns when the process lacks SeCreateSymbolicLinkPrivilege (Developer Mode
// or elevation grants it). ERROR_PRIVILEGE_NOT_HELD is 1314.
func symlinkNeedsPrivilege(err error) bool {
	return errors.Is(err, syscall.Errno(1314))
}
