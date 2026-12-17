package oneshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const defaultLockStaleAfter = 15 * time.Minute

var errLockHeld = errors.New("oneshot run lock is held")

// errLockLost reports that the lock file no longer belongs to this RunLock:
// it was deleted or reclaimed by another orchestrator.
var errLockLost = errors.New("oneshot run lock was lost to another owner")

// LockRecord is the durable metadata stored in the lock file.
type LockRecord struct {
	Owner      string    `json:"owner"`
	AcquiredAt time.Time `json:"acquired_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Generation string    `json:"generation,omitempty"`
}

// RunLock manages the lifecycle of a per-run lock file.
type RunLock struct {
	path        string
	owner       string    // identity of the acquired record; empty skips ownership checks
	acquiredAt  time.Time // distinguishes successive acquisitions by the same run ID
	mu          sync.Mutex
	releaseFunc func() error
}

// AcquireRunLock atomically acquires the lock or reclaims a stale one.
func AcquireRunLock(projectRoot string, identity RunIdentity) (*RunLock, error) {
	return acquireRunLock(projectRoot, identity, defaultLockStaleAfter)
}

func acquireRunLock(projectRoot string, identity RunIdentity, staleAfter time.Duration) (*RunLock, error) {
	path := identity.LockPath(projectRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}

	record := newLockRecord(identity.ID)
	if err := writeLockExclusive(path, record); err == nil {
		return &RunLock{path: path, owner: record.Owner, acquiredAt: record.AcquiredAt}, nil
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}

	existing, meta, err := readLockRecordForAcquire(path)
	if err != nil {
		return nil, err
	}
	if !isLockStale(existing, meta, staleAfter) {
		return nil, errLockHeld
	}

	for attempts := 0; attempts < 3; attempts++ {
		current, currentMeta, err := readLockRecordForAcquire(path)
		if err != nil {
			return nil, err
		}
		if current.Owner != existing.Owner || !current.UpdatedAt.Equal(existing.UpdatedAt) || !currentMeta.ModTime().Equal(meta.ModTime()) {
			return nil, errLockHeld
		}
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("remove stale lock: %w", err)
		}
		if err := writeLockExclusive(path, record); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return nil, err
		}
		return &RunLock{path: path, owner: record.Owner, acquiredAt: record.AcquiredAt}, nil
	}

	return nil, errLockHeld
}

// Heartbeat updates the lock file mtime to prevent staleness detection. It
// returns an error when the mtime cannot be updated: a run whose lock has been
// deleted or is otherwise unwritable may be reclaimed as stale by another run,
// so the owning run must stop through its normal error path instead of
// continuing to hold a lock it can no longer keep fresh.
func (l *RunLock) Heartbeat() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.verifyOwnerLocked(); err != nil {
		return fmt.Errorf("heartbeat run lock: %w", err)
	}
	if err := os.Chtimes(l.path, time.Now(), time.Now()); err != nil {
		return fmt.Errorf("heartbeat run lock: %w", err)
	}
	return nil
}

// Release removes the lock file if it is still present and still ours. A lock
// that was reclaimed by another owner is left untouched.
func (l *RunLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.releaseFunc != nil {
		return l.releaseFunc()
	}
	if err := l.verifyOwnerLocked(); err != nil {
		if errors.Is(err, errLockLost) {
			return nil
		}
		return fmt.Errorf("release run lock: %w", err)
	}
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove lock: %w", err)
	}
	return nil
}

// verifyOwnerLocked returns errLockLost when the lock file is missing or
// carries a different acquisition than this RunLock's. Callers hold l.mu.
func (l *RunLock) verifyOwnerLocked() error {
	if l.owner == "" {
		return nil
	}
	record, _, err := readLockRecord(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errLockLost
		}
		return err
	}
	if record.Owner != l.owner || !record.AcquiredAt.Equal(l.acquiredAt) {
		return errLockLost
	}
	return nil
}

func newLockRecord(owner string) LockRecord {
	now := time.Now().UTC()
	return LockRecord{
		Owner:      owner,
		AcquiredAt: now,
		UpdatedAt:  now,
	}
}

// lockWriteFile is the subset of *os.File writeLockExclusive needs. Tests wrap
// a real file to fail Write or Sync at a chosen step.
type lockWriteFile interface {
	Write(p []byte) (int, error)
	Sync() error
	Close() error
}

// openLockFile creates the lock file exclusively. It is a package variable so
// tests can inject handle failures and a competing creator, which a temporary
// directory cannot produce deterministically.
var openLockFile = func(path string) (lockWriteFile, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
}

// readLockRecordForAcquire reads a lock record during stale reclamation. It is
// a package variable so tests can change the lock between the initial stale
// check and the recheck that precedes removal.
var readLockRecordForAcquire = readLockRecord

// writeLockExclusive creates path exclusively and writes record. The lock file
// itself is the exclusion record, so filelock (a stable advisory lock file that
// is never deleted) and fsatomic (a temp-file rename that would overwrite an
// existing lock) do not fit this acquire path.
func writeLockExclusive(path string, record LockRecord) error {
	f, err := openLockFile(path)
	if err != nil {
		return err
	}

	data, err := json.Marshal(record)
	if err != nil {
		_ = f.Close()
		return cleanupLockWrite(path, fmt.Errorf("marshal lock record: %w", err))
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return cleanupLockWrite(path, fmt.Errorf("write lock record: %w", err))
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return cleanupLockWrite(path, fmt.Errorf("sync lock record: %w", err))
	}
	if err := f.Close(); err != nil {
		return cleanupLockWrite(path, fmt.Errorf("close lock record: %w", err))
	}
	if err := os.Chtimes(path, record.UpdatedAt, record.UpdatedAt); err != nil {
		return cleanupLockWrite(path, fmt.Errorf("stamp lock record: %w", err))
	}
	return nil
}

// cleanupLockWrite removes a partially written lock file after a failed write.
// It returns cause so a cleanup failure cannot mask why the lock was not
// written.
func cleanupLockWrite(path string, cause error) error {
	// Best-effort cleanup: the lock write failure has precedence.
	_ = os.Remove(path)
	return cause
}

func readLockRecord(path string) (LockRecord, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return LockRecord{}, nil, fmt.Errorf("stat lock: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return LockRecord{}, nil, fmt.Errorf("read lock: %w", err)
	}
	var record LockRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return LockRecord{}, nil, fmt.Errorf("parse lock record: %w", err)
	}
	return record, info, nil
}

func isLockStale(record LockRecord, info os.FileInfo, staleAfter time.Duration) bool {
	if staleAfter <= 0 {
		return false
	}
	if record.UpdatedAt.IsZero() {
		return true
	}
	return time.Since(info.ModTime()) > staleAfter
}
