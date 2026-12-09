//go:build !unix

package quota

import "errors"

// errLockingUnsupported is returned when the platform cannot lock the store
// file. Append fails closed instead of writing unlocked, which could clobber a
// concurrent writer's snapshots.
var errLockingUnsupported = errors.New("quota store file locking is unsupported on this platform")
