package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/logrotate"
	"github.com/luispabon/steiner/internal/output"
)

// TestRuntimeSlogWriterRotatesOversizedLog pins rotate-on-open for the process
// slog file: an existing *.slog at the rotation cap becomes *.slog.1 and the
// writer starts a fresh file.
func TestRuntimeSlogWriterRotatesOversizedLog(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "session.log")
	path := output.SlogPath(logFile)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed slog file: %v", err)
	}
	if err := os.Truncate(path, logrotate.DefaultMaxBytes); err != nil {
		t.Fatalf("grow slog file: %v", err)
	}

	w, closer, err := runtimeSlogWriter(logFile)
	if err != nil {
		t.Fatalf("runtimeSlogWriter() error = %v", err)
	}
	if closer == nil {
		t.Fatal("runtimeSlogWriter() returned no closer")
	}
	defer func() {
		if closeErr := closer(); closeErr != nil {
			t.Errorf("close slog writer: %v", closeErr)
		}
	}()
	if w == nil {
		t.Fatal("runtimeSlogWriter() returned a nil writer")
	}

	rotated, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("stat rotated slog file: %v", err)
	}
	if rotated.Size() != logrotate.DefaultMaxBytes {
		t.Errorf("rotated slog size = %d, want %d", rotated.Size(), logrotate.DefaultMaxBytes)
	}
	fresh, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat fresh slog file: %v", err)
	}
	if fresh.Size() != 0 {
		t.Errorf("fresh slog size = %d, want 0", fresh.Size())
	}
}
