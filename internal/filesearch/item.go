package filesearch

import "github.com/luispabon/steiner/internal/fuzzymatch"

// Item is one indexed path, prepared once for repeated matching. Items are
// immutable and cheap to copy, so a snapshot can share them between searches.
// This type, NewItem and Request.Items form the contract an index feeds.
type Item struct {
	// Path is the root-relative slash path. Directory entries end with "/".
	Path string

	text fuzzymatch.Text
}

// NewItem prepares path for matching, paying the prep cost once per path
// instead of once per keystroke.
func NewItem(path string) Item {
	return Item{Path: path, text: fuzzymatch.NewText(path)}
}
