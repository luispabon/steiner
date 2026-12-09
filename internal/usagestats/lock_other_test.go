//go:build !unix && !windows

package usagestats

import (
	"errors"
	"testing"
)

func TestOtherFileLockerRejectsUnlockedPersistence(t *testing.T) {
	if err := newFileLocker().lock(0, "/nonexistent/cache-stats.json"); !errors.Is(err, errLockingUnsupported) {
		t.Fatalf("lock error = %v, want errLockingUnsupported", err)
	}
}
