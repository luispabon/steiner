package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// errTmpDirLockUnsupported reports that the platform offers no advisory lock
// for a sandbox tmp directory, so its liveness cannot be determined.
var errTmpDirLockUnsupported = errors.New("sandbox tmp dir locking is unsupported on this platform")

// errTmpDirLockBusy reports that another process holds the liveness lock on a
// sandbox tmp directory, which means the directory belongs to a live runtime.
var errTmpDirLockBusy = errors.New("sandbox tmp dir is locked by a live process")

// errTmpOwnershipUncertain reports that an attempted release of the session tmp
// directory's owner handle or liveness lock failed, so the handle may still be
// open. Unlike the broader cleanup markers it is terminal for recovery: the
// configured Windows session must not acquire or recreate ownership afterwards.
var errTmpOwnershipUncertain = errors.New("sandbox tmp dir ownership release is uncertain")

// ErrTmpDirLockUnsupported reports that the platform or filesystem cannot lock
// the sandbox tmp directory's coordination files. Callers report it as sandbox
// unavailability rather than as a generic startup failure.
var ErrTmpDirLockUnsupported = errTmpDirLockUnsupported

// ErrTmpDirExists reports that the preselected sandbox tmp directory path is
// already taken by another session. The caller picks a new name; the existing
// path is never touched.
var ErrTmpDirExists = errors.New("sandbox tmp dir already exists")

// tmpDirLockAcquire acquires the lifetime liveness lock on a sandbox tmp
// directory through the directory inode itself. Tests replace it to simulate
// lock failures. Windows has no directory inode lock; it replaces the ownership
// seam below instead.
var tmpDirLockAcquire = acquireTmpDirLock

// tmpLockPaths returns the parent lock that serialises creation, recreation,
// adoption and cleanup of every sandbox tmp directory under sandboxTmpParent,
// and the function naming each directory's liveness lock file. The key is
// derived from the resolved parent path, so sibling sessions agree on both lock
// paths. Both are joined with Windows separators on every host, because the
// layout is Windows' and the path function is unit tested off Windows.
func tmpLockPaths(locksDir, sandboxTmpParent string, resolve func(string) (string, error)) (string, func(string) string, error) {
	if locksDir == "" {
		return "", nil, errors.New("sandbox tmp lock directory is empty")
	}
	if sandboxTmpParent == "" {
		return "", nil, errors.New("sandbox tmp parent is empty")
	}
	final, err := resolve(sandboxTmpParent)
	if err != nil {
		return "", nil, fmt.Errorf("resolve sandbox tmp parent: %w", err)
	}
	key := tmpLockKey(final)
	parentLock := tmpLockPath(locksDir, key+".cleanup.lock")
	dirLock := func(name string) string {
		return tmpLockPath(locksDir, key+"-"+name+".lock")
	}
	return parentLock, dirLock, nil
}

// tmpLockKey returns the stable key for a final sandbox tmp parent path: the
// first 16 hex characters of its sha256. Windows compares paths
// case-insensitively and accepts either separator, so the key folds case and
// separators before hashing, and two spellings of one parent share a key. The
// resolver behind tmpLockPaths reports the final path, so junctions, symlinks
// and 8.3 short names already share it.
func tmpLockKey(parent string) string {
	normalized := strings.TrimRight(strings.ReplaceAll(parent, "/", `\`), `\`)
	sum := sha256.Sum256([]byte(strings.ToLower(normalized)))
	return hex.EncodeToString(sum[:8])
}

// tmpLockPath joins one lock file name onto locksDir with a Windows separator,
// so the lock layout does not depend on the host the path is built on.
func tmpLockPath(locksDir, name string) string {
	return strings.TrimRight(locksDir, `\/`) + `\` + name
}

// tmpDirIsRealDirectory reports whether info describes a real directory at the
// path it was read from. Windows reports a junction as a directory flagged
// os.ModeIrregular rather than a symlink, so rejecting only os.ModeSymlink would
// let a junction stand in for the session tmp dir and make cleanup follow it.
func tmpDirIsRealDirectory(info os.FileInfo) bool {
	return info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
}

// tmpDirOwnerNamesPath reports whether owner is an open handle on the real
// directory at dir, rather than a symlink, a junction, a non-directory or a
// different directory.
//
// os.SameFile compares device and inode (file ID on Windows). Reuse of an
// identifier after the original directory was deleted is a theoretical
// ambiguity; the handle just opened is the primary ownership signal, and this
// check only rejects a path swapped between the open and the Lstat.
func tmpDirOwnerNamesPath(owner *os.File, dir string) bool {
	if owner == nil {
		return false
	}
	pathInfo, err := os.Lstat(dir)
	if err != nil || !tmpDirIsRealDirectory(pathInfo) {
		return false
	}
	lockedInfo, err := owner.Stat()
	return err == nil && os.SameFile(lockedInfo, pathInfo)
}

// tmpDirOwnership is the platform hold a sandbox keeps on its session tmp
// directory while it is alive: the open directory handle whose identity
// os.SameFile compares, and, where the platform keeps liveness in a separate
// lock file, that held lock.
type tmpDirOwnership struct {
	owner    *os.File
	liveness filelock.Handle
}

// release closes the holds without removing anything. Errors are discarded: a
// failed close only leaks a descriptor until process exit, which also drops the
// kernel lock. Calling it again after the holds were already released is
// harmless.
func (o tmpDirOwnership) release() {
	if o.owner != nil {
		_ = o.owner.Close()
	}
	if o.liveness != nil {
		_ = o.liveness.Release()
	}
}

// tmpDirOwnershipOps bundles the platform ownership protocol operations so a
// platform or test replaces all four together. Each field copies the signature
// of the operation its name selects.
type tmpDirOwnershipOps struct {
	Acquire  func(dir, locksDir string, previous tmpDirOwnership) (tmpDirOwnership, error)
	Install  func(dir, locksDir string, next, previous tmpDirOwnership) (tmpDirOwnership, error)
	Recreate func(root, dir, locksDir string, previous tmpDirOwnership) (tmpDirOwnership, error)
	Release  func(o tmpDirOwnership, dir, locksDir string, owned bool) error
}

// tmpDirOwnershipSeams holds the ownership protocol operations. The defaults
// are the directory-inode lock; tmpdir_lock_windows.go replaces the whole value
// with the parent-lock and liveness-lock-file protocol. The defaults are
// installed in init so the Recreate default can read the current Acquire field
// without an initialization cycle. Windows init already installs a complete
// value, so the default install leaves it alone.
var tmpDirOwnershipSeams tmpDirOwnershipOps

func init() {
	if tmpDirOwnershipSeams.Acquire != nil {
		return
	}
	tmpDirOwnershipSeams = tmpDirOwnershipOps{
		Acquire:  acquireTmpDirOwnershipDefault,
		Install:  installTmpDirOwnershipDefault,
		Recreate: recreateTmpDirDefault,
		Release:  releaseTmpDirOwnershipDefault,
	}
}

// acquireTmpDirOwnershipDefault takes the platform ownership of dir, replacing
// previous. locksDir is the protected directory holding coordination lock files
// and is empty where the directory lock itself is the liveness signal. The
// returned ownership is what the caller holds once the call returns, whether or
// not it succeeded: the new hold on success, previous while the platform left it
// in place, and the zero ownership once previous was released and no replacement
// could be taken, so a failed replacement never leaves released handles stored
// as if they still protected the directory. The implementation releases
// previous once the new ownership is in place, and earlier when the platform
// cannot hold both: Windows cannot lock one liveness lock file twice, so it
// releases previous after taking the parent lock. The install seam below decides
// whether previous is released again once next is verified.
//
// The default is the directory-inode lock; tmpdir_lock_windows.go replaces this
// seam, and the other seams below, with the parent-lock and liveness-lock-file
// protocol.

func acquireTmpDirOwnershipDefault(dir, _ string, previous tmpDirOwnership) (tmpDirOwnership, error) {
	owner, err := acquireOwnTmpDirLock(dir)
	if err != nil {
		return previous, err
	}
	return tmpDirOwnership{owner: owner}, nil
}

// tmpDirLockRetryDelay and tmpDirLockRetryAttempts bound how long this session
// waits for its own tmp dir liveness lock when the directory is busy. Twenty
// 25ms retries keep that wait at about half a second. Tests replace both.
var (
	tmpDirLockRetryDelay    = 25 * time.Millisecond
	tmpDirLockRetryAttempts = 20
)

// acquireOwnTmpDirLock takes this session's lifetime liveness lock on dir,
// retrying briefly while the lock is busy. Two windows make a busy lock on a
// directory this session owns momentary rather than a live owner: sibling
// sessions probing tmp dirs for orphan cleanup and legacy cache retirement
// hold the lock for the length of one non-blocking flock, and a session that
// has just created its own directory is not locked yet. Only a busy lock is
// retried; an unsupported or unexpected failure returns at once, and a lock
// still busy after the retries is reported as busy.
func acquireOwnTmpDirLock(dir string) (*os.File, error) {
	for attempt := 0; ; attempt++ {
		owner, err := tmpDirLockAcquire(dir)
		if err == nil || !errors.Is(err, errTmpDirLockBusy) || attempt >= tmpDirLockRetryAttempts {
			return owner, err
		}
		time.Sleep(tmpDirLockRetryDelay)
	}
}

// installTmpDirOwnershipDefault verifies a freshly acquired ownership against
// dir and returns the ownership to keep stored plus the error to report. The
// default releases a rejected next and keeps previous, which it releases only
// after validation. Windows releases previous during acquisition, so it
// releases a rejected next under the parent lock and keeps nothing: the handles
// were touched, so they cannot be stored as a hold.

func installTmpDirOwnershipDefault(dir, _ string, next, previous tmpDirOwnership) (tmpDirOwnership, error) {
	if !tmpDirOwnerNamesPath(next.owner, dir) {
		next.release()
		return previous, errTmpDirNotOwned
	}
	previous.release()
	return next, nil
}

// recreateTmpDirDefault recreates a missing session tmp directory and takes
// ownership of it. Platforms that serialise creation through a parent lock do
// both in one critical section, so a concurrent orphan sweep never sees the
// directory without its liveness lock. A failure reports the ownership that
// remains on the same terms as the Acquire seam.

func recreateTmpDirDefault(root, dir, locksDir string, previous tmpDirOwnership) (tmpDirOwnership, error) {
	if err := EnsureDirectoryPath(root, dir); err != nil {
		return previous, fmt.Errorf("recreate sandbox tmp dir: %w", err)
	}
	ownership, err := tmpDirOwnershipSeams.Acquire(dir, locksDir, previous)
	if err != nil {
		return ownership, fmt.Errorf("lock recreated sandbox tmp dir: %w", err)
	}
	return ownership, nil
}

// releaseTmpDirOwnershipDefault releases ownership of dir and, when owned,
// removes the directory and the lock files that belong to it.

func releaseTmpDirOwnershipDefault(o tmpDirOwnership, dir, _ string, owned bool) error {
	var removeErr error
	if owned && dir != "" {
		// Remove while the lock is held, so a peer cannot adopt the directory first.
		if err := os.RemoveAll(dir); err != nil {
			removeErr = fmt.Errorf("remove sandbox tmp dir: %w", err)
		}
	}
	o.release()
	return removeErr
}
