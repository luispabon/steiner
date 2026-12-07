//go:build windows

package fsatomic

import (
	"errors"
	"math/rand/v2"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// A Windows rename over an existing file fails while any process holds the
// destination open without FILE_SHARE_DELETE, and a scanner or indexer holding
// the temp file can fail it too. Both are transient, so retry briefly, as
// cmd/internal/robustio in the Go tree does.
const (
	renameRetryMin    = time.Millisecond
	renameRetryBudget = 2 * time.Second
)

// renameReplace renames src over dst, retrying transient Windows sharing
// errors with jittered exponential backoff for at most renameRetryBudget. It
// returns the last rename error once that budget is spent.
func renameReplace(src, dst string) error {
	return renameWithRetry(src, dst, nil)
}

// renameWithRetry is the retry loop behind renameReplace. onTransient, when
// non-nil, observes each blocked attempt; tests use it to release a held
// target only after a rename has actually failed.
func renameWithRetry(src, dst string, onTransient func(error)) error {
	deadline := time.Now().Add(renameRetryBudget)
	delay := renameRetryMin
	for {
		err := os.Rename(src, dst)
		if err == nil || !isTransientRenameError(err) {
			return err
		}
		if onTransient != nil {
			onTransient(err)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		// Jitter keeps concurrent writers from retrying in lockstep; the fixed
		// half of the delay guarantees the next attempt is not immediate.
		sleep := delay/2 + time.Duration(rand.Int64N(int64(delay/2)+1))
		if sleep > remaining {
			sleep = remaining
		}
		time.Sleep(sleep)
		delay = min(delay*2, renameRetryBudget)
	}
}

// isTransientRenameError reports whether err is a Windows sharing conflict that
// a later rename can succeed past.
func isTransientRenameError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case windows.ERROR_ACCESS_DENIED,
		windows.ERROR_FILE_NOT_FOUND,
		windows.ERROR_SHARING_VIOLATION:
		return true
	}
	return false
}
