package oneshot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAcquireRunLockBlocksSecondHolder(t *testing.T) {
	dir := t.TempDir()
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}

	lock, err := acquireRunLock(dir, identity, time.Hour)
	if err != nil {
		t.Fatalf("acquireRunLock failed: %v", err)
	}
	t.Cleanup(func() {
		_ = lock.Release()
	})

	if _, err := acquireRunLock(dir, identity, time.Hour); !errors.Is(err, errLockHeld) {
		t.Fatalf("second acquire error = %v, want errLockHeld", err)
	}
}

func TestAcquireRunLockReclaimsStaleLock(t *testing.T) {
	dir := t.TempDir()
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	path := identity.LockPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}

	stale := LockRecord{
		Owner:      "stale-owner",
		AcquiredAt: time.Now().Add(-2 * time.Hour).UTC(),
		UpdatedAt:  time.Now().Add(-2 * time.Hour).UTC(),
	}
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatalf("marshal stale lock: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write stale lock: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("Chtimes stale lock: %v", err)
	}

	lock, err := acquireRunLock(dir, identity, time.Minute)
	if err != nil {
		t.Fatalf("reclaim stale lock failed: %v", err)
	}
	t.Cleanup(func() {
		_ = lock.Release()
	})

	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read reclaimed lock: %v", err)
	}
	var record LockRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("unmarshal reclaimed lock: %v", err)
	}
	if record.Owner != identity.ID {
		t.Fatalf("record.Owner = %q, want %q", record.Owner, identity.ID)
	}
}

func seedStaleLock(t *testing.T, dir string, identity RunIdentity) (LockRecord, os.FileInfo) {
	t.Helper()
	path := identity.LockPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	stale := LockRecord{
		Owner:      "stale-owner",
		AcquiredAt: time.Now().Add(-2 * time.Hour).UTC(),
		UpdatedAt:  time.Now().Add(-2 * time.Hour).UTC(),
	}
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatalf("marshal stale lock: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write stale lock: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("Chtimes stale lock: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat stale lock: %v", err)
	}
	return stale, info
}

func TestAcquireRunLockRecheckDetectsConcurrentOwnerChange(t *testing.T) {
	dir := t.TempDir()
	identity := RunIdentity{ID: "race1", Slug: "recheck-change"}
	seedStaleLock(t, dir, identity)
	path := identity.LockPath(dir)
	replacement := LockRecord{
		Owner:      "new-owner",
		AcquiredAt: time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}
	replacementData, err := json.Marshal(replacement)
	if err != nil {
		t.Fatalf("marshal replacement lock: %v", err)
	}

	origRead := readLockRecordForAcquire
	t.Cleanup(func() { readLockRecordForAcquire = origRead })
	reads := 0
	readLockRecordForAcquire = func(p string) (LockRecord, os.FileInfo, error) {
		reads++
		if reads == 2 {
			if err := os.WriteFile(p, replacementData, 0o644); err != nil {
				return LockRecord{}, nil, err
			}
		}
		return origRead(p)
	}

	lock, err := acquireRunLock(dir, identity, time.Hour)
	if lock != nil {
		_ = lock.Release()
		t.Fatalf("acquireRunLock = %+v, want nil when another owner replaced the stale lock", lock)
	}
	if !errors.Is(err, errLockHeld) {
		t.Fatalf("acquireRunLock error = %v, want errLockHeld", err)
	}
	if reads < 2 {
		t.Fatalf("readLockRecordForAcquire called %d times, want at least 2", reads)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read replacement lock: %v", err)
	}
	if string(data) != string(replacementData) {
		t.Fatalf("lock content = %q, want replacement %q", data, replacementData)
	}
}

func TestAcquireRunLockReclaimRetriesWhenWriterCreatesLockFirst(t *testing.T) {
	dir := t.TempDir()
	identity := RunIdentity{ID: "race2", Slug: "write-collision"}
	seedStaleLock(t, dir, identity)
	path := identity.LockPath(dir)
	competitor := LockRecord{
		Owner:      "competing-owner",
		AcquiredAt: time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}
	competitorData, err := json.Marshal(competitor)
	if err != nil {
		t.Fatalf("marshal competing lock: %v", err)
	}

	origOpen := openLockFile
	t.Cleanup(func() { openLockFile = origOpen })
	opens := 0
	openLockFile = func(p string) (lockWriteFile, error) {
		opens++
		// The first call is the initial exclusive create that finds the stale
		// file; the second is the reclaim write after the stale file was removed.
		if opens == 2 {
			if err := os.WriteFile(p, competitorData, 0o644); err != nil {
				return nil, err
			}
		}
		return origOpen(p)
	}

	lock, err := acquireRunLock(dir, identity, time.Hour)
	if lock != nil {
		_ = lock.Release()
		t.Fatalf("acquireRunLock = %+v, want nil when a competing writer won", lock)
	}
	if !errors.Is(err, errLockHeld) {
		t.Fatalf("acquireRunLock error = %v, want errLockHeld", err)
	}
	if opens != 2 {
		t.Fatalf("openLockFile called %d times, want 2", opens)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read competing lock: %v", err)
	}
	if string(data) != string(competitorData) {
		t.Fatalf("lock content = %q, want competing record %q", data, competitorData)
	}
}

func TestAcquireRunLockReclaimStopsAfterThreeAttempts(t *testing.T) {
	dir := t.TempDir()
	identity := RunIdentity{ID: "race3", Slug: "attempt-limit"}
	stale, staleInfo := seedStaleLock(t, dir, identity)

	origOpen, origRead := openLockFile, readLockRecordForAcquire
	t.Cleanup(func() {
		openLockFile = origOpen
		readLockRecordForAcquire = origRead
	})
	reads := 0
	readLockRecordForAcquire = func(string) (LockRecord, os.FileInfo, error) {
		reads++
		return stale, staleInfo, nil
	}
	opens := 0
	openLockFile = func(p string) (lockWriteFile, error) {
		opens++
		return nil, &os.PathError{Op: "open", Path: p, Err: os.ErrExist}
	}

	lock, err := acquireRunLock(dir, identity, time.Hour)
	if lock != nil {
		_ = lock.Release()
		t.Fatalf("acquireRunLock = %+v, want nil after exhausted attempts", lock)
	}
	if !errors.Is(err, errLockHeld) {
		t.Fatalf("acquireRunLock error = %v, want errLockHeld", err)
	}
	// The initial stale check reads once, then every reclaim attempt reads
	// before removing the lock and retrying the exclusive write.
	if reads != 4 {
		t.Fatalf("readLockRecordForAcquire called %d times, want 4 (initial stale check plus three reclaim attempts)", reads)
	}
	if opens != 2 {
		t.Fatalf("openLockFile called %d times, want initial acquire attempt plus one retry", opens)
	}
	if _, err := os.Stat(identity.LockPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("lock file still present after exhausted reclaim attempts: %v", err)
	}
}

type failingLockFile struct {
	*os.File
	writeErr error
	syncErr  error
}

func (f *failingLockFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f *failingLockFile) Sync() error {
	if f.syncErr != nil {
		return f.syncErr
	}
	return f.File.Sync()
}

func TestWriteLockExclusiveCleansUpPartialLock(t *testing.T) {
	writeErr := errors.New("injected write failure")
	syncErr := errors.New("injected sync failure")
	badTime := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		record     LockRecord
		wrap       func(*os.File) lockWriteFile
		wantCause  error
		wantDetail string
	}{
		{
			// json.Marshal rejects a time.Time year outside [0, 9999].
			name:       "marshal failure",
			record:     LockRecord{Owner: "bad-time", AcquiredAt: badTime, UpdatedAt: badTime},
			wantDetail: "marshal lock record",
		},
		{
			name:       "write failure",
			record:     LockRecord{Owner: "write", AcquiredAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
			wrap:       func(f *os.File) lockWriteFile { return &failingLockFile{File: f, writeErr: writeErr} },
			wantCause:  writeErr,
			wantDetail: "write lock record",
		},
		{
			name:       "sync failure",
			record:     LockRecord{Owner: "sync", AcquiredAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
			wrap:       func(f *os.File) lockWriteFile { return &failingLockFile{File: f, syncErr: syncErr} },
			wantCause:  syncErr,
			wantDetail: "sync lock record",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.lock")
			origOpen := openLockFile
			t.Cleanup(func() { openLockFile = origOpen })
			openLockFile = func(p string) (lockWriteFile, error) {
				f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
				if err != nil {
					return nil, err
				}
				if tt.wrap != nil {
					return tt.wrap(f), nil
				}
				return f, nil
			}

			err := writeLockExclusive(path, tt.record)
			if err == nil {
				t.Fatal("writeLockExclusive succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantDetail) {
				t.Errorf("error = %v, want detail %q", err, tt.wantDetail)
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Errorf("error = %v, want it to wrap %v", err, tt.wantCause)
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Errorf("partial lock file still present after failure: %v", statErr)
			}
		})
	}
}

func TestCleanupLockWriteKeepsCauseOverRemoveFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonempty")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("create non-empty directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "child"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed non-empty directory: %v", err)
	}
	cause := errors.New("lock write failed")
	if got := cleanupLockWrite(path, cause); !errors.Is(got, cause) {
		t.Fatalf("cleanupLockWrite = %v, want cause %v", got, cause)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("cleanupLockWrite removed the non-empty directory despite the remove failure: %v", err)
	}
}
