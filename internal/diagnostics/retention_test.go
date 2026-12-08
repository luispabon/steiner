package diagnostics

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// seedStream writes raw JSONL lines so retention can be exercised against real
// on-disk timestamps without injecting a clock into the writer.
func seedStream(t *testing.T, path string, ages ...time.Duration) {
	t.Helper()
	var data []byte
	for i, age := range ages {
		rec := Record{
			Timestamp: time.Now().UTC().Add(-age),
			Kind:      KindCache,
			Seq:       int64(i + 1),
			AgentID:   ageLabel(age),
		}
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal seed record: %v", err)
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
}

func ageLabel(age time.Duration) string {
	return age.Truncate(time.Hour).String()
}

func TestRetentionDropsStaleRecordsOnOpen(t *testing.T) {
	tests := []struct {
		name          string
		retentionDays int
		ages          []time.Duration
		wantLabels    []string
	}{
		{
			name:          "drops only records past the cutoff",
			retentionDays: 30,
			ages:          []time.Duration{90 * 24 * time.Hour, 40 * 24 * time.Hour, 2 * 24 * time.Hour},
			wantLabels:    []string{ageLabel(2 * 24 * time.Hour)},
		},
		{
			name:          "keeps everything inside the window",
			retentionDays: 30,
			ages:          []time.Duration{5 * 24 * time.Hour, time.Hour},
			wantLabels:    []string{ageLabel(5 * 24 * time.Hour), ageLabel(time.Hour)},
		},
		{
			name:          "zero retention disables pruning",
			retentionDays: 0,
			ages:          []time.Duration{400 * 24 * time.Hour},
			wantLabels:    []string{ageLabel(400 * 24 * time.Hour)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "cache.jsonl")
			seedStream(t, path, tt.ages...)

			w, err := New(Options{Dir: dir, Streams: Streams{Cache: true}, RetentionDays: tt.retentionDays})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}

			records := readRecords(t, path)
			if len(records) != len(tt.wantLabels) {
				t.Fatalf("records = %d, want %d", len(records), len(tt.wantLabels))
			}
			for i, want := range tt.wantLabels {
				if records[i].AgentID != want {
					t.Errorf("record %d = %q, want %q", i, records[i].AgentID, want)
				}
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat: %v", err)
			}
			// Windows synthesizes mode bits; privacy comes from the file's ACLs.
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Errorf("mode after retention = %o, want 600", info.Mode().Perm())
			}
		})
	}
}

func TestRetentionPrunesAllGenerations(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "cache.jsonl")
	seedStream(t, base, 2*24*time.Hour)
	seedStream(t, base+".1", 40*24*time.Hour, 2*24*time.Hour)
	seedStream(t, base+".2", 90*24*time.Hour, 2*24*time.Hour)
	seedStream(t, base+".3", 2*24*time.Hour)

	w, err := New(Options{Dir: dir, Streams: Streams{Cache: true}, RetentionDays: 30})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	for _, path := range []string{base, base + ".1", base + ".2", base + ".3"} {
		records := readRecords(t, path)
		if len(records) != 1 || records[0].AgentID != ageLabel(2*24*time.Hour) {
			t.Errorf("%s records = %+v, want one fresh record", path, records)
		}
	}
	// Retention rewrites the stream through a temp file and rename, so the lock
	// file beside it has to survive for the next process to lock.
	if _, err := os.Stat(streamLockPath(dir, KindCache)); err != nil {
		t.Errorf("stream lock stat error = %v, want the lock file kept across retention", err)
	}
}

// TestRetentionReplacesStreamHeldByPeer covers the cross-process case: a peer
// holds the active stream open between records while another process prunes it.
// On Windows this needs a share-delete handle and a POSIX-semantics replace; a
// plain handle and os.Rename fail with access denied and New returns the error.
func TestRetentionReplacesStreamHeldByPeer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.jsonl")
	seedStream(t, path, 40*24*time.Hour, 2*24*time.Hour)

	peer, err := openStreamFile(path)
	if err != nil {
		t.Fatalf("open peer stream handle: %v", err)
	}
	defer func() {
		// Best-effort: the handle only models a peer writer between records.
		_ = peer.Close()
	}()
	held, err := peer.Stat()
	if err != nil {
		t.Fatalf("stat peer handle: %v", err)
	}

	w, err := New(Options{Dir: dir, Streams: Streams{Cache: true}, RetentionDays: 30})
	if err != nil {
		t.Fatalf("New() with a peer holding the stream open: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	records := readRecords(t, path)
	if len(records) != 1 || records[0].AgentID != ageLabel(2*24*time.Hour) {
		t.Fatalf("records = %+v, want only the fresh record", records)
	}
	active, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat active stream: %v", err)
	}
	if os.SameFile(held, active) {
		t.Error("peer handle still names the active stream, want the replacement visible")
	}
}

// TestRetentionRemovesTempFileWhenReplaceFails covers the error path: a failed
// replacement returns the error, leaves the original file untouched and removes
// the retained copy's temp file.
func TestRetentionRemovesTempFileWhenReplaceFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.jsonl")
	seedStream(t, path, 40*24*time.Hour, 2*24*time.Hour)

	orig := replaceStream
	t.Cleanup(func() { replaceStream = orig })
	replaceStream = func(string, string) error { return errors.New("boom") }

	_, err := New(Options{Dir: dir, Streams: Streams{Cache: true}, RetentionDays: 30})
	if err == nil || !strings.Contains(err.Error(), "replace diagnostics stream after retention: boom") {
		t.Fatalf("New() error = %v, want the failed replacement", err)
	}
	temps, err := filepath.Glob(path + ".prune-*")
	if err != nil {
		t.Fatalf("glob temp files: %v", err)
	}
	if len(temps) != 0 {
		t.Errorf("retention temp files = %v, want none after a failed replacement", temps)
	}
	records := readRecords(t, path)
	if len(records) != 2 {
		t.Errorf("records = %d, want the original file untouched at 2", len(records))
	}
}

func TestRetentionSurvivesUndatableLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.jsonl")
	if err := os.WriteFile(path, []byte("not json\n"), 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	w, err := New(Options{Dir: dir, Streams: Streams{Cache: true}, RetentionDays: 30})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	w.Write(Record{Kind: KindCache, AgentID: "fresh"})
	if err := w.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	records := readRecords(t, path)
	if len(records) != 1 || records[0].AgentID != "fresh" {
		t.Fatalf("records = %+v, want only the freshly written record", records)
	}
}
