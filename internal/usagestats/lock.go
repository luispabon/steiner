package usagestats

import "errors"

// errLockingUnsupported reports that this platform cannot take a cross-process
// file lock. Persistence treats it as "skip this write" rather than persisting
// unlocked and clobbering concurrent writers.
var errLockingUnsupported = errors.New("usage stats file locking is unsupported on this platform")
