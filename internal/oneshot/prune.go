package oneshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// completedRunRetention is how long a completed run's state directory is
	// kept after its manifest was last updated.
	completedRunRetention = 30 * 24 * time.Hour
	// pruningTombstonePrefix names the directory a completed run's state is
	// renamed to before deletion. ListResumableRuns ignores dot-prefixed state
	// entries, and PruneCompletedRuns removes leftover tombstones.
	pruningTombstonePrefix = ".pruning-"
)

// PruneCompletedRuns removes state directories of completed runs older than
// completedRunRetention under projectRoot/.steiner/oneshot. It removes a run
// only when its manifest loads, the directory name matches manifest.RunID, the
// run is complete by the same predicates ListResumableRuns uses to skip it, the
// manifest is older than the retention window, and the run lock can be taken
// the way resume takes it. Failed, incomplete, live-locked, corrupt, and recent
// runs stay; their listing is unchanged. Leftover pruning tombstones from an
// interrupted removal are removed too.
func PruneCompletedRuns(ctx context.Context, projectRoot string, now time.Time) (int, error) {
	stateDir := filepath.Join(projectRoot, steinerDirName, oneshotStateDirName)
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("read oneshot state dir: %w", err)
	}
	cutoff := now.Add(-completedRunRetention)
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		path := filepath.Join(stateDir, entry.Name())
		if strings.HasPrefix(entry.Name(), pruningTombstonePrefix) {
			if err := os.RemoveAll(path); err != nil {
				return removed, fmt.Errorf("remove oneshot prune tombstone: %w", err)
			}
			removed++
			continue
		}
		pruned, err := pruneCompletedRun(projectRoot, stateDir, entry.Name(), cutoff)
		if err != nil {
			return removed, err
		}
		if pruned {
			removed++
		}
	}
	return removed, nil
}

// pruneCompletedRun removes one run's state directory when every condition for
// pruning holds. Skip cases return false with no error.
func pruneCompletedRun(projectRoot, stateDir, name string, cutoff time.Time) (bool, error) {
	runDir := filepath.Join(stateDir, name)
	manifest, ok := loadCompletedRun(filepath.Join(runDir, "run.json"), name, cutoff)
	if !ok {
		return false, nil
	}
	identity := RunIdentity{ID: manifest.RunID, Slug: manifest.Slug}
	lock, err := AcquireRunLock(projectRoot, identity)
	if err != nil {
		// A held lock, or a lock that cannot be acquired, means the run is not
		// ours to remove.
		return false, nil
	}
	// Re-read under the lock so a resume that completed after the first read is
	// not deleted with stale state.
	manifest, ok = loadCompletedRun(filepath.Join(runDir, "run.json"), name, cutoff)
	if !ok || manifest.RunID != identity.ID {
		_ = lock.Release()
		return false, nil
	}
	suffix, err := generateRunID()
	if err != nil {
		_ = lock.Release()
		return false, fmt.Errorf("name oneshot prune tombstone: %w", err)
	}
	tombstone := filepath.Join(stateDir, pruningTombstonePrefix+identity.ID+"-"+suffix)
	// Rename before deleting so an interrupted RemoveAll leaves only a
	// dot-prefixed tombstone that the listing ignores and the next prune
	// removes, never a half-deleted run directory the loader rejects forever.
	if err := os.Rename(runDir, tombstone); err != nil {
		_ = lock.Release()
		return false, fmt.Errorf("rename oneshot run state for pruning: %w", err)
	}
	// The run lock is a file inside runDir, so the rename carried it into the
	// tombstone: nothing remains at the old lock path, and Release sees the path
	// gone and only drops its handle.
	_ = lock.Release()
	if err := os.RemoveAll(tombstone); err != nil {
		return false, fmt.Errorf("remove oneshot run tombstone: %w", err)
	}
	return true, nil
}

// loadCompletedRun loads the manifest at path and reports whether its run may
// be pruned: the manifest parses, its RunID matches the directory name, the run
// is complete by ListResumableRuns' skip predicates, and it was last updated
// before cutoff.
func loadCompletedRun(path, name string, cutoff time.Time) (Manifest, bool) {
	manifest, err := readManifestFile(path)
	if err != nil {
		return Manifest{}, false
	}
	if manifest.RunID != name {
		return Manifest{}, false
	}
	if !completedRun(manifest) || !manifest.UpdatedAt.Before(cutoff) {
		return Manifest{}, false
	}
	return manifest, true
}

// completedRun reports whether the run has no resumable work. It combines the
// same predicates ListResumableRuns uses to skip a completed run.
func completedRun(manifest Manifest) bool {
	if _, incomplete := firstIncompletePhase(manifest); incomplete {
		return false
	}
	return !reportPending(manifest) && !closeoutOutcomeUnknown(manifest) && !closeoutRetryable(manifest)
}
