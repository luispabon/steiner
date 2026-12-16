//go:build windows

package sandbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// removeLockedOrphan removes one orphan directory whose liveness lock is free.
// The caller must hold the parent lock. The liveness lock file is deleted only
// after the directory is gone, so a failed removal stays sweepable.
func removeLockedOrphan(dir string, dirLock func(string) string, cutoff time.Time) bool {
	if !tmpDirOrphanCandidate(dir, cutoff) {
		return false
	}
	name := filepath.Base(dir)
	probe, err := tmpLockProbe(dirLock(name))
	if err != nil {
		// A missing lock file, a held lock and an unsupported probe are all
		// reasons to leave the directory alone.
		return false
	}
	if probe.Unsupported() {
		_ = probe.Release()
		return false
	}
	// Release before removing: the probe handle is opened without delete
	// sharing, so its lock file could not be deleted while the handle is open.
	if err := probe.Release(); err != nil {
		return false
	}
	// Re-check after the probe: the name must still hold the same kind of old
	// directory before anything is deleted.
	if !tmpDirOrphanCandidate(dir, cutoff) {
		return false
	}
	if err := removeTmpDirTree(dir); err != nil {
		return false
	}
	_ = os.Remove(dirLock(name))
	return true
}

// tmpDirOrphanCandidate reports whether dir is a real directory older than
// cutoff, so it is old enough to be an orphan and is not a symlink or junction.
func tmpDirOrphanCandidate(dir string, cutoff time.Time) bool {
	info, err := os.Lstat(dir)
	if err != nil || !tmpDirIsRealDirectory(info) {
		return false
	}
	return info.ModTime().Before(cutoff)
}

// removeTmpDirTree removes a directory and its contents, clearing read-only
// attributes first so a sandboxed process cannot pin a file or directory by
// marking it read-only. Best-effort: walk and chmod errors are ignored.
func removeTmpDirTree(path string) error {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(p, 0o666)
		}
		return nil
	})
	return os.RemoveAll(path)
}
