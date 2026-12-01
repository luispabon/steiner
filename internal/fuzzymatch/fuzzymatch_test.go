package fuzzymatch

import (
	"testing"
)

func TestTextRuneLen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		s    string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "model.go", 8},
		{"counts runes not bytes", "café résumé", 11},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			text := NewText(tt.s)
			if got := text.RuneLen(); got != tt.want {
				t.Fatalf("NewText(%q).RuneLen() = %d, want %d", tt.s, got, tt.want)
			}
		})
	}
}

// TestScoreMatchesMatch checks the allocation-free Score path agrees with Match
// on score and ok, including empty and unmatched patterns.
func TestScoreMatchesMatch(t *testing.T) {
	t.Parallel()
	paths := []string{"internal/tui/model.go", "café/naïve.go", "claude-opus-4", "fix login bug", "/review", "café résumé", ""}
	queries := []string{"", "   ", "model", "nav", "resume", "é", "zzz", "login bug", "/rv", "c4"}
	s := GetScratch()
	defer PutScratch(s)
	for _, path := range paths {
		text := NewText(path)
		for _, query := range queries {
			p := NewPattern(query)
			wantScore, _, wantOK := p.Match(path)
			gotScore, gotOK := p.Score(&text, s)
			if gotScore != wantScore || gotOK != wantOK {
				t.Fatalf("Score(%q, %q) = (%d, %v), Match gives (%d, %v)", path, query, gotScore, gotOK, wantScore, wantOK)
			}
		}
	}
}

func TestScoreDoesNotAllocate(t *testing.T) {
	p := NewPattern("model")
	text := NewText("internal/tui/model_1234.go")
	s := GetScratch()
	defer PutScratch(s)
	if allocs := testing.AllocsPerRun(100, func() { p.Score(&text, s) }); allocs != 0 {
		t.Fatalf("Score allocated %v times per call, want 0", allocs)
	}
}
