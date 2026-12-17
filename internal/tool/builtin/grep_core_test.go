package builtin

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestGrepVisitEntryAccounting pins the counter and result updates
// grepVisitEntry applies to one walk entry, and the skip outcome for each entry
// kind.
func TestGrepVisitEntryAccounting(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("match.txt", "needle one\nneedle two\n")
	write("plain.txt", "nothing here\n")
	write("bin.dat", "needle\x00binary\n")
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read root: %v", err)
	}
	entry := func(name string) fs.DirEntry {
		t.Helper()
		for _, e := range entries {
			if e.Name() == name {
				return e
			}
		}
		t.Fatalf("entry %q not found under %s", name, root)
		return nil
	}
	newState := func() *grepWalkState {
		return &grepWalkState{root: root, lexicalRoot: root, re: regexp.MustCompile("needle")}
	}
	ctx := context.Background()

	t.Run("matching file accumulates results and rows", func(t *testing.T) {
		s := newState()
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "match.txt"), entry("match.txt"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats.filesSearched != 1 {
			t.Errorf("filesSearched = %d, want 1", s.stats.filesSearched)
		}
		if len(s.results) != 1 || s.results[0].file != "match.txt" || s.results[0].matchCount != 2 {
			t.Fatalf("results = %+v, want one match.txt with 2 matches", s.results)
		}
		if s.matchedRows != 2 {
			t.Errorf("matchedRows = %d, want 2", s.matchedRows)
		}
	})

	t.Run("non-matching file counts as searched without a result", func(t *testing.T) {
		s := newState()
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "plain.txt"), entry("plain.txt"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats.filesSearched != 1 || len(s.results) != 0 || s.matchedRows != 0 {
			t.Errorf("filesSearched = %d results = %d matchedRows = %d, want 1/0/0", s.stats.filesSearched, len(s.results), s.matchedRows)
		}
	})

	t.Run("binary file is skipped and counted", func(t *testing.T) {
		s := newState()
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "bin.dat"), entry("bin.dat"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats.skippedBinary != 1 || s.stats.filesSearched != 0 || len(s.results) != 0 {
			t.Errorf("skippedBinary = %d filesSearched = %d results = %d, want 1/0/0", s.stats.skippedBinary, s.stats.filesSearched, len(s.results))
		}
	})

	t.Run("directory entry is skipped without counting", func(t *testing.T) {
		s := newState()
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "sub"), entry("sub"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats != (grepSearchStats{}) || len(s.results) != 0 {
			t.Errorf("stats = %+v results = %d, want zero", s.stats, len(s.results))
		}
	})

	t.Run("descendant walk errors are skipped and counted", func(t *testing.T) {
		cases := []struct {
			name      string
			path      string
			entry     fs.DirEntry
			walkErr   error
			wantErr   error
			wantStats grepSearchStats
		}{
			{
				name:      "unreadable directory",
				path:      filepath.Join(root, "sub"),
				entry:     entry("sub"),
				walkErr:   fs.ErrPermission,
				wantErr:   filepath.SkipDir,
				wantStats: grepSearchStats{skippedDirectories: 1},
			},
			{
				name:      "missing file",
				path:      filepath.Join(root, "missing.txt"),
				walkErr:   fs.ErrNotExist,
				wantErr:   nil,
				wantStats: grepSearchStats{skippedUnreadable: 1},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s := newState()
				err := grepVisitEntry(ctx, s, tc.path, tc.entry, tc.walkErr)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if s.stats != tc.wantStats {
					t.Errorf("stats = %+v, want %+v", s.stats, tc.wantStats)
				}
			})
		}
	})

	t.Run("root walk error propagates without counting", func(t *testing.T) {
		s := newState()
		err := grepVisitEntry(ctx, s, root, entry("sub"), fs.ErrPermission)
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("err = %v, want %v", err, fs.ErrPermission)
		}
		if s.stats != (grepSearchStats{}) {
			t.Errorf("stats = %+v, want zero", s.stats)
		}
	})
}
