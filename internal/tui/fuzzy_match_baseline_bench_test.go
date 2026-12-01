package tui

import (
	"fmt"
	"testing"
)

// Temporary baseline for the file picker matcher that filesearch replaces;
// deleted in step 5 along with fuzzyMatchStrings. The generator duplicates the
// one in internal/filesearch so both benchmarks score the same tree.
func baselineSyntheticPaths(n int) []string {
	dirs := []string{
		"internal/agent", "internal/tui", "internal/tool", "internal/provider",
		"internal/prompt", "internal/config", "internal/output", "internal/history",
		"cmd/steiner", "docs/user", "docs/internals", "scripts",
	}
	stems := []string{
		"model", "view", "update", "handler", "picker", "search", "config",
		"session", "provider", "render", "event", "state", "parse", "scan",
		"index", "cache", "prompt", "token", "history", "notify",
	}
	exts := []string{".go", "_test.go", ".md", ".json"}
	paths := make([]string, n)
	for i := range paths {
		dir := dirs[i%len(dirs)]
		stem := stems[(i/len(dirs))%len(stems)]
		ext := exts[(i/(len(dirs)*len(stems)))%len(exts)]
		paths[i] = fmt.Sprintf("%s/%s_%d%s", dir, stem, i, ext)
	}
	return paths
}

func BenchmarkFuzzyMatchStringsBaseline(b *testing.B) {
	queries := []struct {
		name  string
		query string
	}{
		{"1rune", "m"},
		{"3rune", "mod"},
		{"6rune", "model_"},
	}
	for _, size := range []int{100_000, 500_000} {
		paths := baselineSyntheticPaths(size)
		for _, q := range queries {
			b.Run(fmt.Sprintf("%dk/%s", size/1000, q.name), func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					fuzzyMatchStrings(paths, q.query)
				}
			})
		}
	}
}
