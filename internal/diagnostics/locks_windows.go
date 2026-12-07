//go:build windows

package diagnostics

import "time"

// streamLockTimeout bounds how long a protected mutation waits for another
// process's stream lock. Windows peers hold the lock across a whole append, and
// the FileLockEx retry loop routinely exceeds the Unix bound: 100ms dropped 24
// to 38 records of 300 in measured two-process runs, while 5s lost none across
// 30. The bound is measured, not guaranteed: a record that still cannot lock is
// dropped rather than written unprotected.
const streamLockTimeout = 5 * time.Second
