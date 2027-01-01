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
// platform with both the tmp dir liveness probe and the rooted removal.
func retireLegacyHomeCache(opts LegacyCacheCleanupOptions) <-chan struct{} {
	done := make(chan struct{})
	home := filepath.Join(opts.ProjectRoot, ".steiner", "home")
	if safeDirectoryPath(opts.ProjectRoot, home) != nil {
		// No real sandbox home, or one whose path leaves the root or crosses a
		// symlink: nothing under it is a cache Steiner created.
		close(done)
		return done
	}
	homeRoot, ok, err := openRetirableHome(opts.ProjectRoot)
	if err != nil || !ok {
		if err != nil {
			slog.Warn("open sandbox home", "path", home, "error", err)
		}
		close(done)
		return done
	}
	if err := renameLegacyHomeCache(opts, homeRoot); err != nil {
		slog.Warn("retire legacy sandbox cache", "error", err)
	}
	go func() {
		defer close(done)
		defer func() { _ = homeRoot.Close() }() // read-only handle unless a chmod ran
		removeLegacyHomeCaches(homeRoot, home)
	}()
	return done
}

// openRetirableHome opens the verified sandbox home as the handle the rename
// and the sweep work from, so they stay inside the directory safeDirectoryPath
// accepted. ok is false when the home no longer is a real directory inside the
// project, and the caller leaves it alone.
func openRetirableHome(projectRoot string) (homeRoot *os.Root, ok bool, err error) {
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return nil, false, fmt.Errorf("open project root: %w", err)
	}
	// The home is opened as its own handle; the project root handle is done.
	defer func() { _ = root.Close() }()
	return openVerifiedDir(root, filepath.Join(".steiner", "home"))
}

// renameLegacyHomeCache renames the private cache to a retired name through
// homeRoot. A cache that is not a real directory, or that another live session
// may be binding, stays where it is.
func renameLegacyHomeCache(opts LegacyCacheCleanupOptions, homeRoot *os.Root) error {
	info, err := homeRoot.Lstat(privateCacheName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect legacy sandbox cache: %w", err)
	}
	if !tmpDirIsRealDirectory(info) {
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
	if err := homeRoot.Rename(privateCacheName, legacyCachePrefix+suffix); err != nil {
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
// created its tmp dir but has not locked it yet is the one window this probe
// cannot see, so its mounted private cache can be renamed away and rebuilt
// from misses; acquireOwnTmpDirLock's retry covers the reverse case, a session
// whose own lock is probed while it is starting.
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

// removeLegacyHomeCaches removes every retired cache directory under homeRoot,
// including the one just renamed and any left by a partial removal. Listing,
// the directory check and the removal all resolve through homeRoot, so a
// sandboxed process that can write .steiner/home cannot point them at a
// directory outside the project. It runs in the caller's goroutine and is never
// awaited at exit: whatever survives is retired again on the next startup. The
// freed size is not measured, because that would walk the tree a second time.
func removeLegacyHomeCaches(homeRoot *os.Root, home string) {
	entries, err := fs.ReadDir(homeRoot.FS(), ".")
	if err != nil {
		slog.Warn("scan legacy sandbox caches", "path", home, "error", err)
		return
	}
	started := time.Now()
	var removed []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, legacyCachePrefix) {
			continue
		}
		// Only a real directory is removed: a file or a symlink under the same
		// prefix is not something Steiner renamed, and neither is followed.
		if info, err := homeRoot.Lstat(name); err != nil || !tmpDirIsRealDirectory(info) {
			continue
		}
		path := filepath.Join(home, name)
		if err := removeRootedTree(homeRoot, name); err != nil {
			slog.Warn("remove legacy sandbox cache", "path", path, "error", err)
			continue
		}
		removed = append(removed, path)
	}
	if len(removed) > 0 {
		slog.Info("legacy sandbox cache removed", "paths", removed, "elapsed", time.Since(started).Round(time.Millisecond))
	}
}

// removeRootedTree removes name under root, marking every directory in it 0o700
// first so a read-only tree can still be unlinked. Every step resolves through
// root, so nothing outside it is reached.
func removeRootedTree(root *os.Root, name string) error {
	// Best-effort walk, like forceRemoveAll: an entry that vanished or was
	// swapped mid-walk is skipped, and the removal below reports what is left.
	_ = fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			chmodRootedDir(root, p)
		}
		return nil
	})
	return root.RemoveAll(name)
}

// chmodRootedDir marks the directory at p in root 0o700 through the handle it
// opens, so a directory swapped for a symlink cannot retarget the chmod, and
// root refuses any resolution that leaves it.
func chmodRootedDir(root *os.Root, p string) {
	dir, err := root.OpenFile(p, os.O_RDONLY, 0)
	if err != nil {
		return
	}
	// best-effort cleanup; the close error has nothing left to report
	_ = dir.Chmod(0o700)
	_ = dir.Close()
}
