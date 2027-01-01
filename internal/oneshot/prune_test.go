package oneshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func pruneRunDir(projectRoot, name string) string {
	return filepath.Join(projectRoot, steinerDirName, oneshotStateDirName, name)
}

func writePruneRun(t *testing.T, projectRoot, name string, manifest Manifest) {
	t.Helper()
	dir := pruneRunDir(projectRoot, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create run state dir: %v", err)
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.json"), data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func completedRunManifest(id string, updatedAt time.Time) Manifest {
	return Manifest{
		RunID:               id,
		Slug:                "done",
		Task:                "done",
		PhaseStatuses:       map[Phase]PhaseStatus{PhasePlan: PhaseStatusDone, PhaseImplement: PhaseStatusDone, PhaseReview: PhaseStatusDone},
		FinalizationVersion: finalizationVersion,
		ReportState:         reportStateWritten,
		ReportPath:          "final-report.json",
		CloseoutState:       closeoutStateCreated,
		CreatedAt:           updatedAt.Add(-time.Hour),
		UpdatedAt:           updatedAt,
	}
}

func TestPruneCompletedRuns(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-completedRunRetention - time.Hour)
	recent := now.Add(-time.Hour)

	cases := []struct {
		name       string
		dirName    string
		manifest   func() Manifest
		corrupt    bool
		holdLock   bool
		wantRemove bool
	}{
		{
			name:       "completed old removed",
			dirName:    "old001",
			manifest:   func() Manifest { return completedRunManifest("old001", old) },
			wantRemove: true,
		},
		{
			name:     "completed recent kept",
			dirName:  "new001",
			manifest: func() Manifest { return completedRunManifest("new001", recent) },
		},
		{
			name:    "failed old kept",
			dirName: "fail01",
			manifest: func() Manifest {
				m := completedRunManifest("fail01", old)
				m.PhaseStatuses[PhaseImplement] = PhaseStatusFailed
				return m
			},
		},
		{
			name:    "incomplete phase old kept",
			dirName: "inc001",
			manifest: func() Manifest {
				m := completedRunManifest("inc001", old)
				m.PhaseStatuses[PhaseImplement] = PhaseStatusPending
				return m
			},
		},
		{
			name:    "pending report old kept",
			dirName: "rpt001",
			manifest: func() Manifest {
				m := completedRunManifest("rpt001", old)
				m.ReportState = reportStatePending
				return m
			},
		},
		{
			name:    "unknown closeout old kept",
			dirName: "unk001",
			manifest: func() Manifest {
				m := completedRunManifest("unk001", old)
				m.CloseoutState = closeoutStateUnknown
				return m
			},
		},
		{
			name:    "retry authorized old kept",
			dirName: "ret001",
			manifest: func() Manifest {
				m := completedRunManifest("ret001", old)
				m.CloseoutState = closeoutStateRetryAuthorized
				return m
			},
		},
		{
			name:     "directory name mismatch kept",
			dirName:  "other1",
			manifest: func() Manifest { return completedRunManifest("mismatch1", old) },
		},
		{
			name:     "corrupt manifest kept",
			dirName:  "bad001",
			corrupt:  true,
			manifest: func() Manifest { return Manifest{} },
		},
		{
			name:     "live locked kept",
			dirName:  "lock01",
			manifest: func() Manifest { return completedRunManifest("lock01", old) },
			holdLock: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			projectRoot := t.TempDir()
			dir := pruneRunDir(projectRoot, tc.dirName)
			if tc.corrupt {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("create corrupt run dir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{not json"), 0o644); err != nil {
					t.Fatalf("write corrupt manifest: %v", err)
				}
			} else {
				writePruneRun(t, projectRoot, tc.dirName, tc.manifest())
			}
			if tc.holdLock {
				lock, err := AcquireRunLock(projectRoot, RunIdentity{ID: tc.dirName})
				if err != nil {
					t.Fatalf("hold run lock: %v", err)
				}
				t.Cleanup(func() { _ = lock.Release() })
			}

			removed, err := PruneCompletedRuns(context.Background(), projectRoot, now)
			if err != nil {
				t.Fatalf("PruneCompletedRuns: %v", err)
			}
			wantRemoved := 0
			if tc.wantRemove {
				wantRemoved = 1
			}
			if removed != wantRemoved {
				t.Errorf("removed = %d, want %d", removed, wantRemoved)
			}
			_, err = os.Stat(dir)
			if tc.wantRemove && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("run state %s remains after prune: %v", tc.dirName, err)
			}
			if !tc.wantRemove && err != nil {
				t.Errorf("run state %s was removed: %v", tc.dirName, err)
			}
			if tc.wantRemove {
				if left := pruningTombstones(t, projectRoot); len(left) != 0 {
					t.Errorf("prune left tombstones behind: %v", left)
				}
			}
		})
	}
}

// pruningTombstones lists the leftover prune tombstones under the state dir.
func pruningTombstones(t *testing.T, projectRoot string) []string {
	t.Helper()
	stateDir := filepath.Join(projectRoot, steinerDirName, oneshotStateDirName)
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("read oneshot state dir: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), pruningTombstonePrefix) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestPruneCompletedRunsRemovesLeftoverTombstone(t *testing.T) {
	now := time.Now().UTC()
	projectRoot := t.TempDir()
	tombstoneName := pruningTombstonePrefix + "aborted1-deadbeef"
	writePruneRun(t, projectRoot, tombstoneName, completedRunManifest("aborted1", now.Add(-completedRunRetention-time.Hour)))

	removed, err := PruneCompletedRuns(context.Background(), projectRoot, now)
	if err != nil {
		t.Fatalf("PruneCompletedRuns: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	if _, err := os.Stat(pruneRunDir(projectRoot, tombstoneName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("leftover tombstone remains after prune: %v", err)
	}
	if left := pruningTombstones(t, projectRoot); len(left) != 0 {
		t.Errorf("tombstones remain after prune: %v", left)
	}
}

func TestListResumableRunsIgnoresPruningTombstones(t *testing.T) {
	now := time.Now().UTC()
	projectRoot := t.TempDir()
	// A resumable manifest inside a tombstone must not be listed as a run.
	pending := completedRunManifest("gone01", now)
	pending.PhaseStatuses[PhaseReview] = PhaseStatusPending
	writePruneRun(t, projectRoot, pruningTombstonePrefix+"gone01-deadbeef", pending)

	runs, err := ListResumableRuns(projectRoot)
	if err != nil {
		t.Fatalf("ListResumableRuns: %v", err)
	}
	if len(runs) != 0 {
		t.Errorf("ListResumableRuns listed tombstone entries: %+v", runs)
	}
}

func TestPruneCompletedRunsLeavesResumableListingUnchanged(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-completedRunRetention - time.Hour)
	projectRoot := t.TempDir()

	writePruneRun(t, projectRoot, "olddone", completedRunManifest("olddone", old))
	writePruneRun(t, projectRoot, "newdone", completedRunManifest("newdone", now.Add(-time.Hour)))
	failed := completedRunManifest("failed", old)
	failed.PhaseStatuses[PhaseReview] = PhaseStatusFailed
	writePruneRun(t, projectRoot, "failed", failed)
	pending := completedRunManifest("pending", old)
	pending.ReportState = reportStatePending
	writePruneRun(t, projectRoot, "pending", pending)

	before, err := ListResumableRuns(projectRoot)
	if err != nil {
		t.Fatalf("ListResumableRuns before prune: %v", err)
	}
	removed, err := PruneCompletedRuns(context.Background(), projectRoot, now)
	if err != nil {
		t.Fatalf("PruneCompletedRuns: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	after, err := ListResumableRuns(projectRoot)
	if err != nil {
		t.Fatalf("ListResumableRuns after prune: %v", err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("resumable listing changed after prune: before %+v, after %+v", before, after)
	}
	if _, err := os.Stat(pruneRunDir(projectRoot, "olddone")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old completed run state remains: %v", err)
	}
	for _, name := range []string{"newdone", "failed", "pending"} {
		if _, err := os.Stat(pruneRunDir(projectRoot, name)); err != nil {
			t.Errorf("run state %s was removed: %v", name, err)
		}
	}
}

func TestPruneCompletedRunsHonoursCancellation(t *testing.T) {
	now := time.Now().UTC()
	projectRoot := t.TempDir()
	writePruneRun(t, projectRoot, "olddone", completedRunManifest("olddone", now.Add(-completedRunRetention-time.Hour)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	removed, err := PruneCompletedRuns(ctx, projectRoot, now)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PruneCompletedRuns error = %v, want context.Canceled", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
	if _, err := os.Stat(pruneRunDir(projectRoot, "olddone")); err != nil {
		t.Errorf("cancelled prune removed run state: %v", err)
	}
}

func TestPruneCompletedRunsMissingStateDir(t *testing.T) {
	removed, err := PruneCompletedRuns(context.Background(), t.TempDir(), time.Now())
	if err != nil || removed != 0 {
		t.Fatalf("PruneCompletedRuns = %d, %v; want 0, nil", removed, err)
	}
}
