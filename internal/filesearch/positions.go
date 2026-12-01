package filesearch

import (
	"sort"
	"unicode/utf8"
)

// Positions returns the ascending byte offsets in path of the runes matched by
// query, for highlighting. It returns nil when query is empty or does not match.
func Positions(path, query string) []int {
	pattern, _ := prepareQuery(query)
	if len(pattern) == 0 {
		return nil
	}
	slab := getSlab()
	defer putSlab(slab)
	matched, positions := matchPath(path, pattern, true, slab)
	if matched.Start < 0 || positions == nil || len(*positions) == 0 {
		return nil
	}

	byteOffsets := make([]int, 0, utf8.RuneCountInString(path))
	for i := 0; i < len(path); {
		byteOffsets = append(byteOffsets, i)
		_, size := utf8.DecodeRuneInString(path[i:])
		i += size
	}
	out := make([]int, 0, len(*positions))
	for _, runeIndex := range *positions {
		if runeIndex < 0 || runeIndex >= len(byteOffsets) {
			continue
		}
		out = append(out, byteOffsets[runeIndex])
	}
	sort.Ints(out)
	return out
}
