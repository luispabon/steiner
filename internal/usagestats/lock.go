package usagestats

import "errors"

// errLockingUnsupported reports that the store's sibling lock file could not
// be locked: Windows reports it when LockFileEx is unsupported on the
// filesystem, and platforms without file locking at all report it always.
// Persistence never persists unlocked on it; the batch that hits it gets the
// writer's one retry and is then dropped and logged (see persist.go), so it is
// never written while another process could hold the store.
var errLockingUnsupported = errors.New("usage stats file locking is unsupported")
