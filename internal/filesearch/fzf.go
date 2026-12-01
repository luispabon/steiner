// Package filesearch owns the file picker's path index and fuzzy matcher. An
// Index scans a root (git ls-files inside a repository, a fastwalk walk
// otherwise) into append-only snapshots, and a Searcher scores queries over
// Items. The fzf scoring algorithm is wrapped here, so an upstream API change
// touches fzf.go only.
package filesearch

import (
	"sync"

	"github.com/junegunn/fzf/src/algo"
	"github.com/junegunn/fzf/src/util"
)

const (
	slabInt16Size = 100 * 1024
	slabInt32Size = 2048
)

// initOnce guards algo.Init, which mutates package-level globals in fzf
// (delimiter classes and the bonus matrix). It must run exactly once before
// any concurrent match, and no other steiner code may import or initialise
// fzf, or the path scheme could change under a running search.
var initOnce sync.Once

func initMatcher() {
	initOnce.Do(func() {
		// The path scheme narrows delimiters to '/', which matches the picker's
		// slash-separated paths.
		algo.Init("path")
	})
}

// slabPool recycles fzf scratch buffers. A slab must never be shared between
// goroutines, so each search worker takes its own and returns it when done.
var slabPool = sync.Pool{
	New: func() any { return util.MakeSlab(slabInt16Size, slabInt32Size) },
}

func getSlab() *util.Slab { return slabPool.Get().(*util.Slab) }

func putSlab(slab *util.Slab) { slabPool.Put(slab) }

// matchItem scores pattern against one item. Case-insensitive, Unicode
// normalized and backward like fzf's path scheme. A missing match reports
// Start == -1; withPos makes the returned positions descending rune indexes.
func matchItem(chars *util.Chars, pattern []rune, withPos bool, slab *util.Slab) (algo.Result, *[]int) {
	initMatcher()
	return algo.FuzzyMatchV2(false, true, false, chars, pattern, withPos, slab)
}

// matchPath runs the matcher over a bare path, for callers that have no Item.
func matchPath(path string, pattern []rune, withPos bool, slab *util.Slab) (algo.Result, *[]int) {
	chars := util.ToChars([]byte(path))
	return matchItem(&chars, pattern, withPos, slab)
}
