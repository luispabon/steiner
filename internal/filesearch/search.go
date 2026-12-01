package filesearch

import (
	"container/heap"
	"context"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/junegunn/fzf/src/algo"
)

const (
	// maxQueryRunes bounds the pattern so a pasted blob cannot turn every item
	// into an O(n*m) scoring pass.
	maxQueryRunes = 256
	// searchChunkSize is how many candidates one worker claims per step, small
	// enough to balance uneven path lengths across workers.
	searchChunkSize = 4096
	// queryCacheEntries is the number of prepared queries a Searcher remembers.
	queryCacheEntries = 16
	// noBoostRank sorts after every real boost rank (lower wins).
	noBoostRank int32 = math.MaxInt32
)

// Request describes one search over an immutable item snapshot.
type Request struct {
	// Items is the snapshot to search. Snapshots sharing a Gen must only grow:
	// the query cache reuses matches computed over Items[:covered], so a Gen
	// may only be reused when every earlier item keeps its index and content.
	Items []Item
	// Gen identifies the snapshot. A change of Gen clears the query cache.
	Gen uint64
	// Query is the raw picker query, before trimming and capping.
	Query string
	// Limit caps len(Result.Matches). Values <= 0 return no matches while still
	// reporting Result.Total.
	Limit int
	// Boost maps paths to a rank where a lower number is more important.
	// Boosted items come first for an empty query and break score ties for a
	// non-empty one.
	Boost map[string]int
}

// Match is one matched item, best first within a Result.
type Match struct {
	Index int32
	Score int
}

// Result is the outcome of one search, ordered best first. Query is the raw
// request query, so a caller can detect a result for a stale query.
type Result struct {
	Matches []Match
	Total   int
	Gen     uint64
	Query   string
}

// Searcher matches queries against item snapshots and caches prepared queries.
//
// A Searcher handles one Search at a time; concurrent searches need separate
// instances (the slab pool and the fzf globals are process-wide, the cache is
// not).
type Searcher struct {
	gen    uint64
	genSet bool
	// cache is an LRU list of prepared queries, most recently used first.
	cache []cacheEntry
}

// NewSearcher returns a ready Searcher.
func NewSearcher() *Searcher { return &Searcher{} }

// cacheEntry records every index matched by pattern over Items[:covered].
// Only matched indexes are kept, so a longer query (which can only match a
// subset) is scored over the previous match set plus the new tail.
type cacheEntry struct {
	pattern string
	indexes []int32
	covered int32
}

// Search matches req.Query against req.Items.
//
// An empty query lists boosted items first (by rank, then index) followed by
// the rest in index order. A non-empty query is scored by fzf and ordered by
// Result.Matches with the sort key documented on betterRank.
func (s *Searcher) Search(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	pattern, key := prepareQuery(req.Query)
	res := Result{Gen: req.Gen, Query: req.Query}

	if !s.genSet || req.Gen != s.gen {
		s.cache = s.cache[:0]
		s.gen, s.genSet = req.Gen, true
	}

	if len(pattern) == 0 {
		res.Matches, res.Total = emptyQueryMatches(req)
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		return res, nil
	}
	if len(req.Items) == 0 {
		return res, nil
	}

	prefix := s.lookup(key)
	n := len(req.Items)
	reused := prefix != nil && prefix.pattern == key && int(prefix.covered) == n
	candidates := candidateIndexes(n, prefix)
	matched, matches, err := s.scan(ctx, req, pattern, candidates)
	if err != nil {
		return Result{}, err
	}
	res.Matches = matches
	res.Total = len(matched)
	if !reused {
		s.store(cacheEntry{pattern: key, indexes: matched, covered: int32(n)})
	}
	return res, nil
}

// prepareQuery trims, caps, lowercases and normalizes the query, returning the
// pattern to match and its cache key.
func prepareQuery(query string) ([]rune, string) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, ""
	}
	runes := []rune(trimmed)
	if len(runes) > maxQueryRunes {
		runes = runes[:maxQueryRunes]
	}
	// fzf expects a pre-lowercased, pre-normalized pattern when matching is
	// case-insensitive and normalized.
	runes = algo.NormalizeRunes([]rune(strings.ToLower(string(runes))))
	return runes, string(runes)
}

// lookup returns the longest cached query that is a prefix of pattern and marks
// it most recently used. Any longer query matches a subset of a shorter one's
// indexes, which is what makes the reuse lossless.
func (s *Searcher) lookup(pattern string) *cacheEntry {
	best := -1
	for i := range s.cache {
		if !strings.HasPrefix(pattern, s.cache[i].pattern) {
			continue
		}
		if best < 0 || len(s.cache[i].pattern) > len(s.cache[best].pattern) {
			best = i
		}
	}
	if best < 0 {
		return nil
	}
	entry := s.cache[best]
	copy(s.cache[1:best+1], s.cache[:best])
	s.cache[0] = entry
	return &s.cache[0]
}

// store records entry as the most recently used cache entry. A search for an
// existing pattern replaces that entry instead of adding a duplicate.
func (s *Searcher) store(entry cacheEntry) {
	for i := range s.cache {
		if s.cache[i].pattern != entry.pattern {
			continue
		}
		copy(s.cache[1:i+1], s.cache[:i])
		s.cache[0] = entry
		return
	}
	if len(s.cache) < queryCacheEntries {
		s.cache = append(s.cache, cacheEntry{})
	}
	copy(s.cache[1:], s.cache[:len(s.cache)-1])
	s.cache[0] = entry
}

// candidateIndexes returns the item indexes worth scoring: the cached match
// set plus the tail indexed since that search, or every index on a cold search.
func candidateIndexes(n int, prefix *cacheEntry) []int32 {
	if prefix == nil || int(prefix.covered) > n {
		candidates := make([]int32, n)
		for i := range candidates {
			candidates[i] = int32(i)
		}
		return candidates
	}
	tail := n - int(prefix.covered)
	candidates := make([]int32, 0, len(prefix.indexes)+tail)
	candidates = append(candidates, prefix.indexes...)
	for i := int(prefix.covered); i < n; i++ {
		candidates = append(candidates, int32(i))
	}
	return candidates
}

// rank is the sort key of a matched item, kept small so the bounded heaps stay
// cheap. betterRank defines the user-visible ranking contract.
type rank struct {
	index  int32
	score  int
	boost  int32
	length int32
}

// betterRank reports whether a ranks before b: score descending, boost rank
// ascending (boosted before unboosted), rune length ascending (shorter paths
// first), then index ascending.
func betterRank(a, b rank) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	if a.boost != b.boost {
		return a.boost < b.boost
	}
	if a.length != b.length {
		return a.length < b.length
	}
	return a.index < b.index
}

// rankHeap keeps the worst retained rank at index 0, so a bounded push compares
// against it and a full search never holds more than Limit ranks per worker.
type rankHeap []rank

func (h rankHeap) Len() int           { return len(h) }
func (h rankHeap) Less(i, j int) bool { return betterRank(h[j], h[i]) }
func (h rankHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }

func (h *rankHeap) Push(x any) { *h = append(*h, x.(rank)) }

func (h *rankHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func pushBounded(h *rankHeap, r rank, limit int) {
	if limit <= 0 {
		return
	}
	if h.Len() < limit {
		heap.Push(h, r)
		return
	}
	if betterRank(r, (*h)[0]) {
		(*h)[0] = r
		heap.Fix(h, 0)
	}
}

// scan scores candidates in parallel and returns every matched index plus the
// best Limit matches. Each worker records all its matches for the query cache
// and keeps only a bounded heap of its top ranks.
type scanResult struct {
	matched []int32
	heap    rankHeap
}

func (s *Searcher) scan(ctx context.Context, req Request, pattern []rune, candidates []int32) ([]int32, []Match, error) {
	total := len(candidates)
	chunks := (total + searchChunkSize - 1) / searchChunkSize
	workers := min(runtime.GOMAXPROCS(0), chunks)

	var next atomic.Int64
	results := make([]scanResult, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(result *scanResult) {
			defer wg.Done()
			slab := getSlab()
			defer putSlab(slab)
			for ctx.Err() == nil {
				chunk := int(next.Add(1)) - 1
				if chunk >= chunks {
					return
				}
				start := chunk * searchChunkSize
				end := min(start+searchChunkSize, total)
				for _, idx := range candidates[start:end] {
					item := &req.Items[idx]
					matched, _ := matchItem(&item.chars, pattern, false, slab)
					if matched.Start < 0 {
						continue
					}
					boost := noBoostRank
					if rank, ok := req.Boost[item.Path]; ok {
						boost = int32(rank)
					}
					result.matched = append(result.matched, idx)
					pushBounded(&result.heap, rank{index: idx, score: matched.Score, boost: boost, length: item.runeLen}, req.Limit)
				}
			}
		}(&results[w])
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	matched := make([]int32, 0, total/8)
	var merged rankHeap
	for i := range results {
		matched = append(matched, results[i].matched...)
		for _, r := range results[i].heap {
			pushBounded(&merged, r, req.Limit)
		}
	}
	sort.Slice(merged, func(i, j int) bool { return betterRank(merged[i], merged[j]) })
	matches := make([]Match, len(merged))
	for i, r := range merged {
		matches[i] = Match{Index: r.index, Score: r.score}
	}
	return matched, matches, nil
}

// emptyQueryMatches lists boosted items first, then the snapshot in index
// order, truncated to Limit. Total is always the snapshot size.
func emptyQueryMatches(req Request) ([]Match, int) {
	n := len(req.Items)
	if req.Limit <= 0 {
		return nil, n
	}
	matches := make([]Match, 0, min(req.Limit, n))
	if len(req.Boost) == 0 {
		for i := 0; i < n && len(matches) < req.Limit; i++ {
			matches = append(matches, Match{Index: int32(i)})
		}
		return matches, n
	}

	type boostedItem struct {
		index int32
		rank  int
	}
	boosted := make([]boostedItem, 0, len(req.Boost))
	for i := range req.Items {
		if rank, ok := req.Boost[req.Items[i].Path]; ok {
			boosted = append(boosted, boostedItem{index: int32(i), rank: rank})
		}
	}
	sort.Slice(boosted, func(i, j int) bool {
		if boosted[i].rank != boosted[j].rank {
			return boosted[i].rank < boosted[j].rank
		}
		return boosted[i].index < boosted[j].index
	})
	for _, b := range boosted {
		if len(matches) == req.Limit {
			return matches, n
		}
		matches = append(matches, Match{Index: b.index})
	}
	for i := 0; i < n && len(matches) < req.Limit; i++ {
		if _, ok := req.Boost[req.Items[i].Path]; ok {
			continue
		}
		matches = append(matches, Match{Index: int32(i)})
	}
	return matches, n
}
