package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
	"github.com/luispabon/steiner/internal/fsatomic"
)

const (
	storeVersion = 1
	// retentionDays bounds how long snapshots are kept, measured from the
	// Append call that prunes them.
	retentionDays = 35
	// dedupeWindow is how recent an identical stored state must be for Append
	// to skip the write.
	dedupeWindow = time.Hour
)

// Store persists snapshot history in one JSON file. Appends take an exclusive
// lock on a sibling .lock file, merge with the current file contents, and
// replace the file atomically, so separate processes do not drop each other's
// snapshots. Reads take no lock; the atomic rename keeps them consistent.
type Store struct {
	path string
}

// storeFile is the on-disk format.
type storeFile struct {
	Version   int        `json:"version"`
	Snapshots []Snapshot `json:"snapshots"`
}

// errLockingUnsupported is returned when the platform or filesystem cannot lock
// the store file. Append fails closed instead of writing unlocked, which could
// clobber a concurrent writer's snapshots.
var errLockingUnsupported = errors.New("quota store file locking is unsupported on this platform")

// storeFileLock is the part of a *filelock.Lock this package uses. It is an
// interface so a test can present the unsupported or failing lock a filesystem
// cannot force.
type storeFileLock interface {
	Unsupported() bool
	Chmod(mode os.FileMode) error
	Release() error
}

// acquireStoreLock takes the store lock through internal/filelock. Tests
// replace it to exercise unsupported and failing acquisition.
var acquireStoreLock = func(ctx context.Context, path string) (storeFileLock, error) {
	lock, err := filelock.Acquire(ctx, path)
	if lock == nil {
		return nil, err
	}
	return lock, nil
}

// heldLocks keeps the locks lockFile takes until unlockFile releases them,
// keyed by lock path because filelock.Lock holds its lock file descriptor open
// until Release.
var heldLocks = struct {
	sync.Mutex
	byPath map[string]storeFileLock
}{byPath: make(map[string]storeFileLock)}

// lockFile takes an exclusive lock on dataPath+".lock" with no cancellation at
// the store boundary, retains the handle until unlockFile, and returns it so
// the caller can adjust the lock file through the held descriptor. A lock that
// excludes nothing is released and reported through errLockingUnsupported, so
// Append never writes unlocked.
func lockFile(dataPath string) (storeFileLock, error) {
	lockPath := dataPath + ".lock"
	lock, err := acquireStoreLock(context.Background(), lockPath)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	if lock.Unsupported() {
		_ = lock.Release() // best-effort: there is no lock to keep either way
		return nil, fmt.Errorf("%w: %s", errLockingUnsupported, lockPath)
	}
	heldLocks.Lock()
	defer heldLocks.Unlock()
	heldLocks.byPath[lockPath] = lock
	return lock, nil
}

// unlockFile releases the lock lockFile retained for dataPath. It is a no-op
// when no lock is held for that path.
func unlockFile(dataPath string) error {
	lockPath := dataPath + ".lock"
	heldLocks.Lock()
	lock := heldLocks.byPath[lockPath]
	delete(heldLocks.byPath, lockPath)
	heldLocks.Unlock()
	if lock == nil {
		return nil
	}
	return lock.Release()
}

// NewStore returns a Store that persists to path.
func NewStore(path string) *Store {
	return &Store{path: path}
}

// DefaultStorePath returns $XDG_STATE_HOME/steiner/quota-history.json, or
// ~/.local/state/steiner/quota-history.json when XDG_STATE_HOME is unset.
func DefaultStorePath() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "steiner", "quota-history.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".local", "state", "steiner", "quota-history.json"), nil
}

// Append persists snap. It skips the write when the newest stored snapshot for
// the same account has identical state (ignoring FetchedAt and Source, and
// comparing reset times within resetsAtTolerance) and was fetched less than an
// hour before now. Snapshots fetched more than 35 days before now are pruned.
func (s *Store) Append(snap Snapshot, now time.Time) error {
	_, _, err := s.append(snap, now)
	return err
}

// append is Append reporting whether it wrote the file. When it skips, it also
// returns the stored snapshot that matched, so the caller can keep that snapshot
// as its dedupe baseline; a write returns a zero snapshot.
func (s *Store) append(snap Snapshot, now time.Time) (written bool, matched Snapshot, err error) {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, Snapshot{}, fmt.Errorf("create quota store dir: %w", err)
	}
	// The lock is taken on a sibling file, never the data file: write replaces
	// the data file's inode on every write, so a lock on it would not exclude
	// a writer that opened the previous inode.
	lock, err := lockFile(s.path)
	if err != nil {
		return false, Snapshot{}, err
	}
	defer func() {
		_ = unlockFile(s.path)
	}()
	// Tighten a lock file left by an older writer through the held descriptor,
	// so a symlink swapped in at the lock path cannot redirect the change.
	// Failing here stops the append rather than writing history under a loose
	// lock file.
	if err := lock.Chmod(0o600); err != nil {
		return false, Snapshot{}, fmt.Errorf("chmod quota store lock: %w", err)
	}

	snaps, err := s.readAll()
	if err != nil {
		return false, Snapshot{}, err
	}
	if prev, ok := latestOf(snaps, snap.AccountKey); ok && sameState(prev, snap) && now.Sub(prev.FetchedAt) < dedupeWindow {
		return false, prev, nil
	}

	cutoff := now.Add(-retentionDays * 24 * time.Hour)
	kept := snaps[:0]
	for _, old := range snaps {
		if !old.FetchedAt.Before(cutoff) {
			kept = append(kept, old)
		}
	}
	return true, Snapshot{}, s.write(append(kept, snap))
}

// Latest returns the newest stored snapshot for each account key.
func (s *Store) Latest() (map[string]Snapshot, error) {
	snaps, err := s.readAll()
	if err != nil {
		return nil, err
	}
	latest := make(map[string]Snapshot)
	for _, snap := range snaps {
		latest[snap.AccountKey] = snap
	}
	return latest, nil
}

// readAll returns every stored snapshot sorted oldest first. A missing file
// yields no snapshots. A file that fails to decode is an error, so Append never
// overwrites history it could not read.
func (s *Store) readAll() ([]Snapshot, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read quota store: %w", err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var sf storeFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return nil, fmt.Errorf("decode quota store: %w", err)
	}
	if sf.Version != storeVersion {
		return nil, fmt.Errorf("decode quota store: unsupported version %d", sf.Version)
	}
	slices.SortStableFunc(sf.Snapshots, func(a, b Snapshot) int {
		return a.FetchedAt.Compare(b.FetchedAt)
	})
	return sf.Snapshots, nil
}

// write replaces the store file with snaps through a temp file and rename.
func (s *Store) write(snaps []Snapshot) error {
	data, err := json.Marshal(storeFile{Version: storeVersion, Snapshots: snaps})
	if err != nil {
		return fmt.Errorf("marshal quota store: %w", err)
	}
	if err := fsatomic.WriteFile(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write quota store: %w", err)
	}
	return nil
}

// latestOf returns the newest snapshot for key in snaps, which must be sorted
// oldest first.
func latestOf(snaps []Snapshot, key string) (Snapshot, bool) {
	for i := len(snaps) - 1; i >= 0; i-- {
		if snaps[i].AccountKey == key {
			return snaps[i], true
		}
	}
	return Snapshot{}, false
}
