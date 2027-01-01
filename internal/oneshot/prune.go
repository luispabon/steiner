package oneshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// completedRunRetention is how long a completed run's state directory is kept
// after its manifest was last updated.
const completedRunRetention = 30 * 24 * time.Hour

// PruneCompletedRuns removes state directories of completed runs older than
// completedRunRetention under projectRoot/.steiner/oneshot. It removes a run
// only when its manifest loads, the directory name matches manifest.RunID, the
// run is complete by the same predicates ListResumableRuns uses to skip it, the
// manifest is older than the retention window, and the run lock can be taken
// the way resume takes it. Failed, incomplete, live-locked, corrupt, and recent
// runs stay; their listing is unchanged.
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
		pruned, err := pruneCompletedRun(projectRoot, filepath.Join(stateDir, entry.Name()), entry.Name(), cutoff)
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
func pruneCompletedRun(projectRoot, runDir, name string, cutoff time.Time) (bool, error) {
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
	if err := os.RemoveAll(runDir); err != nil {
		_ = lock.Release()
		return false, fmt.Errorf("remove oneshot run state: %w", err)
	}
	// The lock file lived inside runDir, so Release drops only its handle.
	_ = lock.Release()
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
