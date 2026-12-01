package filesearch

import (
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/charlievieth/fastwalk"
)

// walkEntries walks start and records every entry through the collector. Paths
// stay relative to the collector's root, directories get a trailing "/", and
// symlinks are listed but never followed. Errors below start are skipped (the
// walker keeps its previous behaviour of ignoring unreadable entries); an error
// on start itself is returned.
func walkEntries(c *pathCollector, start string) error {
	err := fastwalk.Walk(&fastwalk.Config{Follow: false}, start, func(entryPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entryPath == start {
				return walkErr
			}
			if entry != nil && entry.IsDir() {
				return fastwalk.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(c.root, entryPath)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		isDir := entry.IsDir()
		if !c.add(rel, isDir) && isDir {
			return fastwalk.SkipDir
		}
		if c.stopped() {
			return errScanStopped
		}
		return nil
	})
	if errors.Is(err, errScanStopped) {
		return nil
	}
	return err
}
