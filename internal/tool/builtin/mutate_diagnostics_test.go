package builtin

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizedWhitespaceMatchExists(t *testing.T) {
	tests := []struct {
		name    string
		content string
		old     string
		want    bool
	}{
		{name: "tab vs space", content: "\tindented", old: "    indented", want: true},
		{name: "mixed whitespace", content: "\t  mixed\ttabs", old: "mixed tabs", want: true},
		{name: "different text", content: "alpha beta", old: "gamma delta", want: false},
		{name: "empty old string", content: "alpha beta", old: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizedWhitespaceMatchExists([]byte(tt.content), tt.old)
			if got != tt.want {
				t.Fatalf("normalizedWhitespaceMatchExists(%q, %q) = %v, want %v", tt.content, tt.old, got, tt.want)
			}
		})
	}
}

func TestDiagnosticAnchorCandidates(t *testing.T) {
	t.Run("single line returns trimmed line and field spans", func(t *testing.T) {
		candidates := diagnosticAnchorCandidates("  hello world  ")
		found := false
		for _, c := range candidates {
			if c == "hello world" {
				found = true
			}
		}
		if !found {
			t.Fatalf("candidates %v missing trimmed line", candidates)
		}
	})

	t.Run("multi-line returns candidates per line", func(t *testing.T) {
		candidates := diagnosticAnchorCandidates("alpha beta\ngamma delta")
		hasAlpha := false
		hasGamma := false
		for _, c := range candidates {
			if c == "alpha beta" {
				hasAlpha = true
			}
			if c == "gamma delta" {
				hasGamma = true
			}
		}
		if !hasAlpha || !hasGamma {
			t.Fatalf("candidates %v missing expected lines", candidates)
		}
	})

	t.Run("short tokens filtered", func(t *testing.T) {
		candidates := diagnosticAnchorCandidates("ab cd")
		for _, c := range candidates {
			if len(c) < 4 {
				t.Fatalf("candidate %q is shorter than 4 chars", c)
			}
		}
	})

	t.Run("no duplicates", func(t *testing.T) {
		candidates := diagnosticAnchorCandidates("hello hello hello")
		seen := make(map[string]int)
		for _, c := range candidates {
			seen[c]++
		}
		for c, n := range seen {
			if n > 1 {
				t.Fatalf("duplicate candidate %q appears %d times", c, n)
			}
		}
	})
}

func TestFindDiagnosticAnchor(t *testing.T) {
	t.Run("exact substring found", func(t *testing.T) {
		content := []byte("line one\nline two\nline three\n")
		start, end, lineNum, _, ok := findDiagnosticAnchor(content, "line two")
		if !ok {
			t.Fatal("ok = false, want true")
		}
		if lineNum != 2 {
			t.Fatalf("lineNum = %d, want 2", lineNum)
		}
		if string(content[start:end]) != "line two" {
			t.Fatalf("content[start:end] = %q, want %q", string(content[start:end]), "line two")
		}
	})

	t.Run("longest candidate wins", func(t *testing.T) {
		content := []byte("alpha beta gamma\ndelta\n")
		start, end, lineNum, preview, ok := findDiagnosticAnchor(content, "alpha beta gamma\ndelta")
		if !ok {
			t.Fatal("ok = false, want true")
		}
		// Candidates derived from "alpha beta gamma\ndelta" are "alpha beta
		// gamma", "alpha beta", "beta gamma", and "delta"; the longest ("alpha
		// beta gamma") must win over the shorter word-span and line candidates.
		wantPreview := "alpha beta gamma"
		if preview != wantPreview {
			t.Fatalf("preview = %q, want %q", preview, wantPreview)
		}
		if start != 0 || end != len(wantPreview) {
			t.Fatalf("start,end = %d,%d, want 0,%d", start, end, len(wantPreview))
		}
		if lineNum != 1 {
			t.Fatalf("lineNum = %d, want 1", lineNum)
		}
	})

	t.Run("no match returns ok=false", func(t *testing.T) {
		content := []byte("hello world\n")
		_, _, _, _, ok := findDiagnosticAnchor(content, "zzz qqq rrr")
		if ok {
			t.Fatal("ok = true, want false")
		}
	})
}

func TestExtractNormalizedMatch(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		old         string
		wantText    string
		wantLineNum int
		wantOk      bool
	}{
		{
			name:        "single-line tab vs space match",
			content:     "\tindented line\n",
			old:         "    indented line",
			wantText:    "\tindented line",
			wantLineNum: 1,
			wantOk:      true,
		},
		{
			name:        "multi-line match",
			content:     "header\n\talpha\n\tbeta\nfooter\n",
			old:         "    alpha\n    beta",
			wantText:    "\talpha\n\tbeta",
			wantLineNum: 2,
			wantOk:      true,
		},
		{
			name:    "no match returns ok=false",
			content: "hello world\n",
			old:     "goodbye world",
			wantOk:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matchedText, lineNum, ok := extractNormalizedMatch([]byte(tt.content), tt.old)
			if ok != tt.wantOk {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOk)
			}
			if !ok {
				return
			}
			if matchedText != tt.wantText {
				t.Fatalf("matchedText = %q, want %q", matchedText, tt.wantText)
			}
			if lineNum != tt.wantLineNum {
				t.Fatalf("lineNum = %d, want %d", lineNum, tt.wantLineNum)
			}
		})
	}
}

func TestBuildNoMatchDiagnostics(t *testing.T) {
	const absPath = "/tmp/work/note.txt"
	t.Run("line prefix hint requires every nonblank line", func(t *testing.T) {
		for _, tc := range []struct {
			name, old string
			want      bool
		}{
			{"all prefixed", "     1│alpha\n     2│beta", true},
			{"one unprefixed", "     1│alpha\nbeta", false},
			{"blank line ignored", "1│alpha\n  \n2|beta", true},
			{"blank only", "  \n\t", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out := buildNoMatchDiagnostics("edit", []byte("unrelated source\n"), tc.old, absPath)
				got := strings.Contains(out, "old_string contains read line-number prefixes; remove them")
				if got != tc.want {
					t.Fatalf("hint = %v, want %v; output=%q", got, tc.want, out)
				}
			})
		}
	})

	t.Run("no anchor found", func(t *testing.T) {
		content := []byte("hello world\n")
		out := buildNoMatchDiagnostics("edit", content, "nonexistent text", absPath)
		if !strings.Contains(out, "edit: no match for old_string") {
			t.Fatalf("output = %q, want no-match prefix", out)
		}
		if !strings.Contains(out, absPath) {
			t.Fatalf("output = %q, want absolute path %q in header", out, absPath)
		}
		if !strings.HasPrefix(strings.SplitN(out, "\n", 2)[0], "edit: no match for old_string in "+absPath) {
			t.Fatalf("first line of output must be the abs-path header, got %q", out)
		}
		if !strings.Contains(out, "no nearby exact anchor found") {
			t.Fatalf("output = %q, want anchor diagnostic", out)
		}
		if !strings.Contains(out, "suggestion: reread a slightly wider region") {
			t.Fatalf("output = %q, want reread suggestion", out)
		}
	})

	t.Run("whitespace mismatch", func(t *testing.T) {
		content := []byte("alpha beta\n")
		out := buildNoMatchDiagnostics("edit", content, "alpha   beta", absPath)
		if !strings.Contains(out, absPath) {
			t.Fatalf("output = %q, want absolute path %q", out, absPath)
		}
		if !strings.Contains(out, "normalized whitespace match exists") {
			t.Fatalf("output = %q, want whitespace diagnostic", out)
		}
		if !strings.Contains(out, "nearest anchor at line 1") {
			t.Fatalf("output = %q, want anchor diagnostic", out)
		}
		if !strings.Contains(out, "context:") {
			t.Fatalf("output = %q, want context preview", out)
		}
		if !strings.Contains(out, "retry with old_string set to the file text shown above") {
			t.Fatalf("output = %q, want whitespace-specific suggestion", out)
		}
	})

	t.Run("tab vs space with retry suggestion", func(t *testing.T) {
		content := []byte("check:\n\tgo test ./...\n\tgo vet ./...\n")
		out := buildNoMatchDiagnostics("edit", content, "check:\n    go test ./...\n    go vet ./...\n", absPath)
		if !strings.Contains(out, absPath) {
			t.Fatalf("output = %q, want absolute path %q", out, absPath)
		}
		if !strings.Contains(out, "normalized whitespace match exists") {
			t.Fatalf("output = %q, want whitespace diagnostic", out)
		}
		if !strings.Contains(out, "nearest anchor at line") {
			t.Fatalf("output = %q, want anchor diagnostic", out)
		}
		if !strings.Contains(out, "retry with old_string set to the file text shown above") {
			t.Fatalf("output = %q, want retry suggestion", out)
		}
	})

	t.Run("line-ending note follows the dominant ending", func(t *testing.T) {
		const required = "file uses CRLF line endings; old_string was also compared with line endings normalised"
		const mixed = "file mixes CRLF and LF line endings; old_string was also compared with line endings normalised"
		for _, tc := range []struct {
			name         string
			content      string
			wantRequired bool
		}{
			{"pure CRLF file", "alpha\r\nbeta\r\n", true},
			{"CRLF-dominant mixed file", "alpha\r\nbeta\r\nnote\n", true},
			{"CRLF and LF tie is mixed", "alpha\r\nnote\n", false},
			{"LF-dominant mixed file", "alpha\nbeta\ngamma\r\n", false},
			{"LF-only file", "alpha\nbeta\n", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out := buildNoMatchDiagnostics("edit", []byte(tc.content), "alpha\nzzz\n", absPath)
				if has := strings.Contains(out, required); has != tc.wantRequired {
					t.Fatalf("required CRLF note = %v, want %v; output=%q", has, tc.wantRequired, out)
				}
				wantMixed := !tc.wantRequired && strings.Contains(tc.content, "\r\n")
				if has := strings.Contains(out, mixed); has != wantMixed {
					t.Fatalf("mixed note = %v, want %v; output=%q", has, wantMixed, out)
				}
			})
		}
	})

	t.Run("no line-ending note without a CRLF file or a line break in old_string", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			content []byte
			old     string
		}{
			{"CRLF file single-line old_string", []byte("alpha\r\nbeta\r\n"), "zzz"},
			{"LF file multiline old_string", []byte("alpha\nbeta\n"), "alpha\nzzz\n"},
			{"LF file single-line old_string", []byte("alpha\nbeta\n"), "zzz"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out := buildNoMatchDiagnostics("edit", tc.content, tc.old, absPath)
				if strings.Contains(out, "file uses CRLF line endings") || strings.Contains(out, "file mixes CRLF and LF line endings") {
					t.Fatalf("output = %q, want no line-ending fallback note", out)
				}
			})
		}
	})

	t.Run("kept exact match is not reported as a normalised comparison", func(t *testing.T) {
		content := []byte("alpha\r\nbeta\r\n")
		out := buildNoMatchDiagnostics("edit", content, "alpha\r\nbeta", absPath)
		if strings.Contains(out, "file uses CRLF line endings") {
			t.Fatalf("output = %q, want no CRLF fallback note when an exact match was kept", out)
		}
	})

	t.Run("trailing CR hint only when every occurrence splits a CRLF pair", func(t *testing.T) {
		const hint = "old_string ends with \\r that is part of a \\r\\n line ending in the file; include the \\n or drop the \\r"
		for _, tc := range []struct {
			name    string
			content string
			old     string
			want    bool
		}{
			{"CRLF file", "a\r\nb", "a\r", true},
			{"mixed file where every occurrence precedes a newline", "a\r\nb\na\r\n", "a\r", true},
			{"an occurrence without a following newline survives the exact tier", "a\rb", "a\r", false},
			{"old_string does not end with CR", "a\r\nb", "a", false},
			{"no CRLF in the file", "alpha\nbeta\n", "alpha\r", false},
			{"lone CR file", "a\rb\rc", "b\r", false},
			{"old_string never occurs raw", "x\r\ny\r\n", "x\ny\r", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				content := []byte(tc.content)
				if got := crlfSplitNote("edit", content, tc.old) != ""; got != tc.want {
					t.Fatalf("crlfSplitNote(%q, %q) = %v, want %v", tc.content, tc.old, got, tc.want)
				}
				out := buildNoMatchDiagnostics("edit", content, tc.old, absPath)
				if got := strings.Contains(out, hint); got != tc.want {
					t.Fatalf("output contains trailing CR hint = %v, want %v; output=%q", got, tc.want, out)
				}
			})
		}
	})

	t.Run("trailing CR hint leaves the reason and the crlf flag alone", func(t *testing.T) {
		content := []byte("a\r\nb")
		if crlfFallbackAttempted(content, "a\r") {
			t.Fatal("crlfFallbackAttempted = true for a trailing-CR old_string, want false")
		}
		out := buildNoMatchDiagnostics("edit", content, "a\r", absPath)
		if strings.Contains(out, "line endings normalised") {
			t.Fatalf("output = %q, want no CRLF fallback note without a newline in old_string", out)
		}
		if got := classifyMutateError(errors.New(out)); got != ReasonNoMatch {
			t.Fatalf("classifyMutateError = %q, want %q; output=%q", got, ReasonNoMatch, out)
		}
	})
}

func TestBuildAmbiguousDiagnostics(t *testing.T) {
	const absPath = "/tmp/work/note.txt"
	t.Run("shows occurrence count and context", func(t *testing.T) {
		content := []byte("hello\nworld\nhello\nworld\nhello\n")
		out := buildAmbiguousDiagnostics("edit", content, findMutateMatches(content, "hello"), absPath)
		if !strings.Contains(out, "ambiguous match") {
			t.Fatalf("output = %q, want ambiguous match", out)
		}
		if !strings.Contains(out, absPath) {
			t.Fatalf("output = %q, want absolute path %q in header", out, absPath)
		}
		if !strings.HasPrefix(strings.SplitN(out, "\n", 2)[0], "edit: ambiguous match for old_string in "+absPath+" (found 3 occurrences)") {
			t.Fatalf("first line of output must be the abs-path header, got %q", out)
		}
		if !strings.Contains(out, "3 occurrences") {
			t.Fatalf("output = %q, want 3 occurrences", out)
		}
		if !strings.Contains(out, "closest occurrence at line") {
			t.Fatalf("output = %q, want closest occurrence at line", out)
		}
		if !strings.Contains(out, "context:") {
			t.Fatalf("output = %q, want context preview", out)
		}
	})

	t.Run("two occurrences", func(t *testing.T) {
		content := []byte("hello\nhello\nworld\n")
		out := buildAmbiguousDiagnostics("edit", content, findMutateMatches(content, "hello"), absPath)
		if !strings.Contains(out, "ambiguous match for old_string") {
			t.Fatalf("output = %q, want ambiguous match message", out)
		}
		if !strings.Contains(out, absPath) {
			t.Fatalf("output = %q, want absolute path %q", out, absPath)
		}
		if !strings.Contains(out, "2 occurrences") {
			t.Fatalf("output = %q, want occurrence count", out)
		}
	})

	t.Run("LF-tier match reports the mapped raw span", func(t *testing.T) {
		content := []byte("a\r\nb\r\na\r\nb\r\n")
		matches := findMutateMatches(content, "a\nb\n")
		if len(matches) != 2 {
			t.Fatalf("matches = %v, want two LF-tier matches", matches)
		}
		out := buildAmbiguousDiagnostics("edit", content, matches, absPath)
		if !strings.Contains(out, "found 2 occurrences") {
			t.Fatalf("output = %q, want the tiered occurrence count", out)
		}
		if !strings.Contains(out, "closest occurrence at line 1, bytes 1-6") {
			t.Fatalf("output = %q, want the first kept raw span", out)
		}
		if !strings.Contains(out, "context:") {
			t.Fatalf("output = %q, want context preview", out)
		}
	})

	t.Run("multiline raw anchor on a blank line keeps numbering and the blank line", func(t *testing.T) {
		content := []byte("p\r\n\r\nq\r\n\r\nq\r\n")
		matches := findMutateMatches(content, "\nq")
		if len(matches) != 2 {
			t.Fatalf("matches = %v, want two LF-tier matches", matches)
		}
		out := buildAmbiguousDiagnostics("edit", content, matches, absPath)
		if strings.Contains(out, "\r") {
			t.Fatalf("output = %q, want no raw CR injected into the preview", out)
		}
		// The match starts on an empty line, so the highlighted line is truly
		// blank; the raw CR/LF span must not leak into the numbered context.
		if !strings.Contains(out, "edit: context:\n     1 | p\n>    2 | \n     3 | q\nedit: suggestion:") {
			t.Fatalf("output = %q, want one numbered line per context line", out)
		}
	})
}

func TestLineNumberAt(t *testing.T) {
	content := []byte("line one\nline two\nline three\n")
	tests := []struct {
		offset   int
		wantLine int
	}{
		{0, 1},
		{8, 1},  // at the '\n'
		{9, 2},  // start of line two
		{17, 2}, // at the second '\n'
		{18, 3}, // start of line three
	}
	for _, tt := range tests {
		got := lineNumberAt(content, tt.offset)
		if got != tt.wantLine {
			t.Errorf("lineNumberAt(content, %d) = %d, want %d", tt.offset, got, tt.wantLine)
		}
	}
}

func TestTruncatePreviewLine(t *testing.T) {
	tests := []struct {
		s     string
		limit int
		want  string
	}{
		{"hello", 10, "hello"},
		{"hello world", 8, "hello..."},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"hello", 0, "hello"},
	}
	for _, tt := range tests {
		got := truncatePreviewLine(tt.s, tt.limit)
		if got != tt.want {
			t.Errorf("truncatePreviewLine(%q, %d) = %q, want %q", tt.s, tt.limit, got, tt.want)
		}
	}
}

func TestPreviewContext(t *testing.T) {
	content := []byte("line one\nline two\nline three\n")

	t.Run("middle line highlighted", func(t *testing.T) {
		lines := previewContext(content, 2, "line two")
		found := false
		for _, l := range lines {
			if strings.Contains(l, "> ") && strings.Contains(l, "line two") {
				found = true
			}
		}
		if !found {
			t.Fatalf("previewContext lines %v missing highlighted line two", lines)
		}
	})

	t.Run("returns surrounding context", func(t *testing.T) {
		lines := previewContext(content, 2, "line two")
		if len(lines) < 2 {
			t.Fatalf("previewContext returned %d lines, want at least 2", len(lines))
		}
	})
}

func TestIsStructuralOnlyCandidate(t *testing.T) {
	tests := []struct {
		name      string
		candidate string
		want      bool
	}{
		{name: "bare key with colon", candidate: "constraints:", want: true},
		{name: "bare key with colon spacing", candidate: "steps:", want: true},
		{name: "only punctuation", candidate: "####", want: true},
		{name: "only dashes", candidate: "---", want: true},
		{name: "text with colon not bare", candidate: "func Foo():", want: false},
		{name: "word with content", candidate: "return error", want: false},
		{name: "two word span", candidate: "return err", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isStructuralOnlyCandidate(tt.candidate)
			if got != tt.want {
				t.Fatalf("isStructuralOnlyCandidate(%q) = %v, want %v", tt.candidate, got, tt.want)
			}
		})
	}
}

func TestFindDiagnosticAnchorHeadlineRepro(t *testing.T) {
	t.Run("rejects overly common structural token", func(t *testing.T) {
		content := []byte(
			"step one\nconstraints:\n  required: true\n\n" +
				"step two\nconstraints:\n  required: false\n\n" +
				"step three\nconstraints:\n  required: true\n\n" +
				"step four\nconstraints:\n  actions: something\n",
		)
		oldText := "constraints:\n  actions: modified\nnonexistent marker"

		_, _, _, _, ok := findDiagnosticAnchor(content, oldText)
		if ok {
			t.Fatal("ok = true, want false (no distinctive candidates, constraints: occurs 4 times)")
		}
	})

	t.Run("fallback to no anchor when old_string only has overly common fragments", func(t *testing.T) {
		content := []byte(
			"constraints:\n  item1\nconstraints:\n  item2\n" +
				"constraints:\n  item3\nconstraints:\n  item4\n" +
				"constraints:\n  item5\n",
		)
		oldText := "constraints:"

		_, _, _, _, ok := findDiagnosticAnchor(content, oldText)
		if ok {
			t.Fatal("ok = true, want false (constraints: occurs > 3 times)")
		}
	})
}

func TestFindDiagnosticAnchorDistinctiveness(t *testing.T) {
	t.Run("prefers less frequent candidate", func(t *testing.T) {
		content := []byte(
			"common word\ncommon word\ncommon word\ncommon word\n" +
				"unique phrase here\n",
		)
		oldText := "unique phrase\nmore context"

		_, _, lineNum, preview, ok := findDiagnosticAnchor(content, oldText)
		if !ok {
			t.Fatal("ok = false, want true")
		}
		if lineNum != 5 {
			t.Fatalf("lineNum = %d, want 5 (distinctive candidate)", lineNum)
		}
		if !strings.Contains(preview, "unique") {
			t.Fatalf("preview %q should contain 'unique'", preview)
		}
	})

	t.Run("rejects candidates exceeding threshold", func(t *testing.T) {
		content := []byte(
			"error case\nerror case\nerror case\nerror case\n" +
				"distinctive marker\n",
		)
		oldText := "error case"

		_, _, _, _, ok := findDiagnosticAnchor(content, oldText)
		if ok {
			t.Fatal("ok = true, want false (error case occurs 4 times, > 3 threshold)")
		}
	})

	t.Run("accepts candidates at threshold", func(t *testing.T) {
		content := []byte(
			"exact match\nexact match\nexact match\n" +
				"unique marker\n",
		)
		oldText := "exact match"

		_, _, lineNum, _, ok := findDiagnosticAnchor(content, oldText)
		if !ok {
			t.Fatal("ok = false, want true (exact match occurs 3 times, within threshold)")
		}
		if lineNum < 1 || lineNum > 3 {
			t.Fatalf("lineNum = %d, want 1-3", lineNum)
		}
	})
}

func TestFindDiagnosticAnchorClusterTiebreaker(t *testing.T) {
	t.Run("cluster score breaks tie when candidates have same count and length", func(t *testing.T) {
		// Construct content with isolated candidate FIRST (lowest byte offset),
		// then clustered pair far away (>300 bytes). All candidates are 15 chars, count=1.
		// Without cluster scoring, index-order tiebreak would pick the first candidate ("fruit solo here").
		// With cluster scoring, cluster score=0 for "fruit" should lose to cluster score=1 for "alpha"/"gamma".
		fillerLines := make([]string, 0, 25)
		for i := 0; i < 25; i++ {
			fillerLines = append(fillerLines, "filler line "+strings.Repeat("X", i%3+1))
		}
		content := []byte(
			"fruit solo here\n" +
				strings.Join(fillerLines, "\n") + "\n" +
				"alpha test data\n" +
				"gamma test here\n",
		)
		// oldText produces three 15-char candidates (all count=1):
		// "fruit solo here" (isolated, appears first at byte offset 0 → lowest idx)
		// "alpha test data" (appears later, within 300 bytes of "gamma test here")
		// "gamma test here" (appears later, within 300 bytes of "alpha test data")
		oldText := "fruit solo here\nalpha test data\ngamma test here"

		start, end, lineNum, preview, ok := findDiagnosticAnchor(content, oldText)
		if !ok {
			t.Fatal("ok = false, want true")
		}

		// All three candidates: count=1, length=15.
		// Scoring order: count (tie) → cluster → length (tie) → idx (tie-breaker last).
		// "fruit solo here": cluster=0 (isolated, no other oldText-candidates within 300 bytes)
		// "alpha test data": cluster=1 (sees "gamma test here" nearby)
		// "gamma test here": cluster=1 (sees "alpha test data" nearby)
		// Despite "fruit" having the lowest idx, cluster score (1 > 0) should win.
		// Assert winner is NOT "fruit" at line 1, but one of the later clustered ones.
		if lineNum == 1 && preview == "fruit solo here" {
			t.Fatalf("lineNum=1, preview='fruit solo here': cluster tiebreaker did not override index order (cluster score should have won)")
		}
		if string(content[start:end]) != preview {
			t.Fatalf("content[start:end] = %q, want %q", string(content[start:end]), preview)
		}
	})
}

func TestBuildNoMatchDiagnosticsWithFragment(t *testing.T) {
	const absPath = "/tmp/work/test.yaml"

	t.Run("diagnostic output includes matched fragment", func(t *testing.T) {
		content := []byte(
			"first constraint\ndetailed step here\nlast constraint\n",
		)
		oldText := "detailed step\nmore content"

		out := buildNoMatchDiagnostics("edit", content, oldText, absPath)
		if !strings.Contains(out, "nearest anchor at line") {
			t.Fatalf("output %q should contain anchor location", out)
		}
		if !strings.Contains(out, "matched fragment") {
			t.Fatalf("output %q should mention matched fragment", out)
		}
		if !strings.Contains(out, `"detailed step"`) {
			t.Fatalf("output %q should contain quoted fragment", out)
		}
	})

	t.Run("low confidence case outputs no nearby exact anchor found", func(t *testing.T) {
		content := []byte(
			"common token\ncommon token\ncommon token\ncommon token\n" +
				"common token\n",
		)
		oldText := "common token"

		out := buildNoMatchDiagnostics("edit", content, oldText, absPath)
		if !strings.Contains(out, "no nearby exact anchor found") {
			t.Fatalf("output %q should contain fallback message", out)
		}
		if strings.Contains(out, "nearest anchor at line") {
			t.Fatalf("output %q should NOT contain anchor location (low confidence)", out)
		}
	})

	t.Run("distinctive anchor appears with fragment name", func(t *testing.T) {
		content := []byte(
			"some context\n" +
				"unique function signature\n" +
				"more context\n",
		)
		oldText := "unique function\nother stuff"

		out := buildNoMatchDiagnostics("edit", content, oldText, absPath)
		if !strings.Contains(out, "nearest anchor at line 2") {
			t.Fatalf("output %q should anchor at line 2", out)
		}
		if !strings.Contains(out, `matched fragment "unique function"`) {
			t.Fatalf("output %q should show matched fragment with quotes", out)
		}
	})
}

func TestClassifyWhitespaceMismatch(t *testing.T) {
	tests := []struct {
		name          string
		oldText       string
		matchedRegion string
		wantKind      string
		wantContains  string
	}{
		{
			name:          "uniform indentation shift",
			oldText:       "\t\tfoo\n\t\tbar",
			matchedRegion: "\t\t\tfoo\n\t\t\tbar",
			wantKind:      "leading-indentation-uniform",
			wantContains:  "shifted uniformly",
		},
		{
			name:          "non-uniform indentation shift",
			oldText:       "\t\tfoo\n\t\tbar",
			matchedRegion: "\t\tfoo\n\t\t\tbar",
			wantKind:      "leading-indentation-nonuniform",
			wantContains:  "shifted non-uniformly",
		},
		{
			name:          "blank line count differs",
			oldText:       "a := 1\n\n\nb := 2",
			matchedRegion: "a := 1\n\nb := 2",
			wantKind:      "blank-line-count",
			wantContains:  "old_string has 2 blank lines where the file has 1",
		},
		{
			name:          "internal whitespace differs",
			oldText:       "a  :=  1",
			matchedRegion: "a := 1",
			wantKind:      "internal-whitespace",
			wantContains:  "spacing within them",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, details := classifyWhitespaceMismatch(tt.oldText, tt.matchedRegion)
			if kind != tt.wantKind {
				t.Fatalf("classifyWhitespaceMismatch(%q, %q) kind = %q, want %q", tt.oldText, tt.matchedRegion, kind, tt.wantKind)
			}
			if !strings.Contains(details, tt.wantContains) {
				t.Fatalf("details = %q, want substring %q", details, tt.wantContains)
			}
		})
	}
}

// TestClassifyWhitespaceMismatchNoFalseIndentation guards the bug where a
// blank-line-count difference (same non-blank line count, different total
// line count) fell through to the indentation branch and reported a
// nonsensical "shifted uniformly: 0" instead of naming the real difference.
func TestClassifyWhitespaceMismatchNoFalseIndentation(t *testing.T) {
	kind, details := classifyWhitespaceMismatch("a := 1\n\n\nb := 2", "a := 1\n\nb := 2")
	if kind != "blank-line-count" {
		t.Fatalf("kind = %q, want blank-line-count (got details %q)", kind, details)
	}
	if strings.Contains(details, "uniformly: 0") {
		t.Fatalf("details = %q, must not report a false zero-shift indentation delta", details)
	}
}

func TestMutateNoMatchDiagnosticNamesWhitespaceKind(t *testing.T) {
	absPath := "/tmp/note.txt"

	tests := []struct {
		name         string
		content      string
		oldText      string
		wantContains string
	}{
		{
			name:         "uniform indentation shift",
			content:      "func f() {\n\t\t\tfoo()\n\t\t\tbar()\n}\n",
			oldText:      "\t\tfoo()\n\t\tbar()",
			wantContains: "shifted uniformly",
		},
		{
			name:         "non-uniform indentation shift",
			content:      "func f() {\n\tfoo()\n\t\tbar()\n}\n",
			oldText:      "\tfoo()\n\tbar()",
			wantContains: "shifted non-uniformly",
		},
		{
			name:         "blank line count differs",
			content:      "a := 1\n\nb := 2\n",
			oldText:      "a := 1\n\n\nb := 2",
			wantContains: "blank lines",
		},
		{
			name:         "internal whitespace differs",
			content:      "a := 1\n",
			oldText:      "a  :=  1",
			wantContains: "spacing within them",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := buildNoMatchDiagnostics("edit", []byte(tt.content), tt.oldText, absPath)
			if !strings.Contains(out, tt.wantContains) {
				t.Fatalf("output %q missing %q", out, tt.wantContains)
			}
		})
	}
}
