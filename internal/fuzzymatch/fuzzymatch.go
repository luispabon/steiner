// Package fuzzymatch scores fuzzy queries with fzf's path scheme. It is the only
// package that imports fzf, so an upstream API change touches this package
// alone.
package fuzzymatch

import (
	"sync"
	"unicode/utf8"

	"github.com/junegunn/fzf/src/algo"
	"github.com/junegunn/fzf/src/util"
)

const (
	slabInt16Size = 100 * 1024
	slabInt32Size = 2048
)

// initOnce guards algo.Init, which mutates fzf package globals (delimiter
// classes and the bonus matrix). It must run before any concurrent match. Only
// this package may import or initialise fzf, so the scheme cannot change under
// a running search.
var initOnce sync.Once

func initMatcher() {
	initOnce.Do(func() {
		// The path scheme narrows delimiters to '/', which matches the picker's
		// slash-separated paths.
		algo.Init("path")
	})
}

// Scratch is per-goroutine match scratch space. A Scratch must not be shared
// between goroutines; take one per worker with GetScratch.
type Scratch struct {
	slab *util.Slab
}

var scratchPool = sync.Pool{
	New: func() any { return &Scratch{slab: util.MakeSlab(slabInt16Size, slabInt32Size)} },
}

// GetScratch returns a Scratch from the pool. Return it with PutScratch.
func GetScratch() *Scratch { return scratchPool.Get().(*Scratch) }

// PutScratch returns s to the pool. s must not be used after the call.
func PutScratch(s *Scratch) { scratchPool.Put(s) }

// Text is a candidate string prepared once for repeated matching.
type Text struct {
	chars   util.Chars
	runeLen int32
}

// NewText prepares s for matching. The prep cost is paid once per string
// instead of once per query.
func NewText(s string) Text {
	return Text{
		chars:   util.ToChars([]byte(s)),
		runeLen: int32(utf8.RuneCountInString(s)),
	}
}

// RuneLen returns the number of runes in the text.
func (t *Text) RuneLen() int { return int(t.runeLen) }
