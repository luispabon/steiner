//go:build windows

package usagestats

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// TestWindowsFileLockerLocksSiblingPath proves the locker takes its byte-range
// lock on dataPath+".lock" rather than on the data file, and that a separate
// locker (standing in for another process) blocks on that sibling until the
// first releases it.
func TestWindowsFileLockerLocksSiblingPath(t *testing.T) {
	dir := t.TempDir()
	dataPath := filepath.Join(dir, "cache-stats.json")

	locker := newFileLocker()
	if err := locker.lock(0, dataPath); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if _, err := os.Stat(dataPath + ".lock"); err != nil {
		t.Fatalf("lock file stat: %v", err)
	}
	if _, err := os.Stat(dataPath); !os.IsNotExist(err) {
		t.Fatalf("locker touched the data file: %v", err)
	}

	second := newFileLocker()
	acquired := make(chan error, 1)
	go func() { acquired <- second.lock(0, dataPath) }()
	select {
	case err := <-acquired:
		t.Fatalf("second locker acquired the held lock: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	if err := locker.unlock(0, dataPath); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("second lock after handoff: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second locker never acquired the lock after handoff")
	}
	if err := second.unlock(0, dataPath); err != nil {
		t.Fatalf("second unlock: %v", err)
	}

	// The lock file is a stable sibling: it outlives every lock.
	if _, err := os.Stat(dataPath + ".lock"); err != nil {
		t.Fatalf("lock file removed after unlock: %v", err)
	}
	// A released locker owns nothing, so it locks the same path again.
	if err := locker.lock(0, dataPath); err != nil {
		t.Fatalf("relock: %v", err)
	}
	if err := locker.unlock(0, dataPath); err != nil {
		t.Fatalf("unlock after relock: %v", err)
	}
	if err := locker.unlock(0, dataPath); err == nil {
		t.Fatal("unlock without a held lock succeeded")
	}
}

// TestWindowsFileLockerSerializesHoldersInProcess proves concurrent locks from
// one locker queue instead of failing or waiting on themselves: store writes on
// a single store share one locker.
func TestWindowsFileLockerSerializesHoldersInProcess(t *testing.T) {
	dataPath := filepath.Join(t.TempDir(), "cache-stats.json")
	locker := newFileLocker()

	if err := locker.lock(0, dataPath); err != nil {
		t.Fatalf("first lock: %v", err)
	}
	acquired := make(chan error, 1)
	go func() { acquired <- locker.lock(0, dataPath) }()
	select {
	case err := <-acquired:
		t.Fatalf("second lock returned while the first was held: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	if err := locker.unlock(0, dataPath); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("second lock after unlock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second lock never acquired after unlock")
	}
	if err := locker.unlock(0, dataPath); err != nil {
		t.Fatalf("second unlock: %v", err)
	}
}

// TestWindowsStoreWriteWaitsForHeldSiblingLock proves writeBatch blocks on the
// sibling lock another holder owns, then persists once it is released.
func TestWindowsStoreWriteWaitsForHeldSiblingLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache-stats.json")
	oldPath := storePath
	t.Cleanup(func() { storePath = oldPath })
	storePath = func() string { return path }

	held, err := filelock.Acquire(context.Background(), path+".lock")
	if err != nil {
		t.Fatalf("acquire sibling lock: %v", err)
	}
	if held.Unsupported() {
		t.Fatalf("sibling lock unsupported: %s", held.Warning())
	}

	s := newStore(fixedClock(baseTime))
	done := make(chan error, 1)
	go func() {
		done <- s.writeBatch(map[bucketKey]*bucket{usageKey("a"): {Requests: 1, InputTokens: 10}})
	}()
	select {
	case err := <-done:
		t.Fatalf("write returned while the sibling lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("store written while the sibling lock was held: %v", err)
	}

	if err := held.Release(); err != nil {
		t.Fatalf("release sibling lock: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write after handoff: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("write never completed after the handoff")
	}

	if b := newStore(fixedClock(baseTime)).load()[usageKey("a")]; b == nil || b.Requests != 1 {
		t.Fatalf("persisted bucket = %+v, want 1 request", b)
	}
}
