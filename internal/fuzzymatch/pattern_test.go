package fuzzymatch

import (
	"slices"
	"strings"
	"testing"
)

func TestNewPatternKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{"blank", "   ", ""},
		{"trimmed and lowercased", "  Model  ", "model"},
		{"normalized", "Résumé", "resume"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := NewPattern(tt.query)
			if got := p.Key(); got != tt.want {
				t.Fatalf("NewPattern(%q).Key() = %q, want %q", tt.query, got, tt.want)
			}
			if got, want := p.Empty(), tt.want == ""; got != want {
				t.Fatalf("NewPattern(%q).Empty() = %v, want %v", tt.query, got, want)
			}
		})
	}
}

func TestNewPatternCapsQuery(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 300) + "zz"
	p := NewPattern(long)
	if got, want := p.Key(), strings.Repeat("a", maxQueryRunes); got != want {
		t.Fatalf("Key() has %d runes, want the first %d", len([]rune(got)), maxQueryRunes)
	}

	text := strings.Repeat("a", 300) + ".go"
	got := Positions(text, long)
	want := Positions(text, strings.Repeat("a", maxQueryRunes))
	if len(got) == 0 || !slices.Equal(got, want) {
		t.Fatalf("capped Positions = %v, want the 256-rune query's %v", got, want)
	}
}

func TestPatternMatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		text      string
		query     string
		wantOK    bool
		wantScore int
		wantPos   []int
	}{
		{"model id", "claude-opus-4", "opus", true, 104, []int{7, 8, 9, 10}},
		{"model id initials", "claude-opus-4", "c4", true, 45, []int{0, 12}},
		{"session title", "fix login bug", "flb", true, 70, []int{0, 4, 10}},
		{"session title phrase", "fix login bug", "login bug", true, 224, []int{4, 5, 6, 7, 8, 9, 10, 11, 12}},
		{"slash command", "/review", "rev", true, 84, []int{1, 2, 3}},
		{"slash command with slash", "/review", "/rv", true, 72, []int{0, 1, 3}},
		{"non-ascii byte offsets", "café résumé", "resume", true, 152, []int{6, 7, 9, 10, 11, 12}},
		{"non-ascii partial", "café résumé", "rs", true, 45, []int{6, 9}},
		{"non-ascii query is normalized", "café résumé", "é", true, 16, []int{12}},
		{"case insensitive", "Café/Naïve.go", "NAV", true, 72, []int{6, 7, 10}},
		{"query is trimmed", "internal/tui/model.go", "  model  ", true, 134, []int{13, 14, 15, 16, 17}},
		{"no match", "internal/tui/model.go", "zzz", false, 0, nil},
		{"empty query matches with no positions", "claude-opus-4", "", true, 0, nil},
		{"whitespace query matches with no positions", "claude-opus-4", "   ", true, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			score, pos, ok := NewPattern(tt.query).Match(tt.text)
			if ok != tt.wantOK || score != tt.wantScore || !slices.Equal(pos, tt.wantPos) {
				t.Fatalf("Match(%q, %q) = (%d, %v, %v), want (%d, %v, %v)",
					tt.text, tt.query, score, pos, ok, tt.wantScore, tt.wantPos, tt.wantOK)
			}
		})
	}
}

func TestPositions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		text  string
		query string
		want  []int
	}{
		{"ascii", "internal/tui/model.go", "model", []int{13, 14, 15, 16, 17}},
		{"non-ascii byte offsets", "café/naïve.go", "nav", []int{6, 7, 10}},
		{"scattered", "docs/user/interactive.md", "uia", []int{5, 10, 15}},
		{"session title", "fix login bug", "login bug", []int{4, 5, 6, 7, 8, 9, 10, 11, 12}},
		{"slash command", "/review", "rev", []int{1, 2, 3}},
		{"non-ascii phrase", "café résumé", "resume", []int{6, 7, 9, 10, 11, 12}},
		{"empty query", "internal/tui/model.go", "", nil},
		{"whitespace query", "internal/tui/model.go", "   ", nil},
		{"no match", "internal/tui/model.go", "zzz", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Positions(tt.text, tt.query)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Positions(%q, %q) = %v, want %v", tt.text, tt.query, got, tt.want)
			}
		})
	}
}
