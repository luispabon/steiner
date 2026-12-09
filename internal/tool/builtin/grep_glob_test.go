package builtin

import (
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/globexpand"
)

func TestCompileGrepFileGlobMatches(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		windows bool
		matches []string
		misses  []string
	}{
		{
			name:    "slashless pattern matches basename at any depth",
			pattern: "*.go",
			matches: []string{"root.go", "pkg/root.go", "pkg/deep/root.go"},
			misses:  []string{"root.md", "pkg/root.md"},
		},
		{
			name:    "slash pattern matches root-relative path only",
			pattern: "*/*.go",
			matches: []string{"pkg/root.go"},
			misses:  []string{"root.go", "pkg/deep/root.go"},
		},
		{
			name:    "slashless brace alternatives match basenames",
			pattern: "{*.go,*.md}",
			matches: []string{"pkg/root.go", "pkg/deep/notes.md"},
			misses:  []string{"pkg/root.txt", "notes.md.bak"},
		},
		{
			name:    "mixed brace alternatives decide per alternative",
			pattern: "{*.go,src/*.md}",
			matches: []string{"deep/root.go", "src/notes.md"},
			misses:  []string{"deep/src/notes.md", "deep/notes.md"},
		},
		{
			name:    "nested braces keep every alternative",
			pattern: "{a,{b,c}}/x.go",
			matches: []string{"a/x.go", "b/x.go", "c/x.go"},
			misses:  []string{"x.go", "d/x.go", "a/deep/x.go"},
		},
		{
			name:    "nested braces mix slashless and path alternatives",
			pattern: "{*.go,{src,test}/*.md}",
			matches: []string{"deep/root.go", "src/notes.md", "test/notes.md"},
			misses:  []string{"deep/notes.md", "deep/src/notes.md"},
		},
		{
			name:    "leading dot slash anchors slashless pattern",
			pattern: "./*.go",
			matches: []string{"root.go"},
			misses:  []string{"pkg/root.go"},
		},
		{
			name:    "leading dot slash anchors path pattern",
			pattern: "./src/*.go",
			matches: []string{"src/main.go"},
			misses:  []string{"pkg/src/main.go", "src/deep/main.go"},
		},
		{
			name:    "leading dot slash with doublestar still spans directories",
			pattern: "./**/*.go",
			matches: []string{"root.go", "pkg/deep/root.go"},
			misses:  []string{"root.md"},
		},
		{
			name:    "leading dot slash inside a brace alternative anchors only that alternative",
			pattern: "{./src/*.go,*.md}",
			matches: []string{"src/main.go", "deep/notes.md"},
			misses:  []string{"deep/src/main.go", "src/deep/main.go", "notes.txt"},
		},
		{
			name:    "leading dot slash inside a slashless brace alternative anchors it",
			pattern: "{./*.go,*.md}",
			matches: []string{"root.go", "deep/notes.md"},
			misses:  []string{"deep/other.go"},
		},
		{
			name:    "leading doublestar matches zero directories",
			pattern: "**/*.go",
			matches: []string{"root.go", "pkg/root.go", "pkg/deep/root.go"},
			misses:  []string{"root.md"},
		},
		{
			name:    "multiple nonadjacent doublestar segments match zero directories",
			pattern: "a/**/b/**/c.go",
			matches: []string{"a/b/c.go", "a/q/b/c.go", "a/b/q/c.go", "a/q/b/r/c.go"},
			misses:  []string{"b/c.go", "a/c.go", "a/q/c.go", "a/q/b/c.md"},
		},
		{
			name:    "leading and inner doublestar segments match zero directories",
			pattern: "**/a/**/b.go",
			matches: []string{"a/b.go", "a/q/b.go", "x/a/b.go", "x/a/q/b.go"},
			misses:  []string{"b.go", "a/b.md"},
		},
		{
			name:    "doublestar attached to a literal is not a directory segment",
			pattern: "foo**/bar.go",
			matches: []string{"foo/bar.go", "fooX/bar.go"},
			misses:  []string{"foobar.go", "bar.go"},
		},
		{
			name:    "dropping a doublestar segment does not create a root marker",
			pattern: "**/./x.go",
			matches: []string{"pkg/./x.go"},
			misses:  []string{"x.go", "pkg/x.go", "pkg/deep/x.go"},
		},
		{
			name:    "middle doublestar matches zero directories",
			pattern: "pkg/**/root.go",
			matches: []string{"pkg/root.go", "pkg/a/root.go", "pkg/a/b/root.go"},
			misses:  []string{"root.go", "other/pkg/root.go"},
		},
		{
			name:    "doublestar with brace alternative",
			pattern: "**/{src,lib}/*.go",
			matches: []string{"src/main.go", "pkg/lib/main.go"},
			misses:  []string{"main.go", "pkg/lib/main.md"},
		},
		{
			name:    "escaped wildcard stays literal",
			pattern: "\\*.go",
			matches: []string{"*.go", "pkg/*.go"},
			misses:  []string{"main.go", "pkg/main.go"},
		},
		{
			name:    "escaped doublestar is not a directory wildcard",
			pattern: "\\*\\*/x.go",
			matches: []string{"**/x.go"},
			misses:  []string{"x.go", "pkg/x.go"},
		},
		{
			name:    "bracket class matches basename at any depth",
			pattern: "[!_]*.go",
			matches: []string{"main.go", "pkg/main.go"},
			misses:  []string{"_main.go", "main.md"},
		},
		{
			name:    "bracket range matches basename at any depth",
			pattern: "file-[0-9].go",
			matches: []string{"file-1.go", "pkg/file-2.go"},
			misses:  []string{"file-x.go", "file-12.go"},
		},
		{
			name:    "doublestar inside a bracket class is not rewritten",
			pattern: "x[**/]y",
			matches: []string{"x*y", "x/y"},
			misses:  []string{"xy", "xzy"},
		},
		{
			name:    "star matches root files and doublestar matches nested files",
			pattern: "*",
			matches: []string{"root.go", "pkg/main.go", "pkg/deep/main.go"},
		},
		{
			name:    "windows backslashes separate segments",
			pattern: `sub\deep\*.go`,
			windows: true,
			matches: []string{"sub/deep/x.go"},
			misses:  []string{"deep/x.go", "sub/deep/x.md", `sub\deep\x.go`},
		},
		{
			name:    "windows separators convert before brace expansion",
			pattern: `a\{b,c}\*.go`,
			windows: true,
			matches: []string{"a/b/x.go", "a/c/x.go"},
			misses:  []string{"a/x.go"},
		},
		{
			name:    "windows separators convert before zero-directory expansion",
			pattern: `sub\**\*.go`,
			windows: true,
			matches: []string{"sub/x.go", "sub/deep/x.go"},
			misses:  []string{"x.go", "other/sub/x.go"},
		},
		{
			name:    "windows separators convert before the root marker is read",
			pattern: `.\src\*.go`,
			windows: true,
			matches: []string{"src/main.go"},
			misses:  []string{"pkg/src/main.go", "src/deep/main.go"},
		},
		{
			name:    "windows backslash is not an escape",
			pattern: `\*.go`,
			windows: true,
			misses:  []string{"*.go", "pkg/*.go", "main.go", "pkg/main.go"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher, err := compileGrepFileGlobFor(tt.pattern, tt.windows)
			if err != nil {
				t.Fatalf("compileGrepFileGlobFor(%q, %v) error: %v", tt.pattern, tt.windows, err)
			}
			if matcher == nil {
				t.Fatalf("compileGrepFileGlobFor(%q, %v) returned nil matcher", tt.pattern, tt.windows)
			}
			for _, path := range tt.matches {
				if !matcher.Match(path) {
					t.Errorf("pattern %q should match %q", tt.pattern, path)
				}
			}
			for _, path := range tt.misses {
				if matcher.Match(path) {
					t.Errorf("pattern %q should not match %q", tt.pattern, path)
				}
			}
		})
	}
}

func TestCompileGrepFileGlobEmptyPattern(t *testing.T) {
	matcher, err := compileGrepFileGlob("")
	if err != nil {
		t.Fatalf("compileGrepFileGlob empty pattern error: %v", err)
	}
	if matcher != nil {
		t.Fatalf("compileGrepFileGlob empty pattern = %v, want nil matcher", matcher)
	}
}

func TestCompileGrepFileGlobInvalidPattern(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
	}{
		{name: "unterminated bracket class", pattern: "["},
		{name: "unterminated range", pattern: "file-[0-"},
		{name: "unterminated bracket after prefix", pattern: "src/["},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher, err := compileGrepFileGlob(tt.pattern)
			if err == nil {
				t.Fatalf("compileGrepFileGlob(%q) error = nil, want invalid glob error", tt.pattern)
			}
			if matcher != nil {
				t.Errorf("compileGrepFileGlob(%q) matcher = %v, want nil", tt.pattern, matcher)
			}
			if !strings.Contains(err.Error(), "invalid glob") {
				t.Errorf("compileGrepFileGlob(%q) error = %q, want it to contain %q", tt.pattern, err, "invalid glob")
			}
		})
	}
}

// TestCompileGrepFileGlobMalformedPatterns pins the brace rule for file_glob: an
// unescaped brace with no counterpart is an error, a brace inside a character
// class or written with a backslash is literal, and a matched empty group
// expands away. gobwas must never compile an unmatched brace, because its
// matcher panics on a path shorter than the pattern text.
func TestCompileGrepFileGlobMalformedPatterns(t *testing.T) {
	tests := []struct {
		name      string
		pattern   string
		windows   bool
		wantErr   bool
		unmatched bool
		matches   []string
		misses    []string
	}{
		{name: "empty group expands away", pattern: "aa{}", matches: []string{"aa"}},
		{name: "escaped open brace is literal", pattern: `a\{b`, matches: []string{"a{b"}, misses: []string{"ab"}},
		{name: "brace in a class is literal", pattern: "[{]x", matches: []string{"{x"}, misses: []string{"x"}},
		{name: "trailing backslash matches nothing", pattern: `\`, misses: []string{"aa", "{x"}},
		{name: "lone open brace", pattern: "{", wantErr: true, unmatched: true},
		{name: "lone close brace", pattern: "}", wantErr: true, unmatched: true},
		{name: "close brace between literals", pattern: "a}b", wantErr: true, unmatched: true},
		{name: "unterminated group", pattern: "{a,", wantErr: true, unmatched: true},
		{name: "open brace after literals", pattern: "aa{", wantErr: true, unmatched: true},
		{name: "open brace then literal", pattern: "a{b", wantErr: true, unmatched: true},
		{name: "closed inner group in an open outer", pattern: "{x{c,d}", wantErr: true, unmatched: true},
		{name: "literal before an unclosed outer group", pattern: "a{x{c,d}", wantErr: true, unmatched: true},
		{name: "closed inner group after an open outer", pattern: "{a{b,c}", wantErr: true, unmatched: true},
		{name: "lone open bracket is a compile error", pattern: "[", wantErr: true},
		{name: "open bracket after a prefix is a compile error", pattern: "a[b", wantErr: true},
		{name: "windows backslash before a brace is a separator", pattern: `a\{b`, windows: true, wantErr: true, unmatched: true},
		{name: "windows separators expand braces", pattern: `a\{b,c}`, windows: true, matches: []string{"a/b", "a/c"}, misses: []string{"a{b"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher, err := compileGrepFileGlobFor(tt.pattern, tt.windows)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "invalid glob") {
					t.Fatalf("compileGrepFileGlobFor(%q, %v) error = %v, want invalid glob error", tt.pattern, tt.windows, err)
				}
				if got := errors.Is(err, globexpand.ErrUnmatchedBrace); got != tt.unmatched {
					t.Errorf("compileGrepFileGlobFor(%q, %v) error = %v, errGlobUnmatchedBrace match = %v, want %v", tt.pattern, tt.windows, err, got, tt.unmatched)
				}
				if tt.unmatched {
					msg := err.Error()
					if tt.windows {
						if !strings.Contains(msg, "[{]") || strings.Contains(msg, `\`) {
							t.Errorf("compileGrepFileGlobFor(%q, windows) error = %q, want character-class brace advice", tt.pattern, msg)
						}
					} else if !strings.Contains(msg, `\{`) || strings.Contains(msg, "[{]") {
						t.Errorf("compileGrepFileGlobFor(%q) error = %q, want backslash escape advice", tt.pattern, msg)
					}
				}
				if matcher != nil {
					t.Errorf("compileGrepFileGlobFor(%q, %v) matcher = %v, want nil", tt.pattern, tt.windows, matcher)
				}
				return
			}
			if err != nil {
				t.Fatalf("compileGrepFileGlobFor(%q, %v) error: %v", tt.pattern, tt.windows, err)
			}
			for _, path := range tt.matches {
				if !matcher.Match(path) {
					t.Errorf("pattern %q should match %q", tt.pattern, path)
				}
			}
			for _, path := range tt.misses {
				if matcher.Match(path) {
					t.Errorf("pattern %q should not match %q", tt.pattern, path)
				}
			}
		})
	}
}

func TestCompileGrepFileGlobExpansionLimit(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
	}{
		{name: "brace expansion", pattern: strings.Repeat("{a,b}", 9)},
		{name: "zero-directory doublestar expansion", pattern: strings.Repeat("**/", 300) + "x.go"},
	}

	atLimit := strings.Repeat("{a,b}", 8)
	if _, err := compileGrepFileGlob(atLimit); err != nil {
		t.Fatalf("compileGrepFileGlob(%q) error = %v, want no error at the expansion limit", atLimit, err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher, err := compileGrepFileGlob(tt.pattern)
			if err == nil {
				t.Fatalf("compileGrepFileGlob(%q) error = nil, want expansion limit error", tt.pattern)
			}
			if matcher != nil {
				t.Errorf("compileGrepFileGlob(%q) matcher = %v, want nil", tt.pattern, matcher)
			}
			if !strings.Contains(err.Error(), "invalid glob") || !strings.Contains(err.Error(), "expands beyond") {
				t.Errorf("compileGrepFileGlob(%q) error = %q, want invalid glob expansion limit error", tt.pattern, err)
			}
		})
	}
}
