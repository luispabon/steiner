//go:build !unix && !windows

package usagestats

// otherFileLocker is the fallback locker for platforms without a flock
// equivalent wired up (neither unix nor windows). It cannot provide
// cross-process locking, so its lock reports an explicit error: a caller that
// ignored it would persist aggregate stats unlocked and risk clobbering
// concurrent writers. Persistence callers treat that error as "skip this write"
// rather than failing the run.
type otherFileLocker struct{}

func newFileLocker() fileLocker {
	return &otherFileLocker{}
}

func (*otherFileLocker) lock(uintptr, string) error {
	return errLockingUnsupported
}

func (*otherFileLocker) unlock(uintptr, string) error {
	return nil
}
