package builtin

import (
	"bytes"
	"fmt"
	"math/rand"
	"runtime"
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

// lfViewOracle is the per-byte reference implementation of the LF view that
// the compact collapsed-position map must reproduce.
func lfViewOracle(content []byte) (view []byte, rawOffsets []int) {
	view = make([]byte, 0, len(content))
	rawOffsets = make([]int, 0, len(content)+1)
	for i := 0; i < len(content); i++ {
		rawOffsets = append(rawOffsets, i)
		if content[i] == '\r' && i+1 < len(content) && content[i+1] == '\n' {
			view = append(view, '\n')
			i++
			continue
		}
		view = append(view, content[i])
	}
	rawOffsets = append(rawOffsets, len(content))
	return view, rawOffsets
}

// checkLFViewOffsets asserts that lfView's compact map yields the same view
// and every same raw offset as the per-byte oracle.
func checkLFViewOffsets(t *testing.T, content []byte) {
	t.Helper()
	view, collapsed := lfView(content)
	oracleView, oracleOffsets := lfViewOracle(content)
	if !bytes.Equal(view, oracleView) {
		t.Fatalf("lfView(%q) view = %q, oracle = %q", content, view, oracleView)
	}
	if replaced := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n")); !bytes.Equal(view, replaced) {
		t.Fatalf("lfView(%q) view = %q, replace-all view = %q", content, view, replaced)
	}
	if want := bytes.Count(content, []byte("\r\n")); len(collapsed) != want {
		t.Fatalf("lfView(%q) collapsed %d pairs, want %d", content, len(collapsed), want)
	}
	for i := 1; i < len(collapsed); i++ {
		if collapsed[i] <= collapsed[i-1] {
			t.Fatalf("lfView(%q) collapsed offsets are not strictly increasing at %d", content, i)
		}
	}
	for offset := 0; offset <= len(view); offset++ {
		if got := rawLFOffset(collapsed, offset); got != oracleOffsets[offset] {
			t.Fatalf("lfView(%q) rawLFOffset(%d) = %d, oracle = %d", content, offset, got, oracleOffsets[offset])
		}
	}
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
			oracleView, oracleOffsets := lfViewOracle([]byte(tt.content))
			if string(oracleView) != tt.view {
				t.Fatalf("lfViewOracle(%q) view = %q, want %q", tt.content, oracleView, tt.view)
			}
			if got := formatOffsets(oracleOffsets); got != tt.offsets {
				t.Fatalf("lfViewOracle(%q) offsets = %s, want %s", tt.content, got, tt.offsets)
			}
			checkLFViewOffsets(t, []byte(tt.content))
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
		{name: "mixed region endings with crlf replacement", content: "a\r\nb\nc", matches: []mutateMatch{{0, 3}, {3, 5}}, replacement: "1\r\n2", want: "1\r\n21\n2c"},
		{name: "mixed region endings with single line replacement", content: "a\r\nb\nc", matches: []mutateMatch{{0, 3}, {3, 5}}, replacement: "Z", want: "ZZc"},
		{name: "dominant crlf reused across matches", content: "w\r\nv\r\nx\r\n", matches: []mutateMatch{{0, 1}, {3, 4}, {6, 7}}, replacement: "1\n2", want: "1\r\n2\r\n1\r\n2\r\n1\r\n2\r\n"},
		{name: "dominant lf reused across matches", content: "w\nv\nx\n", matches: []mutateMatch{{0, 1}, {2, 3}, {4, 5}}, replacement: "1\r\n2", want: "1\n2\n1\n2\n1\n2\n"},
		// One edit drawing on the dominant ending and on both literal region
		// endings, so mixed files keep every match's own style.
		{name: "dominant and literal endings in one edit", content: "x\ny\r\nz\r\n", matches: []mutateMatch{{0, 1}, {1, 2}, {3, 5}, {5, 6}}, replacement: "1\n2", want: "1\r\n21\n2y1\r\n21\r\n2\r\n"},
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

func TestMutateEOLApplyMatchesAllocationsFlat(t *testing.T) {
	const replacement = "p\nq"
	const smallUnits, largeUnits = 2, 512
	smallContent, smallMatches := mutateMixedEndingInput(smallUnits)
	largeContent, largeMatches := mutateMixedEndingInput(largeUnits)

	var out []byte
	measure := func(content []byte, matches []mutateMatch) float64 {
		return testing.AllocsPerRun(20, func() {
			out = applyMutateMatches(content, matches, replacement)
		})
	}
	smallAllocs := measure(smallContent, smallMatches)
	largeAllocs := measure(largeContent, largeMatches)

	// Both endings must reach the output, otherwise the edit builds one
	// variant and the comparison says nothing about caching the other.
	if got := bytes.Count(out, []byte("p\r\nq")); got != largeUnits {
		t.Fatalf("applyMutateMatches CRLF edits = %d, want %d", got, largeUnits)
	}
	if got := bytes.Count(out, []byte("p\nq")); got != largeUnits {
		t.Fatalf("applyMutateMatches LF edits = %d, want %d", got, largeUnits)
	}

	// Each variant is built once per ending, so many more matches may only add
	// the output buffer's growth. Rebuilding per match adds allocations by the
	// match, far past this allowance.
	const allowance = 4
	if largeAllocs > smallAllocs+allowance {
		t.Errorf("applyMutateMatches allocated %.1f times for %d matches against %.1f for %d, want at most %.1f: replacement bytes are built per match", largeAllocs, len(largeMatches), smallAllocs, len(smallMatches), smallAllocs+allowance)
	}
}

// mutateMixedEndingInput builds units copies of "a\r\nb\n" with one match per
// line, so an edit over it uses both line endings.
func mutateMixedEndingInput(units int) ([]byte, []mutateMatch) {
	content := make([]byte, 0, units*len("a\r\nb\n"))
	matches := make([]mutateMatch, 0, units*2)
	for range units {
		for _, line := range []string{"a\r\n", "b\n"} {
			start := len(content)
			content = append(content, line...)
			matches = append(matches, mutateMatch{start: start, end: len(content)})
		}
	}
	return content, matches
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

func TestMutateEOLViewMapsOracle(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "empty", content: ""},
		{name: "no crlf", content: strings.Repeat("plain line\n", 64)},
		{name: "dense crlf worst case", content: strings.Repeat("\r\n", 4096)},
		{name: "dense crlf around lone cr", content: strings.Repeat("\r\r\n", 1024)},
		{name: "crlf at edges", content: "\r\nmiddle\r\n"},
		{name: "lone cr at eof", content: "a\r\nb\r"},
		{name: "mixed endings", content: "a\r\nb\nc\rd\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkLFViewOffsets(t, []byte(tt.content))
		})
	}
}

func TestMutateEOLViewRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []byte("ab \r\n")
	for range 500 {
		content := make([]byte, rng.Intn(128))
		for i := range content {
			content[i] = alphabet[rng.Intn(len(alphabet))]
		}
		checkLFViewOffsets(t, content)
	}
}

func FuzzMutateEOLViewOffsets(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("plain\ntext\n"))
	f.Add([]byte("\r\n\r\n\r\n"))
	f.Add([]byte("a\r\r\nb\r"))
	f.Fuzz(func(t *testing.T, content []byte) {
		checkLFViewOffsets(t, content)
	})
}

// measureAllocatedBytes reports the bytes allocated by fn, returning the
// smallest of several runs. runtime.MemStats.TotalAlloc is process-wide, so a
// leaked background goroutine can only add noise; the minimum run is the
// cleanest estimate. Bounds built on it keep wide margins and never depend on
// timing.
func measureAllocatedBytes(fn func()) uint64 {
	best := ^uint64(0)
	for range 5 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		if delta := after.TotalAlloc - before.TotalAlloc; delta < best {
			best = delta
		}
	}
	return best
}

func TestMutateEOLViewAllocationSparseLines(t *testing.T) {
	const size = 1 << 20
	content := bytes.Repeat([]byte("a"), size)
	step := 4096
	pairs := 0
	for i := 0; i+1 < len(content); i += step {
		content[i], content[i+1] = '\r', '\n'
		pairs++
	}

	var view []byte
	var collapsed []int
	allocated := measureAllocatedBytes(func() {
		view, collapsed = lfView(content)
	})
	if want := len(content) - pairs; len(view) != want {
		t.Fatalf("lfView view length = %d, want %d", len(view), want)
	}
	if len(collapsed) != pairs {
		t.Fatalf("lfView collapsed %d pairs, want %d", len(collapsed), pairs)
	}

	var oracleView []byte
	var oracleOffsets []int
	oracleAllocated := measureAllocatedBytes(func() {
		oracleView, oracleOffsets = lfViewOracle(content)
	})
	if !bytes.Equal(oracleView, view) || len(oracleOffsets) != len(view)+1 {
		t.Fatalf("lfViewOracle disagrees with lfView on the sparse-CRLF file")
	}

	// One view copy plus one int per line. The per-byte offset table this
	// replaced cost eight more bytes per input byte, so a 2x bound fails if it
	// returns. The counter is process-wide, so this test stays sequential and
	// the bound keeps a wide margin.
	if limit := 2 * uint64(len(content)); allocated > limit {
		t.Errorf("lfView allocated %d bytes for a %d byte sparse-CRLF file, want at most %d", allocated, len(content), limit)
	}
	if allocated*4 >= oracleAllocated {
		t.Errorf("lfView allocated %d bytes, per-byte oracle allocated %d; want at least a 4x reduction", allocated, oracleAllocated)
	}
}

func TestMutateEOLViewAllocationPlainText(t *testing.T) {
	content := bytes.Repeat([]byte("plain line\n"), 1<<13)
	var view []byte
	var collapsed []int
	allocs := testing.AllocsPerRun(20, func() {
		view, collapsed = lfView(content)
	})
	if allocs != 0 {
		t.Errorf("lfView allocated %.1f times for LF-only text, want 0", allocs)
	}
	if !bytes.Equal(view, content) {
		t.Error("lfView LF-only view differs from its content")
	}
	if len(collapsed) != 0 {
		t.Errorf("lfView LF-only collapsed %d pairs, want 0", len(collapsed))
	}
}

func TestMutateEOLViewAllocationDenseCRLF(t *testing.T) {
	const pairs = 1 << 19
	content := bytes.Repeat([]byte("\r\n"), pairs)
	var view []byte
	var collapsed []int
	allocated := measureAllocatedBytes(func() {
		view, collapsed = lfView(content)
	})
	if len(view) != pairs || len(collapsed) != pairs {
		t.Fatalf("lfView dense lengths = view %d, collapsed %d, want %d", len(view), len(collapsed), pairs)
	}
	for i := 1; i < len(collapsed); i++ {
		if collapsed[i] != collapsed[i-1]+1 {
			t.Fatalf("lfView dense collapsed[%d] = %d, want %d", i, collapsed[i], collapsed[i-1]+1)
		}
	}
	// The view copy plus exactly one int per pair. Growing collapsed by append
	// allocates intermediate slices well beyond the final one, so this bound
	// fails if presizing returns.
	if limit := uint64(len(content)) + 8*uint64(pairs) + 1<<12; allocated > limit {
		t.Errorf("lfView allocated %d bytes for %d dense CRLF pairs, want at most %d", allocated, pairs, limit)
	}
}

func TestMutateEOLViewAssertionAllocation(t *testing.T) {
	const pairs = 1 << 19
	content := bytes.Repeat([]byte("\r\n"), pairs)

	var matched int
	allocated := measureAllocatedBytes(func() {
		matched = countAssertionMatches(content, "\r\n\n")
	})
	// The text misses raw content but hits the collapsed view once per two
	// adjacent newlines, which proves the fallback ran and counted rather than
	// failing early.
	if want := pairs / 2; matched != want {
		t.Fatalf("countAssertionMatches matched %d, want %d", matched, want)
	}
	// The fallback builds only the LF view, half this dense file. It omits
	// lfView's collapsed-offset map, which would add four bytes per input byte
	// and exceed this bound.
	if limit := uint64(len(content)); allocated > limit {
		t.Errorf("countAssertionMatches allocated %d bytes for a %d byte CRLF file, want at most %d (view copy only)", allocated, len(content), limit)
	}
}
