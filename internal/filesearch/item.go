package filesearch

import (
	"unicode/utf8"

	"github.com/junegunn/fzf/src/util"
)

// Item is one indexed path, prepared once for repeated matching. Items are
// immutable and cheap to copy, so a snapshot can share them between searches.
// This type, NewItem and Request.Items form the contract an index feeds.
type Item struct {
	// Path is the root-relative slash path. Directory entries end with "/".
	Path string

	chars   util.Chars
	runeLen int32
}

// NewItem prepares path for matching. util.ToChars aliases the byte copy, so
// the prep cost is paid once per path instead of once per keystroke.
func NewItem(path string) Item {
	return Item{
		Path:    path,
		chars:   util.ToChars([]byte(path)),
		runeLen: int32(utf8.RuneCountInString(path)),
	}
}
