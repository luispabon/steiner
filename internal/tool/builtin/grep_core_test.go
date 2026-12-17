package builtin

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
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
	entry := func(t *testing.T, name string) fs.DirEntry {
		t.Helper()
		for _, e := range entries {
			if e.Name() == name {
				return e
			}
		}
		t.Fatalf("entry %q not found under %s", name, root)
		return nil
	}
	newState := func(policy *tool.PathPolicy) *grepWalkState {
		return &grepWalkState{root: root, lexicalRoot: root, re: regexp.MustCompile("needle"), policy: policy}
	}
	ctx := context.Background()

	t.Run("matching file accumulates results and rows", func(t *testing.T) {
		s := newState(nil)
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "match.txt"), entry(t, "match.txt"), nil); err != nil {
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
		s := newState(nil)
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "plain.txt"), entry(t, "plain.txt"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats.filesSearched != 1 || len(s.results) != 0 || s.matchedRows != 0 {
			t.Errorf("filesSearched = %d results = %d matchedRows = %d, want 1/0/0", s.stats.filesSearched, len(s.results), s.matchedRows)
		}
	})

	t.Run("binary file is skipped and counted", func(t *testing.T) {
		s := newState(nil)
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "bin.dat"), entry(t, "bin.dat"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats.skippedBinary != 1 || s.stats.filesSearched != 0 || len(s.results) != 0 {
			t.Errorf("skippedBinary = %d filesSearched = %d results = %d, want 1/0/0", s.stats.skippedBinary, s.stats.filesSearched, len(s.results))
		}
	})

	t.Run("directory entry is skipped without counting", func(t *testing.T) {
		s := newState(nil)
		if err := grepVisitEntry(ctx, s, filepath.Join(root, "sub"), entry(t, "sub"), nil); err != nil {
			t.Fatalf("grepVisitEntry: %v", err)
		}
		if s.stats != (grepSearchStats{}) || len(s.results) != 0 {
			t.Errorf("stats = %+v results = %d, want zero", s.stats, len(s.results))
		}
	})

	// filepath.WalkDir reports a descendant error only for a directory ReadDir
	// call, with the directory's entry. A non-directory descendant error cannot
	// come from the walker, so that fixture is synthetic and pins the defensive
	// unreadable accounting branch.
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
				name:      "unreadable descendant directory is skipped and counted",
				path:      filepath.Join(root, "sub"),
				entry:     entry(t, "sub"),
				walkErr:   fs.ErrPermission,
				wantErr:   filepath.SkipDir,
				wantStats: grepSearchStats{skippedDirectories: 1},
			},
			{
				name:      "synthetic non-directory descendant error is counted as unreadable",
				path:      filepath.Join(root, "missing.txt"),
				walkErr:   fs.ErrNotExist,
				wantErr:   nil,
				wantStats: grepSearchStats{skippedUnreadable: 1},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s := newState(nil)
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
		s := newState(nil)
		// filepath.WalkDir reports a root lstat failure with the entry nil.
		err := grepVisitEntry(ctx, s, root, nil, fs.ErrPermission)
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("err = %v, want %v", err, fs.ErrPermission)
		}
		if s.stats != (grepSearchStats{}) {
			t.Errorf("stats = %+v, want zero", s.stats)
		}
	})

	t.Run("canceled context returns its error before scanning", func(t *testing.T) {
		s := newState(nil)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		err := grepVisitEntry(canceled, s, filepath.Join(root, "match.txt"), entry(t, "match.txt"), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context canceled", err)
		}
		if s.stats != (grepSearchStats{}) || len(s.results) != 0 {
			t.Errorf("stats = %+v results = %d, want zero", s.stats, len(s.results))
		}
	})

	t.Run("policy-denied entries are skipped without counting", func(t *testing.T) {
		policy := tool.NewPathPolicy(root, config.PathsConfig{BlockedPaths: []string{"sub", "plain.txt"}})
		s := newState(&policy)
		err := grepVisitEntry(ctx, s, filepath.Join(root, "sub"), entry(t, "sub"), nil)
		if !errors.Is(err, filepath.SkipDir) {
			t.Fatalf("denied directory err = %v, want %v", err, filepath.SkipDir)
		}
		err = grepVisitEntry(ctx, s, filepath.Join(root, "plain.txt"), entry(t, "plain.txt"), nil)
		if err != nil {
			t.Fatalf("denied file err = %v, want nil", err)
		}
		if s.stats != (grepSearchStats{}) || len(s.results) != 0 || s.matchedRows != 0 {
			t.Errorf("stats = %+v results = %d matchedRows = %d, want zero", s.stats, len(s.results), s.matchedRows)
		}
	})
}

// TestGrepWalkDirSymlinkEntries pins how a walk handles a symlink entry: an
// eligible file link is read through its target while the result keeps the link
// name, and a dangling link is skipped without being counted.
func TestGrepWalkDirSymlinkEntries(t *testing.T) {
	root := t.TempDir()
	mustWriteTree(t, root, "real.txt", "needle\n")
	mustWriteTree(t, root, "plain.txt", "nothing\n")
	mustSymlink(t, "real.txt", filepath.Join(root, "link.txt"))
	mustSymlink(t, "missing.txt", filepath.Join(root, "dangling.txt"))

	results, stats, err := grepWalkDir(context.Background(), &grepWalkState{
		root:        root,
		lexicalRoot: root,
		re:          regexp.MustCompile("needle"),
	})
	if err != nil {
		t.Fatalf("grepWalkDir: %v", err)
	}
	assertSameStringSet(t, "grep files", grepResultFiles(results), []string{"link.txt", "real.txt"})
	if stats.filesSearched != 3 {
		t.Errorf("filesSearched = %d, want 3 for the plain, linked and real files", stats.filesSearched)
	}
	if stats.skippedBinary != 0 || stats.skippedUnreadable != 0 || stats.skippedDirectories != 0 {
		t.Errorf("stats = %+v, want no skips counted", stats)
	}
}
