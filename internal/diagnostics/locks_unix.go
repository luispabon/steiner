//go:build !windows

package diagnostics

import "time"

// streamLockTimeout bounds how long a protected mutation waits for another
// process's stream lock. Diagnostics is best effort, so a skipped record costs
// less than an append parked behind a peer that holds the lock.
const streamLockTimeout = 100 * time.Millisecond
