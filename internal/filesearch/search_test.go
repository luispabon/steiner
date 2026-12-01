package filesearch

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode"
)

func makeItems(paths []string) []Item {
	items := make([]Item, len(paths))
	for i, path := range paths {
		items[i] = NewItem(path)
	}
	return items
}

func mustSearch(t *testing.T, searcher *Searcher, req Request) Result {
	t.Helper()
	res, err := searcher.Search(context.Background(), req)
	if err != nil {
		t.Fatalf("Search(%q): %v", req.Query, err)
	}
	return res
}

func resultPaths(items []Item, res Result) []string {
	paths := make([]string, len(res.Matches))
	for i, match := range res.Matches {
		paths[i] = items[match.Index].Path
	}
	return paths
}

// syntheticPaths returns n deterministic, unique, slash-separated paths that
// resemble this repository's tree. Benchmarks and cache tests share it.
func syntheticPaths(n int) []string {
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

var repoPaths = []string{
	"AGENTS.md",
	"README.md",
	"go.mod",
	"go.sum",
	"cmd/steiner/main.go",
	"docs/picker-notes.md",
	"internal/filesearch/search.go",
	"internal/tool/file_policy.go",
	"internal/tui/",
	"internal/tui/file_list.go",
	"internal/tui/file_picker.go",
	"internal/tui/fuzzy_match.go",
	"internal/tui/model.go",
}

func TestSearchRankingRepoPaths(t *testing.T) {
	t.Parallel()
	items := makeItems(repoPaths)
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{"abbreviated directory and name", "tuimod", "internal/tui/model.go"},
		{"abbreviated basename", "fpk", "internal/tui/file_picker.go"},
		{"uppercase is case insensitive", "AGENTS", "AGENTS.md"},
		{"readme", "readme", "README.md"},
		{"exact file name", "go.mod", "go.mod"},
		{"directory query", "tui/", "internal/tui/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 7, Query: tt.query, Limit: 500})
			if res.Gen != 7 || res.Query != tt.query {
				t.Fatalf("result metadata = {Gen:%d Query:%q}, want {Gen:7 Query:%q}", res.Gen, res.Query, tt.query)
			}
			if len(res.Matches) == 0 {
				t.Fatalf("query %q matched nothing", tt.query)
			}
			if got := items[res.Matches[0].Index].Path; got != tt.want {
				t.Fatalf("query %q top match = %q, want %q", tt.query, got, tt.want)
			}
		})
	}
}

// TestSearchRankingAbbreviatedPath ports
// TestFilePickerOverlay_FuzzyQueryRanksAbbreviatedPathMatches. The old matcher
// scored both internal files identically and kept fixture order through a
// stable sort; fzf scores internal/tool/file_policy.go six points above
// internal/tui/file_picker.go, so that expectation cannot hold.
func TestSearchRankingAbbreviatedPath(t *testing.T) {
	t.Parallel()
	paths := []string{
		"internal/tui/file_picker.go",
		"internal/tool/file_policy.go",
		"docs/picker-notes.md",
	}
	items := makeItems(paths)
	res := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: "ifpg", Limit: 500})
	want := []string{"internal/tool/file_policy.go", "internal/tui/file_picker.go"}
	if got := resultPaths(items, res); !slices.Equal(got, want) {
		t.Fatalf("matches = %v, want %v", got, want)
	}
}

func TestSearchRankOrder(t *testing.T) {
	t.Parallel()
	paths := []string{"dir/a/x.go", "dir/b/x.go"}
	items := makeItems(paths)

	plain := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: "xgo", Limit: 10})
	if len(plain.Matches) != 2 {
		t.Fatalf("matches = %d, want 2", len(plain.Matches))
	}
	if plain.Matches[0].Score != plain.Matches[1].Score {
		t.Fatalf("fixture scores differ: %d vs %d", plain.Matches[0].Score, plain.Matches[1].Score)
	}
	// Equal score, equal rune length: index order.
	if got := resultPaths(items, plain); !slices.Equal(got, paths) {
		t.Fatalf("tie order = %v, want %v", got, paths)
	}

	boosted := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: "xgo", Limit: 10, Boost: map[string]int{"dir/b/x.go": 0}})
	if got := resultPaths(items, boosted); !slices.Equal(got, []string{"dir/b/x.go", "dir/a/x.go"}) {
		t.Fatalf("boosted tie order = %v, want dir/b/x.go first", got)
	}

	// A boost never outranks a better score.
	paths = []string{"cmd/steiner/main.go", "docs/picker-notes.md"}
	items = makeItems(paths)
	res := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: "s", Limit: 10, Boost: map[string]int{"docs/picker-notes.md": 0}})
	if got := resultPaths(items, res); len(got) != 2 || got[0] != "cmd/steiner/main.go" {
		t.Fatalf("score must dominate boost, got %v", got)
	}
}

func TestSearchBoostEmptyQuery(t *testing.T) {
	t.Parallel()
	items := makeItems([]string{"a.go", "b.go", "c.go", "d.go"})

	res := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Limit: 3, Boost: map[string]int{"c.go": 0, "a.go": 1}})
	if got, want := resultPaths(items, res), []string{"c.go", "a.go", "b.go"}; !slices.Equal(got, want) {
		t.Fatalf("boosted empty query = %v, want %v", got, want)
	}
	if res.Total != 4 {
		t.Fatalf("Total = %d, want 4", res.Total)
	}

	// Boosted paths missing from the snapshot are ignored.
	res = mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Limit: 10, Boost: map[string]int{"missing.go": 0}})
	if got, want := resultPaths(items, res), []string{"a.go", "b.go", "c.go", "d.go"}; !slices.Equal(got, want) {
		t.Fatalf("missing boost = %v, want index order %v", got, want)
	}

	// Equal ranks fall back to index order.
	res = mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Limit: 10, Boost: map[string]int{"d.go": 0, "b.go": 0}})
	if got, want := resultPaths(items, res), []string{"b.go", "d.go", "a.go", "c.go"}; !slices.Equal(got, want) {
		t.Fatalf("equal boost ranks = %v, want %v", got, want)
	}
}

func TestSearchLimitAndTotal(t *testing.T) {
	t.Parallel()
	items := makeItems(syntheticPaths(200))

	res := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: ".go", Limit: 5})
	if len(res.Matches) != 5 {
		t.Fatalf("matches = %d, want 5", len(res.Matches))
	}
	if res.Total <= 5 {
		t.Fatalf("Total = %d, want more than the limit", res.Total)
	}

	capped := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: ".go", Limit: 0})
	if len(capped.Matches) != 0 {
		t.Fatalf("zero limit matches = %d, want 0", len(capped.Matches))
	}
	if capped.Total != res.Total {
		t.Fatalf("zero limit Total = %d, want %d", capped.Total, res.Total)
	}
}

func TestSearchEmptySnapshot(t *testing.T) {
	t.Parallel()
	res := mustSearch(t, NewSearcher(), Request{Gen: 1, Query: "model", Limit: 10})
	if res.Total != 0 || len(res.Matches) != 0 {
		t.Fatalf("empty snapshot result = %+v, want no matches", res)
	}
	res = mustSearch(t, NewSearcher(), Request{Gen: 1, Limit: 10})
	if res.Total != 0 || len(res.Matches) != 0 {
		t.Fatalf("empty snapshot empty query = %+v, want no matches", res)
	}
}

func TestSearchCancelled(t *testing.T) {
	t.Parallel()
	items := makeItems(syntheticPaths(50))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	searcher := NewSearcher()
	if _, err := searcher.Search(ctx, Request{Items: items, Gen: 1, Query: "model", Limit: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query error = %v, want context.Canceled", err)
	}
	if _, err := searcher.Search(ctx, Request{Items: items, Gen: 1, Limit: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled empty query error = %v, want context.Canceled", err)
	}

	// A cancelled search must not leave a partial cache entry behind.
	got := mustSearch(t, searcher, Request{Items: items, Gen: 1, Query: "model", Limit: 10})
	want := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: "model", Limit: 10})
	if !slices.Equal(got.Matches, want.Matches) || got.Total != want.Total {
		t.Fatalf("search after cancellation = %+v, want %+v", got, want)
	}
}

func TestSearchQueryCap(t *testing.T) {
	t.Parallel()
	items := makeItems([]string{strings.Repeat("a", 300) + ".go"})
	long := strings.Repeat("a", 300) + "zz"
	res := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: long, Limit: 10})
	if res.Total != 1 {
		t.Fatalf("capped query Total = %d, want 1", res.Total)
	}
	want := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 1, Query: strings.Repeat("a", 256), Limit: 10})
	if !slices.Equal(res.Matches, want.Matches) {
		t.Fatalf("capped matches = %v, want %v", res.Matches, want.Matches)
	}
	if res.Query != long {
		t.Fatalf("Result.Query = %q, want the raw query", res.Query)
	}
}

// TestSearchCacheMatchesCold checks that reusing a shorter query's match set,
// extending a snapshot in place, or changing Gen never changes the result.
func TestSearchCacheMatchesCold(t *testing.T) {
	t.Parallel()
	paths := syntheticPaths(1200)
	items := makeItems(paths)
	rng := rand.New(rand.NewSource(42))
	boost := map[string]int{paths[7]: 0, paths[90]: 1}

	for trial := 0; trial < 25; trial++ {
		query := randomQuery(rng, paths[trial*13%len(paths)])
		warm := NewSearcher()
		runes := []rune(query)
		for i := 1; i <= len(runes); i++ {
			prefix := string(runes[:i])
			got := mustSearch(t, warm, Request{Items: items, Gen: 3, Query: prefix, Limit: 20, Boost: boost})
			want := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 3, Query: prefix, Limit: 20, Boost: boost})
			if !slices.Equal(got.Matches, want.Matches) || got.Total != want.Total {
				t.Fatalf("trial %d prefix %q: warm search = %v (total %d), want %v (total %d)",
					trial, prefix, got.Matches, got.Total, want.Matches, want.Total)
			}
		}
		// Backspacing to a prefix the cache already holds is an exact hit.
		backspaced := string(runes[:len(runes)-1])
		got := mustSearch(t, warm, Request{Items: items, Gen: 3, Query: backspaced, Limit: 20, Boost: boost})
		want := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 3, Query: backspaced, Limit: 20, Boost: boost})
		if !slices.Equal(got.Matches, want.Matches) || got.Total != want.Total {
			t.Fatalf("trial %d backspace %q: warm search = %v (total %d), want %v (total %d)",
				trial, backspaced, got.Matches, got.Total, want.Matches, want.Total)
		}
	}

	// Growing the snapshot under the same Gen must only add matches.
	warm := NewSearcher()
	for step := 1; step <= 5; step++ {
		subset := items[:step*len(items)/5]
		got := mustSearch(t, warm, Request{Items: subset, Gen: 9, Query: "mod", Limit: 25, Boost: boost})
		want := mustSearch(t, NewSearcher(), Request{Items: subset, Gen: 9, Query: "mod", Limit: 25, Boost: boost})
		if !slices.Equal(got.Matches, want.Matches) || got.Total != want.Total {
			t.Fatalf("step %d: warm search = %v (total %d), want %v (total %d)",
				step, got.Matches, got.Total, want.Matches, want.Total)
		}
	}

	// A new Gen is a different snapshot and must not reuse cached matches.
	genSearcher := NewSearcher()
	mustSearch(t, genSearcher, Request{Items: items[:600], Gen: 1, Query: "mod", Limit: 25})
	got := mustSearch(t, genSearcher, Request{Items: items[600:], Gen: 2, Query: "mod", Limit: 25})
	want := mustSearch(t, NewSearcher(), Request{Items: items[600:], Gen: 2, Query: "mod", Limit: 25})
	if !slices.Equal(got.Matches, want.Matches) || got.Total != want.Total {
		t.Fatalf("new Gen search = %v (total %d), want %v (total %d)", got.Matches, got.Total, want.Matches, want.Total)
	}
}

// TestSearchCacheEviction pushes more distinct queries than the LRU holds, so
// evicted entries fall back to a full scan without changing any result.
func TestSearchCacheKeepsOneEntryPerPattern(t *testing.T) {
	t.Parallel()
	items := makeItems(syntheticPaths(400))
	s := NewSearcher()
	// A shorter pattern can sit behind its own longer extension, so storing it
	// again must replace it instead of adding a duplicate.
	for _, query := range []string{"mo", "model", "mo"} {
		mustSearch(t, s, Request{Items: items, Gen: 7, Query: query, Limit: 10})
	}
	seen := make(map[string]bool, len(s.cache))
	for _, entry := range s.cache {
		if seen[entry.pattern] {
			t.Fatalf("cache has duplicate entries for %q: %+v", entry.pattern, s.cache)
		}
		seen[entry.pattern] = true
	}
}

func TestSearchCacheEviction(t *testing.T) {
	t.Parallel()
	items := makeItems(syntheticPaths(400))
	warm := NewSearcher()
	for i := 0; i < queryCacheEntries+8; i++ {
		query := fmt.Sprintf("model_%d", i)
		got := mustSearch(t, warm, Request{Items: items, Gen: 5, Query: query, Limit: 10})
		want := mustSearch(t, NewSearcher(), Request{Items: items, Gen: 5, Query: query, Limit: 10})
		if !slices.Equal(got.Matches, want.Matches) || got.Total != want.Total {
			t.Fatalf("query %q: warm search = %v (total %d), want %v (total %d)",
				query, got.Matches, got.Total, want.Matches, want.Total)
		}
	}
}

// randomQuery derives a query from path the way a picker user abbreviates one.
func randomQuery(rng *rand.Rand, path string) string {
	runes := []rune(path)
	start := rng.Intn(len(runes))
	length := min(1+rng.Intn(6), len(runes)-start)
	query := append([]rune(nil), runes[start:start+length]...)
	if rng.Intn(2) == 0 {
		query[0] = unicode.ToUpper(query[0])
	}
	return string(query)
}

func TestPositions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		path  string
		query string
		want  []int
	}{
		{"ascii", "internal/tui/model.go", "model", []int{13, 14, 15, 16, 17}},
		{"non-ascii byte offsets", "café/naïve.go", "nav", []int{6, 7, 10}},
		{"scattered", "docs/user/interactive.md", "uia", []int{5, 10, 15}},
		{"empty query", "internal/tui/model.go", "", nil},
		{"no match", "internal/tui/model.go", "zzz", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Positions(tt.path, tt.query)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Positions(%q, %q) = %v, want %v", tt.path, tt.query, got, tt.want)
			}
		})
	}
}
