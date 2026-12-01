package fuzzymatch

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/junegunn/fzf/src/algo"
)

// maxQueryRunes bounds the pattern so a pasted blob cannot turn every item
// into an O(n*m) scoring pass.
const maxQueryRunes = 256

// Pattern is a prepared query: trimmed, capped at 256 runes, lowercased, normalized.
type Pattern struct {
	runes []rune
	key   string
}

// NewPattern prepares query for matching. A blank query yields an empty Pattern.
func NewPattern(query string) Pattern {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return Pattern{}
	}
	runes := []rune(trimmed)
	if len(runes) > maxQueryRunes {
		runes = runes[:maxQueryRunes]
	}
	// fzf expects a pre-lowercased, pre-normalized pattern when matching is
	// case-insensitive and normalized.
	runes = algo.NormalizeRunes([]rune(strings.ToLower(string(runes))))
	return Pattern{runes: runes, key: string(runes)}
}

// Empty reports whether the pattern has no runes to match.
func (p Pattern) Empty() bool { return len(p.runes) == 0 }

// Key returns the prepared query, used as a cache key for matches of p.
func (p Pattern) Key() string { return p.key }

// Score matches p against t without positions. It is the hot path and does not
// allocate per call, so a search worker can call it for every candidate.
func (p Pattern) Score(t *Text, s *Scratch) (score int, ok bool) {
	initMatcher()
	res, _ := algo.FuzzyMatchV2(false, true, false, &t.chars, p.runes, false, s.slab)
	return res.Score, res.Start >= 0
}

// Match matches p against text and returns the score and the ascending byte
// offsets of the matched runes, for highlighting. An empty pattern matches with
// score 0 and no positions, as fzf reports it.
func (p Pattern) Match(text string) (score int, positions []int, ok bool) {
	t := NewText(text)
	s := GetScratch()
	defer PutScratch(s)
	initMatcher()
	res, runeIndexes := algo.FuzzyMatchV2(false, true, false, &t.chars, p.runes, true, s.slab)
	if res.Start < 0 {
		return 0, nil, false
	}
	return res.Score, byteOffsets(text, runeIndexes), true
}

// Positions returns the ascending byte offsets in text of the runes matched by
// query, for highlighting. It returns nil when query is empty or does not match.
func Positions(text, query string) []int {
	p := NewPattern(query)
	if p.Empty() {
		return nil
	}
	_, positions, _ := p.Match(text)
	return positions
}

// byteOffsets maps the rune indexes fzf reports, in any order, to ascending
// byte offsets in text. It returns nil when there are none.
func byteOffsets(text string, runeIndexes *[]int) []int {
	if runeIndexes == nil || len(*runeIndexes) == 0 {
		return nil
	}
	starts := make([]int, 0, utf8.RuneCountInString(text))
	for i := range text {
		starts = append(starts, i)
	}
	out := make([]int, 0, len(*runeIndexes))
	for _, runeIndex := range *runeIndexes {
		if runeIndex < 0 || runeIndex >= len(starts) {
			continue
		}
		out = append(out, starts[runeIndex])
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return out
}
