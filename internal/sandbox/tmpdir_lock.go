package sandbox

import "errors"

// errTmpDirLockUnsupported reports that the platform offers no advisory
// directory lock, so tmp directory liveness cannot be determined.
var errTmpDirLockUnsupported = errors.New("sandbox tmp dir locking is unsupported on this platform")

// tmpDirLockAcquire acquires the lifetime liveness lock on a sandbox tmp
// directory. Tests replace it to simulate lock failures.
var tmpDirLockAcquire = acquireTmpDirLock
