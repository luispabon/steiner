//go:build windows

package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRetentionFailsWhilePeerHoldsStreamWithoutShareDelete pins the documented
// limit of the POSIX-semantics replace: a handle opened without share-delete
// blocks it, so startup returns the replace error, leaves the stream untouched
// and removes the temp file.
func TestRetentionFailsWhilePeerHoldsStreamWithoutShareDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.jsonl")
	seedStream(t, path, 40*24*time.Hour, 2*24*time.Hour)

	peer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open peer handle without share-delete: %v", err)
	}
	defer func() {
		// Best-effort: the handle only models a non-cooperating peer.
		_ = peer.Close()
	}()

	_, err = New(Options{Dir: dir, Streams: Streams{Cache: true}, RetentionDays: 30})
	if err == nil || !strings.Contains(err.Error(), "replace diagnostics stream after retention") {
		t.Fatalf("New() error = %v, want the blocked replacement reported", err)
	}
	temps, err := filepath.Glob(path + ".prune-*")
	if err != nil {
		t.Fatalf("glob temp files: %v", err)
	}
	if len(temps) != 0 {
		t.Errorf("retention temp files = %v, want none after a failed replacement", temps)
	}
	if records := readRecords(t, path); len(records) != 2 {
		t.Errorf("records = %d, want the original file untouched at 2", len(records))
	}
}
