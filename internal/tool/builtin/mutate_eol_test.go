package builtin

import (
	"fmt"
	"strings"
	"testing"
)

func formatMutateMatches(matches []mutateMatch) string {
	parts := make([]string, len(matches))
	for i, match := range matches {
		parts[i] = fmt.Sprintf("[%d,%d]", match.start, match.end)
	}
	return strings.Join(parts, " ")
}

func formatOffsets(offsets []int) string {
	parts := make([]string, len(offsets))
	for i, offset := range offsets {
		parts[i] = fmt.Sprint(offset)
	}
	return strings.Join(parts, " ")
}

func TestMutateEOLView(t *testing.T) {
	tests := []struct {
		name    string
		content string
		view    string
		offsets string
	}{
		{name: "empty", content: "", view: "", offsets: "0"},
		{name: "pure lf", content: "a\nb\n", view: "a\nb\n", offsets: "0 1 2 3 4"},
		{name: "pure crlf", content: "a\r\nb\r\n", view: "a\nb\n", offsets: "0 1 3 4 6"},
		{name: "mixed", content: "a\r\nb\nc\r\n", view: "a\nb\nc\n", offsets: "0 1 3 4 5 6 8"},
		{name: "trailing bare cr", content: "a\r", view: "a\r", offsets: "0 1 2"},
		{name: "bare crlf only", content: "\r\n", view: "\n", offsets: "0 2"},
		{name: "lone cr before text", content: "a\rb\r\nc", view: "a\rb\nc", offsets: "0 1 2 3 5 6"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			view, offsets := lfView([]byte(tt.content))
			if string(view) != tt.view {
				t.Errorf("lfView(%q) view = %q, want %q", tt.content, view, tt.view)
			}
			if len(offsets) != len(view)+1 {
				t.Fatalf("lfView(%q) offsets length = %d, want %d including sentinel", tt.content, len(offsets), len(view)+1)
			}
			if got := formatOffsets(offsets); got != tt.offsets {
				t.Errorf("lfView(%q) offsets = %s, want %s", tt.content, got, tt.offsets)
			}
			if sentinel := offsets[len(offsets)-1]; sentinel != len(tt.content) {
				t.Errorf("lfView(%q) sentinel = %d, want %d", tt.content, sentinel, len(tt.content))
			}
		})
	}
}

func TestMutateEOLFindMatches(t *testing.T) {
	tests := []struct {
		name    string
		content string
		old     string
		want    string
	}{
		{name: "empty old", content: "abc", old: "", want: ""},
		{name: "empty content", content: "", old: "a", want: ""},
		{name: "no match", content: "abc", old: "z", want: ""},
		{name: "exact kept", content: "a\r\nb", old: "a\r\n", want: "[0,3]"},
		{name: "exact match keeps whole crlf", content: "a\r\nb", old: "\r\n", want: "[1,3]"},
		{name: "non overlapping exact", content: "aaaa", old: "aa", want: "[0,2] [2,4]"},
		{name: "exact priority over lf view", content: "x\nx\r\n", old: "x\n", want: "[0,2]"},
		// A discarded split candidate moves the cursor one byte, so the valid
		// exact match overlapping it is still kept.
		{name: "discard split keeps overlapping exact", content: "\r\n\n\n", old: "\n\n", want: "[2,4]"},
		// Four lone LFs after a CRLF: the first candidate is discarded and the
		// two remaining pairs are kept, so the count stays ambiguous.
		{name: "repeated lone lf after crlf", content: "\r\n\n\n\n\n", old: "\n\n", want: "[2,4] [4,6]"},
		// The raw match would start on the LF byte of a CRLF pair; the LF tier
		// maps the match back over the whole "\r\n" instead.
		{name: "discard match starting mid crlf", content: "a\r\nb", old: "\nb", want: "[1,4]"},
		// A raw match ending on the CR byte of a CRLF pair is discarded and old
		// has no LF, so the LF tier never runs.
		{name: "discard match ending mid crlf", content: "a\r\nb", old: "a\r", want: ""},
		{name: "bare newline never strands cr", content: "x\r\ny\r\n", old: "\n", want: "[1,3] [4,6]"},
		{name: "normalized old on lf file", content: "a\nb", old: "a\r\nb", want: "[0,3]"},
		{name: "normalized old non overlapping", content: "a\nb\na\nb\n", old: "a\r\nb\n", want: "[0,4] [4,8]"},
		// Raw match starts on the LF byte and runs to the end of the file, so
		// only the LF tier can keep it.
		{name: "normalized old maps to raw crlf", content: "a\r\nb\r\n", old: "\nb\r\n", want: "[1,6]"},
		{name: "no tier without lf in old", content: "abc", old: "x\ry", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findMutateMatches([]byte(tt.content), tt.old)
			if formatted := formatMutateMatches(got); formatted != tt.want {
				t.Errorf("findMutateMatches(%q, %q) = %s, want %s", tt.content, tt.old, formatted, tt.want)
			}
			raw := []byte(tt.content)
			prevEnd := 0
			for _, match := range got {
				if match.start < prevEnd || match.start >= match.end || match.end > len(raw) {
					t.Fatalf("findMutateMatches(%q, %q) match [%d,%d] is unsorted, overlapping or out of range after end %d", tt.content, tt.old, match.start, match.end, prevEnd)
				}
				if splitsCRLFPair(raw, match.start, match.end) {
					t.Fatalf("findMutateMatches(%q, %q) match [%d,%d] splits a CRLF pair", tt.content, tt.old, match.start, match.end)
				}
				prevEnd = match.end
			}
		})
	}
}

func TestMutateLineEndingApplyMatches(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		matches     []mutateMatch
		replacement string
		want        string
	}{
		{name: "no matches", content: "a\r\nb", matches: nil, replacement: "Z", want: "a\r\nb"},
		{name: "region lf", content: "a\nb", matches: []mutateMatch{{0, 2}}, replacement: "x\ny", want: "x\nyb"},
		{name: "region crlf", content: "a\r\nb", matches: []mutateMatch{{0, 3}}, replacement: "x\ny", want: "x\r\nyb"},
		{name: "per match endings", content: "a\r\nb\nc", matches: []mutateMatch{{0, 3}, {3, 5}}, replacement: "1\n2", want: "1\r\n21\n2c"},
		{name: "dominance crlf fallback", content: "a\r\nb\r\n", matches: []mutateMatch{{0, 1}}, replacement: "x\ny", want: "x\r\ny\r\nb\r\n"},
		{name: "dominance tie means lf", content: "a\r\nb\n", matches: []mutateMatch{{0, 1}}, replacement: "x\ny", want: "x\ny\r\nb\n"},
		{name: "dominance lf", content: "a\nb\n", matches: []mutateMatch{{0, 1}}, replacement: "x\ny", want: "x\ny\nb\n"},
		{name: "region lf beats dominant crlf", content: "w\r\nv\r\nz\n", matches: []mutateMatch{{6, 8}}, replacement: "p\nq", want: "w\r\nv\r\np\nq"},
		{name: "lone cr retained", content: "a\r\nTAIL", matches: []mutateMatch{{0, 3}}, replacement: "p\r\r\nq", want: "p\r\r\nqTAIL"},
		// Bytes outside the matches keep their own values. A normalised line
		// ending can land against a retained lone CR and read as a CRLF, so
		// these seams do not always match a plain byte replace.
		{name: "seam pairing existing lone cr before inserted lf", content: "a\rb", matches: []mutateMatch{{2, 3}}, replacement: "\nX", want: "a\r\nX"},
		{name: "seam pairing inserted lone cr before untouched lf", content: "a\nb", matches: []mutateMatch{{0, 1}}, replacement: "x\r", want: "x\r\nb"},
		{name: "seam pairing after deleting a byte", content: "a\rX\nb", matches: []mutateMatch{{2, 3}}, replacement: "", want: "a\r\nb"},
		// Literal normalisation wins: the replacement's CRLF becomes LF and the
		// retained lone CR still reads as a CRLF against it.
		{name: "replacement lone cr forms crlf with normalized ending", content: "a\nb", matches: []mutateMatch{{1, 2}}, replacement: "p\r\r\nq", want: "ap\r\nqb"},
		{name: "untouched lone cr forms crlf with normalized ending", content: "a\rX", matches: []mutateMatch{{2, 3}}, replacement: "\r\nY", want: "a\r\nY"},
		{name: "single line region gets multiline ending", content: "a\r\nb\r\n", matches: []mutateMatch{{0, 1}}, replacement: "1\n2\n3", want: "1\r\n2\r\n3\r\nb\r\n"},
		{name: "empty replacement deletes region", content: "a\nb", matches: []mutateMatch{{0, 2}}, replacement: "", want: "b"},
		{name: "trailing bytes untouched", content: "a\r\nb\nc", matches: []mutateMatch{{3, 4}}, replacement: "B", want: "a\r\nB\nc"},
		{name: "uneven replacement lengths", content: "a\nb\nc", matches: []mutateMatch{{0, 1}, {2, 3}}, replacement: "longer", want: "longer\nlonger\nc"},
		{name: "no newline file defaults lf", content: "abc", matches: []mutateMatch{{1, 2}}, replacement: "x\ny", want: "ax\nyc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := applyMutateMatches([]byte(tt.content), tt.matches, tt.replacement)
			if string(got) != tt.want {
				t.Errorf("applyMutateMatches(%q, %s, %q) = %q, want %q", tt.content, formatMutateMatches(tt.matches), tt.replacement, got, tt.want)
			}
		})
	}
}

func TestMutateEOLAssertionMatches(t *testing.T) {
	tests := []struct {
		name    string
		content string
		text    string
		want    int
	}{
		{name: "raw exact match", content: "a\nb", text: "a\nb", want: 1},
		{name: "raw multiple matches", content: "x\nx\n", text: "x\n", want: 2},
		{name: "raw exact tier wins over the view", content: "x\nx\r\n", text: "x\n", want: 1},
		{name: "raw split crlf pair is retained", content: "x\r\n", text: "x\r", want: 1},
		{name: "raw split lf pair is retained", content: "x\r\n", text: "\n", want: 1},
		{name: "raw whole crlf pair", content: "x\r\n", text: "\r\n", want: 1},
		{name: "no match without lf", content: "a\nb", text: "zz", want: 0},
		{name: "no normalized match", content: "a\r\nb", text: "zz\n", want: 0},
		{name: "lf text matches crlf file", content: "a\r\nb\r\n", text: "a\nb", want: 1},
		{name: "lf text matches all crlf occurrences", content: "a\r\nb\r\na\r\nb\r\n", text: "a\nb\n", want: 2},
		{name: "crlf text matches lf file", content: "a\nb\n", text: "a\r\nb", want: 1},
		{name: "empty text keeps bytes count on content", content: "abc", text: "", want: 4},
		{name: "empty text keeps bytes count on empty content", content: "", text: "", want: 1},
		{name: "lf text uses raw non-overlapping count", content: "a\n\n\nb", text: "\n\n", want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := countAssertionMatches([]byte(tt.content), tt.text); got != tt.want {
				t.Errorf("countAssertionMatches(%q, %q) = %d, want %d", tt.content, tt.text, got, tt.want)
			}
		})
	}
}

func TestMutateEOLNormalizeWrite(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		original string
		want     string
	}{
		{name: "crlf dominant converts", content: "x\ny", original: "a\r\nb\r\n", want: "x\r\ny"},
		{name: "crlf dominant multiline", content: "1\n2\n3", original: "a\r\nb\r\n", want: "1\r\n2\r\n3"},
		{name: "crlf dominant no trailing newline", content: "x\ny", original: "a\r\nb", want: "x\r\ny"},
		{name: "lf original unchanged", content: "x\ny", original: "a\nb\n", want: "x\ny"},
		{name: "tie unchanged", content: "x\ny", original: "a\r\nb\n", want: "x\ny"},
		{name: "empty original unchanged", content: "x\ny", original: "", want: "x\ny"},
		{name: "content with crlf unchanged", content: "x\r\ny", original: "a\r\nb\r\n", want: "x\r\ny"},
		{name: "content with lone cr unchanged", content: "x\ry", original: "a\r\nb\r\n", want: "x\ry"},
		{name: "no newline content unchanged", content: "x", original: "a\r\nb\r\n", want: "x"},
		{name: "empty content unchanged", content: "", original: "a\r\nb\r\n", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeMutateWrite([]byte(tt.content), []byte(tt.original))
			if string(got) != tt.want {
				t.Errorf("normalizeMutateWrite(%q, %q) = %q, want %q", tt.content, tt.original, got, tt.want)
			}
		})
	}
}
