package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/tool"
)

// runMutateCapture runs a mutate call with an explicit diagnostics capture
// level in the handler context, so tests can drive the Stage C/D feature paths
// directly.
func runMutateCapture(t *testing.T, root string, capture tool.DiagnosticsCapture, observed func(string) bool, input map[string]any) *MutateResult {
	t.Helper()
	policy := tool.NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	env := Env{WorkDir: root, PathPolicy: &policy, FileObserved: observed}
	toolDef := NewMutateTool(env)
	ctx := tool.WithDiagnosticsCapture(context.Background(), capture)
	result, err := toolDef.Handler(ctx, input)
	if err != nil {
		t.Fatalf("mutate Handler() error = %v", err)
	}
	got, ok := result.(*MutateResult)
	if !ok {
		t.Fatalf("mutate Handler() result = %T, want *MutateResult", result)
	}
	return got
}

func TestComputeMatchFailure_Features(t *testing.T) {
	cases := []struct {
		name  string
		in    matchFeatureInput
		check func(t *testing.T, f tool.MatchFailure)
	}{
		{
			name: "uniform indent shift",
			in:   matchFeatureInput{old: "\t\tfoo\n\t\tbar\n", content: []byte("\tfoo\n\tbar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.WhitespaceKind != "indent_uniform" {
					t.Errorf("ws_kind = %q, want indent_uniform", f.WhitespaceKind)
				}
				if f.IndentDeltaMax != 1 {
					t.Errorf("indent_delta_max = %d, want 1", f.IndentDeltaMax)
				}
				if f.OldLines != 2 || f.NonBlankLines != 2 || f.FileLines != 2 {
					t.Errorf("lines = old %d nonblank %d file %d, want 2/2/2", f.OldLines, f.NonBlankLines, f.FileLines)
				}
				if f.MatchCount != 0 {
					t.Errorf("match_count = %d, want 0", f.MatchCount)
				}
			},
		},
		{
			name: "nonuniform indent shift",
			in:   matchFeatureInput{old: "\t\tfoo\n\tbar\n", content: []byte("\tfoo\n\t\t\tbar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.WhitespaceKind != "indent_nonuniform" {
					t.Errorf("ws_kind = %q, want indent_nonuniform", f.WhitespaceKind)
				}
				if f.IndentDeltaMax != 2 {
					t.Errorf("indent_delta_max = %d, want 2", f.IndentDeltaMax)
				}
			},
		},
		{
			name: "tabs vs spaces",
			in:   matchFeatureInput{old: "\tfoo\n\tbar\n", content: []byte("    foo\n    bar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if !f.TabsVsSpaces {
					t.Error("tabs_vs_spaces = false, want true")
				}
				if f.WhitespaceKind != "indent_uniform" {
					t.Errorf("ws_kind = %q, want indent_uniform", f.WhitespaceKind)
				}
				if f.IndentDeltaMax != 3 {
					t.Errorf("indent_delta_max = %d, want 3", f.IndentDeltaMax)
				}
			},
		},
		{
			name: "trailing whitespace only",
			in:   matchFeatureInput{old: "foo\n", content: []byte("foo   \n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.WhitespaceKind != "trailing" {
					t.Errorf("ws_kind = %q, want trailing", f.WhitespaceKind)
				}
				if f.ExactPrefixLines != -1 {
					t.Errorf("exact_prefix_lines = %d, want -1", f.ExactPrefixLines)
				}
				if f.TrimPrefixLines != 1 {
					t.Errorf("trim_prefix_lines = %d, want 1", f.TrimPrefixLines)
				}
			},
		},
		{
			name: "blank line count",
			in:   matchFeatureInput{old: "a\n\nb\n", content: []byte("a b\n\n\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.WhitespaceKind != "blank_lines" {
					t.Errorf("ws_kind = %q, want blank_lines", f.WhitespaceKind)
				}
				if f.LinesFound != 0 {
					t.Errorf("lines_found = %d, want 0", f.LinesFound)
				}
			},
		},
		{
			name: "crlf file with lf old_string",
			in:   matchFeatureInput{old: "foo\nbar\n", content: []byte("foo\r\nbar\r\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				// The LF fallback matches, so the count is tiered and the CRLF
				// signal reports the normalised comparison rather than a raw miss.
				if f.MatchCount != 1 {
					t.Errorf("match_count = %d, want 1 from the LF fallback", f.MatchCount)
				}
				if !f.CRLFMismatch {
					t.Error("crlf_mismatch = false, want true")
				}
				if f.WhitespaceKind != "exact" {
					t.Errorf("ws_kind = %q, want exact for a kept LF-tier match", f.WhitespaceKind)
				}
			},
		},
		{
			name: "crlf file with an exact crlf old_string",
			in:   matchFeatureInput{old: "foo\r\nbar\r\n", content: []byte("foo\r\nbar\r\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.MatchCount != 1 {
					t.Errorf("match_count = %d, want 1", f.MatchCount)
				}
				if f.CRLFMismatch {
					t.Error("crlf_mismatch = true, want false when the exact tier kept a match")
				}
			},
		},
		{
			name: "crlf file with a single-line old_string",
			in:   matchFeatureInput{old: "zzz", content: []byte("alpha\r\nbeta\r\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				// Line endings cannot explain a single-line miss, so neither the
				// fallback nor the CRLF signal applies.
				if f.CRLFMismatch {
					t.Error("crlf_mismatch = true, want false for a single-line old_string")
				}
				if f.MatchCount != 0 {
					t.Errorf("match_count = %d, want 0", f.MatchCount)
				}
			},
		},
		{
			name: "lf file with a crlf old_string",
			in:   matchFeatureInput{old: "foo\r\nbar\n", content: []byte("foo\nbar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.MatchCount != 1 {
					t.Errorf("match_count = %d, want 1 from the LF fallback", f.MatchCount)
				}
				if f.CRLFMismatch {
					t.Error("crlf_mismatch = true, want false when the file has no CRLF")
				}
			},
		},
		{
			name: "mixed file with a crlf old_string",
			in:   matchFeatureInput{old: "a\r\nq\n", content: []byte("a\r\nb\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.MatchCount != 0 {
					t.Errorf("match_count = %d, want 0", f.MatchCount)
				}
				if !f.CRLFMismatch {
					t.Error("crlf_mismatch = false, want true after the normalised comparison missed")
				}
			},
		},
		{
			name: "double escaped newline",
			in:   matchFeatureInput{old: `foo\nbar`, content: []byte("foo\nbar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if !f.UnescapeMatches {
					t.Error("unescape_matches = false, want true")
				}
				if f.WhitespaceKind != "none" {
					t.Errorf("ws_kind = %q, want none", f.WhitespaceKind)
				}
			},
		},
		{
			name: "escaped newline matches a CRLF file",
			in:   matchFeatureInput{old: `a\nb`, content: []byte("a\r\nb\r\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if !f.UnescapeMatches {
					t.Error("unescape_matches = false, want true through the LF fallback")
				}
			},
		},
		{
			name: "grep prefixed lines",
			in:   matchFeatureInput{old: "12: foo\n13: bar\n", content: []byte("unrelated\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if !f.LinePrefix {
					t.Error("line_prefix = false, want true")
				}
				if f.LinesFound != 0 {
					t.Errorf("lines_found = %d, want 0", f.LinesFound)
				}
			},
		},
		{
			name: "lines present but reordered",
			in:   matchFeatureInput{old: "foo\nbar\nbaz\n", content: []byte("bar\nfoo\nbaz\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.LinesFound != 3 || f.NonBlankLines != 3 {
					t.Errorf("lines_found = %d nonblank = %d, want 3/3", f.LinesFound, f.NonBlankLines)
				}
				if f.LongestRun != 1 {
					t.Errorf("longest_run = %d, want 1 (no two old lines are adjacent in the file)", f.LongestRun)
				}
				if f.ExactPrefixLines != 1 {
					t.Errorf("exact_prefix_lines = %d, want 1", f.ExactPrefixLines)
				}
			},
		},
		{
			name: "fabricated text",
			in:   matchFeatureInput{old: "totally different\n", content: []byte("hello world\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.LinesFound != 0 || f.LongestRun != 0 {
					t.Errorf("lines_found = %d longest_run = %d, want 0/0", f.LinesFound, f.LongestRun)
				}
				if f.ExactPrefixLines != -1 || f.TrimPrefixLines != -1 {
					t.Errorf("prefix = %d/%d, want -1/-1", f.ExactPrefixLines, f.TrimPrefixLines)
				}
				if f.LocusLine != 0 {
					t.Errorf("locus_line = %d, want 0", f.LocusLine)
				}
				if f.WhitespaceKind != "none" {
					t.Errorf("ws_kind = %q, want none", f.WhitespaceKind)
				}
			},
		},
		{
			name: "partial recall",
			in:   matchFeatureInput{old: "alpha\nGAMMA\n", content: []byte("alpha\nbeta\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.LinesFound != 1 {
					t.Errorf("lines_found = %d, want 1", f.LinesFound)
				}
				if f.LongestRun != 1 {
					t.Errorf("longest_run = %d, want 1", f.LongestRun)
				}
				if f.ExactPrefixLines != 1 {
					t.Errorf("exact_prefix_lines = %d, want 1", f.ExactPrefixLines)
				}
			},
		},
		{
			name: "exact prefix equals old lines (trailing newline mismatch)",
			in:   matchFeatureInput{old: "foo\nbar\n", content: []byte("foo\nbar")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.ExactPrefixLines != 2 || f.OldLines != 2 {
					t.Errorf("exact_prefix_lines = %d old_lines = %d, want 2/2", f.ExactPrefixLines, f.OldLines)
				}
				if f.MatchCount != 0 {
					t.Errorf("match_count = %d, want 0", f.MatchCount)
				}
			},
		},
		{
			name: "exact match outranks indent classification",
			// The old_string occurs verbatim at line 3, while the first window that
			// matches after whitespace normalization (line 1) is indented. Without
			// the exact override this row reports indent_uniform with delta 1.
			in: matchFeatureInput{old: "foo\nbar\n", content: []byte("\tfoo\n\tbar\nfoo\nbar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.MatchCount != 1 {
					t.Errorf("match_count = %d, want 1", f.MatchCount)
				}
				if f.WhitespaceKind != "exact" {
					t.Errorf("ws_kind = %q, want exact", f.WhitespaceKind)
				}
				if f.IndentDeltaMax != 0 {
					t.Errorf("indent_delta_max = %d, want 0 when ws_kind is exact", f.IndentDeltaMax)
				}
			},
		},
		{
			name: "exact match outranks trailing classification",
			// The old_string is present verbatim (missing only its trailing
			// newline in the attempt), so the unclassified whitespace kind must not
			// surface as trailing.
			in: matchFeatureInput{old: "foo\nbar", content: []byte("foo\nbar\n")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.MatchCount != 1 {
					t.Errorf("match_count = %d, want 1", f.MatchCount)
				}
				if f.WhitespaceKind != "exact" {
					t.Errorf("ws_kind = %q, want exact", f.WhitespaceKind)
				}
			},
		},
		{
			name: "empty old_string has no match count",
			in:   matchFeatureInput{old: "", content: []byte("abc")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.MatchCount != 0 {
					t.Errorf("match_count = %d, want 0 for an empty old_string", f.MatchCount)
				}
				if f.OldBytes != 0 || f.OldLines != 0 {
					t.Errorf("old_bytes = %d old_lines = %d, want 0/0", f.OldBytes, f.OldLines)
				}
			},
		},
		{
			name: "matches original after earlier op in call",
			in:   matchFeatureInput{old: "alpha", content: []byte("beta"), original: []byte("alpha"), touched: true},
			check: func(t *testing.T, f tool.MatchFailure) {
				if !f.MatchesOriginal {
					t.Error("matches_original = false, want true")
				}
			},
		},
		{
			name: "matches original through the LF fallback",
			in:   matchFeatureInput{old: "alpha\nbeta", content: []byte("x\r\n"), original: []byte("alpha\r\nbeta\r\n"), touched: true},
			check: func(t *testing.T, f tool.MatchFailure) {
				if !f.MatchesOriginal {
					t.Error("matches_original = false, want true when only the original matches through the LF fallback")
				}
			},
		},
		{
			name: "read state unknown",
			in:   matchFeatureInput{old: "x", content: []byte("y")},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.ReadState != "unknown" || f.TurnsSinceRead != -1 {
					t.Errorf("read_state = %q turns = %d, want unknown/-1", f.ReadState, f.TurnsSinceRead)
				}
			},
		},
		{
			name: "read state never read",
			in:   matchFeatureInput{old: "x", content: []byte("y"), read: tool.FileReadState{Known: true}},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.ReadState != "never_read" || f.TurnsSinceRead != -1 {
					t.Errorf("read_state = %q turns = %d, want never_read/-1", f.ReadState, f.TurnsSinceRead)
				}
			},
		},
		{
			name: "read state self mutated wins over external change",
			in:   matchFeatureInput{old: "x", content: []byte("y"), read: tool.FileReadState{Known: true, Observed: true, MutatedSinceRead: true, ChangedSinceRead: true, TurnsSinceRead: 3}},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.ReadState != "self_mutated" || f.TurnsSinceRead != 3 {
					t.Errorf("read_state = %q turns = %d, want self_mutated/3", f.ReadState, f.TurnsSinceRead)
				}
			},
		},
		{
			name: "read state external change",
			in:   matchFeatureInput{old: "x", content: []byte("y"), read: tool.FileReadState{Known: true, Observed: true, ChangedSinceRead: true, TurnsSinceRead: 2}},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.ReadState != "external_change" || f.TurnsSinceRead != 2 {
					t.Errorf("read_state = %q turns = %d, want external_change/2", f.ReadState, f.TurnsSinceRead)
				}
			},
		},
		{
			name: "read state unchanged",
			in:   matchFeatureInput{old: "x", content: []byte("y"), read: tool.FileReadState{Known: true, Observed: true, TurnsSinceRead: 1}},
			check: func(t *testing.T, f tool.MatchFailure) {
				if f.ReadState != "unchanged" || f.TurnsSinceRead != 1 {
					t.Errorf("read_state = %q turns = %d, want unchanged/1", f.ReadState, f.TurnsSinceRead)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, computeMatchFailure(tc.in))
		})
	}
}

func TestInReadRange(t *testing.T) {
	observed := tool.FileReadState{Known: true, Observed: true, StartLine: 5, EndLine: 10}
	cases := []struct {
		name  string
		locus int
		read  tool.FileReadState
		want  string
	}{
		{"locus zero", 0, observed, "unknown"},
		{"not observed", 7, tool.FileReadState{Known: true}, "unknown"},
		{"not known", 7, tool.FileReadState{}, "unknown"},
		{"inside", 7, observed, "yes"},
		{"outside", 3, observed, "no"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inReadRange(tc.locus, tc.read); got != tc.want {
				t.Errorf("inReadRange(%d) = %q, want %q", tc.locus, got, tc.want)
			}
		})
	}
}

func TestComputeMatchFailure_OldLineCap(t *testing.T) {
	old := strings.Repeat("line\n", maxFeatureOldLines+1)
	f := computeMatchFailure(matchFeatureInput{old: old, content: []byte("line\n")})
	if f.OldLines != maxFeatureOldLines+1 {
		t.Errorf("old_lines = %d, want %d", f.OldLines, maxFeatureOldLines+1)
	}
	if !f.Truncated {
		t.Error("truncated = false, want true when old lines exceed the cap")
	}
}

func TestComputeMatchFailure_FileByteCap(t *testing.T) {
	t.Parallel()
	content := strings.Repeat("a\n", (maxFeatureFileBytes/2)+8)
	f := computeMatchFailure(matchFeatureInput{old: "a\n", content: []byte(content)})
	if !f.Truncated {
		t.Error("truncated = false, want true when content exceeds the byte cap")
	}
	if f.ExactPrefixLines != -1 || f.TrimPrefixLines != -1 {
		t.Errorf("prefix = %d/%d, want -1/-1", f.ExactPrefixLines, f.TrimPrefixLines)
	}
	if f.OldBytes != 2 || f.OldLines != 1 {
		t.Errorf("old_bytes = %d old_lines = %d, want 2/1 (cheap features still computed)", f.OldBytes, f.OldLines)
	}
}

func TestComputeMatchFailure_PositionCap(t *testing.T) {
	content := strings.Repeat("x\n", maxPositionsPerLine+1)
	f := computeMatchFailure(matchFeatureInput{old: "x\n", content: []byte(content)})
	if !f.Truncated {
		t.Error("truncated = false, want true when a line has more positions than the cap")
	}
	if f.LongestRun != 1 {
		t.Errorf("longest_run = %d, want 1", f.LongestRun)
	}
}

// TestComputeMatchFailure_BoundedOnRepetitiveFile proves the computation stays
// bounded on a 4 MiB file of 400 repetitive lines, where a naive scan would
// explode on positions.
func TestComputeMatchFailure_BoundedOnRepetitiveFile(t *testing.T) {
	t.Parallel()
	content := strings.Repeat("}\n", 2<<20)
	old := strings.Repeat("}\n", 400)
	f := computeMatchFailure(matchFeatureInput{old: old, content: []byte(content)})
	if !f.Truncated {
		t.Error("truncated = false, want true when the position cap is hit")
	}
	if f.OldLines != 400 {
		t.Errorf("old_lines = %d, want 400", f.OldLines)
	}
}

func TestMatchFeatureLineScans_TruncationFlag(t *testing.T) {
	t.Run("uncapped input reports no truncation", func(t *testing.T) {
		in := matchFeatureInput{old: "alpha\nbeta\n", content: []byte("alpha\nbeta\n")}
		var f tool.MatchFailure
		if matchFeatureLineScans(in, splitFeatureLines(in.old), &f) {
			t.Error("matchFeatureLineScans = true, want false when no scan hits a cap")
		}
		if f.MatchCount != 1 || f.ExactPrefixLines != 2 || f.TrimPrefixLines != 2 {
			t.Errorf("match_count = %d exact = %d trimmed = %d, want 1/2/2", f.MatchCount, f.ExactPrefixLines, f.TrimPrefixLines)
		}
	})

	t.Run("position cap reports truncation", func(t *testing.T) {
		in := matchFeatureInput{old: "x\n", content: []byte(strings.Repeat("x\n", maxPositionsPerLine+1))}
		var f tool.MatchFailure
		if !matchFeatureLineScans(in, splitFeatureLines(in.old), &f) {
			t.Error("matchFeatureLineScans = false, want true when a scan hits the position cap")
		}
		if f.LongestRun != 1 || f.ExactPrefixLines != 1 || f.TrimPrefixLines != 1 {
			t.Errorf("longest_run = %d exact = %d trimmed = %d, want 1/1/1", f.LongestRun, f.ExactPrefixLines, f.TrimPrefixLines)
		}
	})
}

func TestBuildMatchSample_TruncatesUTF8(t *testing.T) {
	old := strings.Repeat("é", 5000)
	sample := buildMatchSample("dir/file.txt", old, []byte("unrelated\n"), 0, 0)
	if !sample.OldTruncated {
		t.Error("old_truncated = false, want true for a >4 KiB old_string")
	}
	if !utf8.ValidString(sample.OldString) {
		t.Error("old_string truncation split a UTF-8 rune")
	}
	if len(sample.OldString) > maxMatchSampleBytes {
		t.Errorf("old_string length = %d, want <= %d", len(sample.OldString), maxMatchSampleBytes)
	}
}

func TestBuildMatchSample_UsesExactLocusOverNormalizedNearMatch(t *testing.T) {
	// Line 2 is a whitespace-normalized near-match of the old_string, while the
	// exact occurrence sits on line 20. extractNormalizedMatch finds the earlier
	// near-match, so the sample must ignore it once match_count > 0 and build the
	// region around the exact locus instead.
	content := "start\n" + "foo    bar\n" + strings.Repeat("filler\n", 17) + "foo bar\n" + strings.Repeat("filler\n", 5)
	old := "foo bar\n"

	features := computeMatchFailure(matchFeatureInput{old: old, content: []byte(content)})
	if features.MatchCount != 1 {
		t.Fatalf("match_count = %d, want 1 (only the exact occurrence counts)", features.MatchCount)
	}
	if features.LocusLine != 20 {
		t.Fatalf("locus_line = %d, want 20 (the exact occurrence, not the line-2 near-match)", features.LocusLine)
	}

	sample := buildMatchSample("dir/file.txt", old, []byte(content), features.MatchCount, features.LocusLine)
	lastLine := sample.RegionStartLine + strings.Count(sample.Region, "\n")
	if sample.RegionStartLine > features.LocusLine || features.LocusLine > lastLine {
		t.Errorf("region lines [%d,%d] do not cover locus line %d", sample.RegionStartLine, lastLine, features.LocusLine)
	}
	if !strings.Contains(sample.Region, "foo bar") {
		t.Errorf("region %q does not include the exact occurrence", sample.Region)
	}
	if strings.Contains(sample.Region, "foo    bar") {
		t.Errorf("region %q includes the whitespace-normalized near-match", sample.Region)
	}
}

func TestBuildMatchSample_NormalizedRegionWhenNoExactMatch(t *testing.T) {
	content := "foo    bar\nother\n"
	old := "foo bar\n"

	features := computeMatchFailure(matchFeatureInput{old: old, content: []byte(content)})
	if features.MatchCount != 0 {
		t.Fatalf("match_count = %d, want 0", features.MatchCount)
	}

	sample := buildMatchSample("dir/file.txt", old, []byte(content), features.MatchCount, features.LocusLine)
	if sample.RegionStartLine != 1 || sample.Region != "foo    bar" {
		t.Errorf("region = %q start line = %d, want the normalized near-match at line 1", sample.Region, sample.RegionStartLine)
	}
}

func TestMatchFailure_CaptureLevels(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	observed := func(string) bool { return true }
	input := map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "NOPE", "new_string": "x"},
		},
	}

	cases := []struct {
		name       string
		capture    tool.DiagnosticsCapture
		wantMatch  bool
		wantSample bool
	}{
		{"off", tool.DiagnosticsCaptureOff, false, false},
		{"scalars", tool.DiagnosticsCaptureScalars, true, false},
		{"bodies", tool.DiagnosticsCaptureBodies, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runMutateCapture(t, root, tc.capture, observed, input)
			failures := got.FailedOps()
			if len(failures) != 1 {
				t.Fatalf("FailedOps() = %v, want one entry", failures)
			}
			if (failures[0].Match != nil) != tc.wantMatch {
				t.Errorf("Match nil = %v, want present = %v", failures[0].Match == nil, tc.wantMatch)
			}
			if (failures[0].Sample != nil) != tc.wantSample {
				t.Errorf("Sample nil = %v, want present = %v", failures[0].Sample == nil, tc.wantSample)
			}
		})
	}
}

func TestMatchSample_PerCallCap(t *testing.T) {
	root := t.TempDir()
	var operations []any
	for i := 0; i < maxDetailedMutateFailures+1; i++ {
		name := "f" + string(rune('a'+i)) + ".txt"
		if err := os.WriteFile(filepath.Join(root, name), []byte("content\n"), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		operations = append(operations, map[string]any{"type": "replace", "path": name, "old_string": "NOPE", "new_string": "x"})
	}
	got := runMutateCapture(t, root, tool.DiagnosticsCaptureBodies, func(string) bool { return true }, map[string]any{"operations": operations})
	failures := got.FailedOps()
	if len(failures) != maxDetailedMutateFailures+1 {
		t.Fatalf("FailedOps() = %d entries, want %d", len(failures), maxDetailedMutateFailures+1)
	}
	samples := 0
	for _, f := range failures {
		if f.Match == nil {
			t.Error("a failure is missing Match; features must be recorded for every failure")
		}
		if f.Sample != nil {
			samples++
		}
	}
	if samples != maxDetailedMutateFailures {
		t.Errorf("samples = %d, want %d (per-call cap)", samples, maxDetailedMutateFailures)
	}
}

func TestMutatePlanner_MatchFeaturesAndReasonStable(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("foo foo\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	input := map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "nope", "new_string": "x"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "foo", "new_string": "y"},
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hello", "new_string": "z"},
		},
	}
	observed := func(string) bool { return true }

	off := runMutateCapture(t, root, tool.DiagnosticsCaptureOff, observed, input)
	scalars := runMutateCapture(t, root, tool.DiagnosticsCaptureScalars, observed, input)

	if off.Output != scalars.Output {
		t.Errorf("capture changed model-facing output:\n off: %q\n scalars: %q", off.Output, scalars.Output)
	}

	offFailures := off.FailedOps()
	scalarsFailures := scalars.FailedOps()
	if len(offFailures) != 2 || len(scalarsFailures) != 2 {
		t.Fatalf("failed ops = %d/%d, want 2/2", len(offFailures), len(scalarsFailures))
	}
	for i, f := range offFailures {
		if f.Match != nil {
			t.Errorf("off failure %d has Match; nothing should be computed at capture Off", i)
		}
	}
	wantReasons := []string{ReasonNoMatch, ReasonAmbiguousMatch}
	for i, f := range scalarsFailures {
		if f.Match == nil {
			t.Errorf("scalars failure %d is missing Match", i)
		}
		if f.Sample != nil {
			t.Errorf("scalars failure %d has Sample; samples are capture Bodies only", i)
		}
		if f.Reason != wantReasons[i] {
			t.Errorf("failure %d reason = %q, want %q", i, f.Reason, wantReasons[i])
		}
	}
}

func TestMutatePlanner_MatchesOriginalAcrossOps(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	got := runMutateCapture(t, root, tool.DiagnosticsCaptureScalars, func(string) bool { return true }, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "alpha", "new_string": "beta"},
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "alpha", "new_string": "gamma"},
		},
	})
	failures := got.FailedOps()
	if len(failures) != 1 || failures[0].Match == nil {
		t.Fatalf("FailedOps() = %v, want one failure with Match", failures)
	}
	if !failures[0].Match.MatchesOriginal {
		t.Error("matches_original = false, want true when an earlier op changed the targeted text")
	}
}

// TestMutatePlanner_MatchFeaturesUseLFView pins the failure telemetry for an
// LF-tier ambiguous match: the kept count, the CRLF signal, the locus and the
// reported closest occurrence all follow the raw span the tier mapped.
func TestMutatePlanner_MatchFeaturesUseLFView(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\r\ntwo\r\none\r\ntwo\r\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	got := runMutateCapture(t, root, tool.DiagnosticsCaptureScalars, func(string) bool { return true }, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "one\ntwo\n", "new_string": "x\n"},
		},
	})
	failures := got.FailedOps()
	if len(failures) != 1 || failures[0].Match == nil {
		t.Fatalf("FailedOps() = %v, want one failure with Match", failures)
	}
	m := failures[0].Match
	if m.MatchCount != 2 {
		t.Errorf("match_count = %d, want 2 kept LF-tier matches", m.MatchCount)
	}
	if !m.CRLFMismatch {
		t.Error("crlf_mismatch = false, want true for the normalised comparison")
	}
	if m.WhitespaceKind != "exact" {
		t.Errorf("ws_kind = %q, want exact", m.WhitespaceKind)
	}
	if m.LocusLine != 1 {
		t.Errorf("locus_line = %d, want 1 for the first kept raw span", m.LocusLine)
	}
	if !strings.Contains(got.Output, "(found 2 occurrences)") {
		t.Errorf("Output = %q, want the tiered occurrence count", got.Output)
	}
	if !strings.Contains(got.Output, "closest occurrence at line 1, bytes 1-10") {
		t.Errorf("Output = %q, want the first kept raw span", got.Output)
	}
}

// TestMutatePlanner_MatchesOriginalThroughLFView pins that matches_original
// follows the same LF fallback as the replace itself.
func TestMutatePlanner_MatchesOriginalThroughLFView(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\r\nbeta\r\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	got := runMutateCapture(t, root, tool.DiagnosticsCaptureScalars, func(string) bool { return true }, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "alpha\nbeta\n", "new_string": "x\n"},
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "alpha\nbeta\n", "new_string": "y\n"},
		},
	})
	failures := got.FailedOps()
	if len(failures) != 1 || failures[0].Match == nil {
		t.Fatalf("FailedOps() = %v, want one failure with Match", failures)
	}
	if !failures[0].Match.MatchesOriginal {
		t.Error("matches_original = false, want true when the pre-batch original matches through the LF fallback")
	}
}

func TestMutateToolStream_Privacy(t *testing.T) {
	run := func(t *testing.T, captureBodies bool) string {
		t.Helper()
		root := t.TempDir()
		diagDir := t.TempDir()
		writer, err := diagnostics.New(diagnostics.Options{Dir: diagDir, Streams: diagnostics.Streams{Tool: true}, CaptureBodies: captureBodies})
		if err != nil {
			t.Fatalf("diagnostics.New() error = %v", err)
		}
		t.Cleanup(func() { _ = writer.Close() })

		if err := os.WriteFile(filepath.Join(root, "secret_file.txt"), []byte("hello world\n"), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		policy := tool.NewPathPolicy(root, config.PathsConfig{})
		toolDef := NewMutateTool(Env{WorkDir: root, PathPolicy: &policy, FileObserved: func(string) bool { return true }})
		executor := tool.NewExecutor(tool.NewRegistry(toolDef), config.Config{}, nil, root, "", tool.Unsandboxed{}).WithDiagnostics(writer)
		if _, err := executor.Execute(context.Background(), "mutate", "call-1", map[string]any{
			"operations": []any{
				map[string]any{"type": "replace", "path": "secret_file.txt", "old_string": "SENSITIVE_OLD_STRING", "new_string": "x"},
			},
		}); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(diagDir, "tool.jsonl"))
		if err != nil {
			t.Fatalf("read tool.jsonl: %v", err)
		}
		return string(raw)
	}

	scalars := run(t, false)
	if !strings.Contains(scalars, `"match"`) {
		t.Errorf("scalars record has no match field:\n%s", scalars)
	}
	for _, leak := range []string{"secret_file", "SENSITIVE_OLD_STRING", `"sample"`} {
		if strings.Contains(scalars, leak) {
			t.Errorf("scalars record leaked %q:\n%s", leak, scalars)
		}
	}

	bodies := run(t, true)
	if !strings.Contains(bodies, `"sample"`) {
		t.Errorf("bodies record has no sample field:\n%s", bodies)
	}
	for _, want := range []string{"secret_file.txt", "SENSITIVE_OLD_STRING"} {
		if !strings.Contains(bodies, want) {
			t.Errorf("bodies record is missing %q:\n%s", want, bodies)
		}
	}
}

func TestMutateGolden_ModelFacingUnchanged(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}
	write("ws.txt", "alpha\n\tindented\n")
	write("amb.txt", "foo foo\n")
	write("hash.txt", "content\n")
	write("unread.txt", "content\n")

	observed := func(path string) bool { return !strings.HasSuffix(path, "unread.txt") }
	input := map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "ws.txt", "old_string": "alpha\n\t\tindented\n", "new_string": "x"},
			map[string]any{"type": "replace", "path": "amb.txt", "old_string": "foo", "new_string": "bar"},
			map[string]any{"type": "replace", "path": "hash.txt", "old_string": "content", "new_string": "y", "file_hash": "deadbeef"},
			map[string]any{"type": "replace", "path": "unread.txt", "old_string": "content", "new_string": "z"},
		},
	}

	off := runMutateCapture(t, root, tool.DiagnosticsCaptureOff, observed, input)
	bodies := runMutateCapture(t, root, tool.DiagnosticsCaptureBodies, observed, input)

	if off.Output != bodies.Output {
		t.Errorf("output changed across capture level:\n off: %q\n bodies: %q", off.Output, bodies.Output)
	}
	offJSON, err := json.Marshal(off)
	if err != nil {
		t.Fatalf("marshal off result: %v", err)
	}
	bodiesJSON, err := json.Marshal(bodies)
	if err != nil {
		t.Fatalf("marshal bodies result: %v", err)
	}
	if string(offJSON) != string(bodiesJSON) {
		t.Errorf("JSON envelope changed across capture level:\n off: %s\n bodies: %s", offJSON, bodiesJSON)
	}

	def := NewMutateTool(Env{})
	if def.Description != mutateGoldenDescription {
		t.Errorf("mutate description changed:\n got: %q\nwant: %q", def.Description, mutateGoldenDescription)
	}
	schema, err := json.Marshal(def.ParameterSchema)
	if err != nil {
		t.Fatalf("marshal mutate schema: %v", err)
	}
	if string(schema) != mutateGoldenSchemaJSON {
		t.Errorf("mutate schema changed:\n got: %s\nwant: %s", schema, mutateGoldenSchemaJSON)
	}
}

// mutateGoldenDescription pins the current model-facing mutate description
// returned by NewMutateTool, including the bounded move and copy guidance. It is
// not a frozen copy: update this constant in the same change that rewords the
// tool description. The "read" wording is deliberate, because grep returns no
// file_hash.
const mutateGoldenDescription = "Apply structured file edits via op types: create, write (create or overwrite), replace, delete_file, move. Supports file_hash for staleness detection on existing targets — pass the hash from read to fail fast if the file changed. replace against an existing file is rejected unless you read it earlier this session or pass file_hash — read the file first, or supply the hash from a read result. move rejects destination collisions instead of overwriting. For create, write, and move: parent directories must exist for workspace paths (steiner auto-creates only within its own sandbox tmpdir); create it first (e.g. with bash mkdir -p), then retry. Use assert_present/assert_absent on any operation whose effect cannot otherwise be verified — assertions abort the full batch if they fail, confirming the edit landed where intended. If a batch has multiple failing operations, every failure is reported together in one result and nothing is applied — fix all of them before resending. Use mutate for content edits; its move op handles single-file moves. Where a copy or move cannot be expressed by mutate (for example a directory tree), bash cp or mv may be used only where your role, mode, sandbox, and assigned write scope already allow bash writes, both paths are inside that scope, and the destination does not exist; never use bash for content edits."

// mutateGoldenSchemaJSON pins the current model-facing mutate schema returned by
// NewMutateTool. It is not a frozen copy: update this constant in the same change
// that changes the schema. The "read" wording is deliberate, because grep
// returns no file_hash.
const mutateGoldenSchemaJSON = `{"additionalProperties":false,"properties":{"operations":{"description":"Ordered list of file mutations. Operations are evaluated sequentially against an in-memory snapshot, so later operations see earlier edits in the same batch, but no filesystem writes are committed until the full batch has been planned. On partial failure, operations_skipped reports how many were never attempted.","items":{"additionalProperties":false,"properties":{"assert_absent":{"description":"Strings that must be absent from the post-operation file content. Use assertions to confirm edits landed where you intended; assertion failures abort the full batch before commit.","items":{"type":"string"},"type":"array"},"assert_present":{"description":"Strings that must appear in the post-operation file content. Use assertions to confirm edits landed where you intended (especially for replace operations whose old_string might be ambiguous); assertion failures abort the full batch before commit.","items":{"type":"string"},"type":"array"},"content":{"description":"File content for create and write","type":"string"},"file_hash":{"description":"8-char hex hash from read result. When provided, it is validated against the initial disk snapshot captured when the batch starts, not after earlier in-memory operations. It only applies to existing files; missing targets fail explicitly instead of being silently accepted.","type":"string"},"from":{"description":"Source path for move","type":"string"},"new_string":{"description":"Replacement text","type":"string"},"old_string":{"description":"Exact text to replace. Whitespace must match the file exactly, including leading indentation depth (most common mismatch: tab vs space nesting level). Copy directly from read output rather than reconstructing from memory.","type":"string"},"path":{"description":"Target path for create, write, replace, and delete_file","type":"string"},"replace_all":{"default":false,"description":"Replace all occurrences for replace","type":"boolean"},"to":{"description":"Destination path for move. The destination must not already exist; move never overwrites.","type":"string"},"type":{"description":"Operation type. Required fields per type ([optional] in brackets): create: path, content. write: path, content. replace: path, old_string, new_string [replace_all]. delete_file: path. move: from, to. Most types also accept [assert_present, assert_absent, file_hash]; exceptions: create accepts asserts but not file_hash; delete_file accepts file_hash but not asserts.","enum":["create","write","replace","delete_file","move"],"type":"string"}},"required":["type"],"type":"object"},"minItems":1,"type":"array"}},"required":["operations"],"type":"object"}`
