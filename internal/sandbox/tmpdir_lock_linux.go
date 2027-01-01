//go:build linux

package sandbox

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/luispabon/steiner/internal/filelock"
)

// errTmpDirLockBusy reports that another process holds the liveness lock on a
// sandbox tmp directory, which means the directory belongs to a live runtime.
// It is declared in tmpdir_lock.go so the own-lock retry can match it on every
// platform.

// acquireTmpDirLock takes a non-blocking exclusive flock on the directory inode
// itself and returns the open file that holds it. Closing the file releases the
// lock, and the kernel drops it when the process dies, so a crashed runtime
// cannot leave its tmp directory permanently unremovable. os.OpenFile sets
// O_CLOEXEC, so wrapped commands never inherit the lock.
func acquireTmpDirLock(dir string) (*os.File, error) {
	file, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, fmt.Errorf("open sandbox tmp dir: %w", err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		// Every failure path must release the descriptor it just opened.
		_ = file.Close()
		return nil, tmpDirLockError(err)
	}
	return file, nil
}

// tmpDirLockError classifies a flock failure. A busy lock means a live owner.
// Every other failure is reported as unsupported so a filesystem that cannot
// provide the lock degrades to unprotected sandboxing instead of failing
// runtime setup. Cleanup probes are conservative for the same reason: a
// directory whose lock cannot be probed is never removed.
func tmpDirLockError(err error) error {
	busy, unavailable := filelock.FlockClassify(err)
	switch {
	case busy:
		return errTmpDirLockBusy
	case unavailable:
		return errTmpDirLockUnsupported
	default:
		return fmt.Errorf("%w: %w", errTmpDirLockUnsupported, err)
	}
}

// removeDirIfUnlocked removes dir when its liveness lock is free and it is
// still the directory that was just locked and still older than cutoff. A held
// lock means a live runtime owns dir; an unprobeable lock means liveness cannot
// be ruled out. Either way the directory is left alone.
func removeDirIfUnlocked(dir string, cutoff time.Time) bool {
	lock, err := tmpDirLockAcquire(dir)
	if err != nil {
		// ENOENT (already gone), a busy lock, and unsupported or unexpected
		// probe failures are all no-ops.
		return false
	}
	defer func() {
		// Closing the descriptor releases the flock. The verdict is already
		// recorded, so a close error has nothing left to report.
		_ = lock.Close()
	}()

	lockedInfo, err := lock.Stat()
	if err != nil || !lockedInfo.IsDir() || !lockedInfo.ModTime().Before(cutoff) {
		return false
	}
	pathInfo, err := os.Lstat(dir)
	if err != nil || pathInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(lockedInfo, pathInfo) {
		return false
	}
	return forceRemoveAll(dir) == nil
}

// forceRemoveAll removes path and its contents, chmod-ing directories to
// 0o700 first so read-only trees (e.g. Go module caches with 0o444 files)
// can still be unlinked. Best-effort: chmod and walk errors are ignored.
func forceRemoveAll(path string) error {
	// best-effort cleanup; a partial walk still removes what it reached
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			chmodDirNoFollow(p)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// chmodDirNoFollow marks dir 0o700 through a descriptor opened without
// following symlinks, so a directory swapped for a symlink between the walk and
// this call cannot retarget the chmod at a directory outside the tree. A path
// that is gone, is a symlink (ELOOP) or is not a directory (ENOTDIR) is
// skipped: the removal that follows unlinks it or fails on it, and neither is
// this function's business.
func chmodDirNoFollow(dir string) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	// best-effort cleanup; the close error has nothing left to report
	_ = unix.Fchmod(fd, 0o700)
	_ = unix.Close(fd)
}
