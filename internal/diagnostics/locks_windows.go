//go:build windows

package diagnostics

import "time"

// streamLockTimeout bounds how long a protected mutation waits for another
// process's stream lock. The Windows bound is longer than the Unix one because
// a peer holds the lock across a whole append. A record that still cannot lock
// within this bound is dropped rather than written unprotected.
const streamLockTimeout = 5 * time.Second
