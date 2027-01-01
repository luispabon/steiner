//go:build linux

package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// retireLegacyHomeCache implements RetireLegacyHomeCache on Linux, the only
// platform with both the tmp dir liveness probe and forceRemoveAll.
func retireLegacyHomeCache(opts LegacyCacheCleanupOptions) <-chan struct{} {
	done := make(chan struct{})
	home := filepath.Join(opts.ProjectRoot, ".steiner", "home")
	if safeDirectoryPath(opts.ProjectRoot, home) != nil {
		// No real sandbox home, or one whose path leaves the root or crosses a
		// symlink: nothing under it is a cache Steiner created.
		close(done)
		return done
	}
	if err := renameLegacyHomeCache(opts, home); err != nil {
		slog.Warn("retire legacy sandbox cache", "error", err)
	}
	go func() {
		defer close(done)
		removeLegacyHomeCaches(home)
	}()
	return done
}

// renameLegacyHomeCache renames the private cache to a retired name. A cache
// that is not a real directory, or that another live session may be binding,
// stays where it is.
func renameLegacyHomeCache(opts LegacyCacheCleanupOptions, home string) error {
	cacheDir := privateCacheDir(home)
	if safeDirectoryPath(opts.ProjectRoot, cacheDir) != nil {
		return nil
	}
	live, err := otherLiveTmpDir(opts.TmpDirParent, opts.OwnTmpDir)
	if err != nil {
		return err
	}
	if live {
		return nil
	}
	suffix, err := legacyCacheSuffix()
	if err != nil {
		return err
	}
	if err := os.Rename(cacheDir, filepath.Join(home, legacyCachePrefix+suffix)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Another runtime retired the cache first.
			return nil
		}
		return fmt.Errorf("rename legacy sandbox cache: %w", err)
	}
	return nil
}

// otherLiveTmpDir reports whether any sandbox tmp dir under parentDir belongs
// to another live session. A directory whose lock cannot be probed counts as
// live, because its owner cannot be ruled out. ownDir is skipped: probing it
// would collide with the lock this process already holds. A session that has
// created its tmp dir but not yet locked it is the one window this probe cannot
// see.
func otherLiveTmpDir(parentDir, ownDir string) (bool, error) {
	info, err := os.Lstat(parentDir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect sandbox tmp parent: %w", err)
	}
	if !tmpDirIsRealDirectory(info) {
		return true, nil
	}
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return false, fmt.Errorf("read sandbox tmp parent: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(parentDir, entry.Name())
		if ownDir != "" && filepath.Clean(dir) == filepath.Clean(ownDir) {
			continue
		}
		if !tmpDirLockFree(dir) {
			return true, nil
		}
	}
	return false, nil
}

// tmpDirLockFree reports whether dir's liveness lock is free, so no live
// runtime owns it. A held lock, a missing directory and a lock that cannot be
// probed all count as not free.
func tmpDirLockFree(dir string) bool {
	lock, err := tmpDirLockAcquire(dir)
	if err != nil {
		return false
	}
	// Closing the descriptor releases the lock the verdict was read under.
	_ = lock.Close()
	return true
}

// legacyCacheSuffix returns the random hex suffix of a retired cache name, so
// two runtimes retiring the same project never collide.
func legacyCacheSuffix() (string, error) {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate legacy sandbox cache name: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// removeLegacyHomeCaches removes every retired cache directory under home,
// including the one just renamed and any left by a partial removal. It runs in
// the caller's goroutine and is never awaited at exit: whatever survives is
// retired again on the next startup. The freed size is not measured, because
// that would walk the tree a second time.
func removeLegacyHomeCaches(home string) {
	entries, err := os.ReadDir(home)
	if err != nil {
		slog.Warn("scan legacy sandbox caches", "path", home, "error", err)
		return
	}
	started := time.Now()
	var removed []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), legacyCachePrefix) {
			continue
		}
		path := filepath.Join(home, entry.Name())
		// Only a real directory is removed: a file or a symlink planted under
		// the same prefix is not something Steiner renamed.
		if info, err := os.Lstat(path); err != nil || !tmpDirIsRealDirectory(info) {
			continue
		}
		if err := forceRemoveAll(path); err != nil {
			slog.Warn("remove legacy sandbox cache", "path", path, "error", err)
			continue
		}
		removed = append(removed, path)
	}
	if len(removed) > 0 {
		slog.Info("legacy sandbox cache removed", "paths", removed, "elapsed", time.Since(started).Round(time.Millisecond))
	}
}
