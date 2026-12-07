//go:build windows

package diagnostics

import "time"

// streamLockTimeout bounds how long a protected mutation waits for another
// process's stream lock. Windows peers hold the lock across a whole append and
// the LockFileEx retry loop commonly waits longer than the Unix bound, so the
// Unix bound loses records in ordinary two-process use. A record that still
// cannot lock within this bound is dropped rather than written unprotected.
const streamLockTimeout = 5 * time.Second
