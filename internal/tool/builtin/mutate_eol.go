package builtin

import (
	"bytes"
	"sort"
)

// mutateMatch is a half-open byte range [start, end) in raw file content.
type mutateMatch struct {
	start int
	end   int
}

// lfView collapses every "\r\n" in content to "\n" and reports the view
// offset of each collapsed newline. collapsed is strictly increasing and costs
// one entry per line instead of one entry per byte. Content without "\r\n" is
// returned as its own view, with no collapsed entries and no copy, so callers
// must not write to view; the other path always allocates a copy.
func lfView(content []byte) (view []byte, collapsed []int) {
	pairs := bytes.Count(content, []byte("\r\n"))
	if pairs == 0 {
		return content, nil
	}
	view = make([]byte, 0, len(content))
	collapsed = make([]int, 0, pairs)
	for i := 0; i < len(content); i++ {
		if content[i] == '\r' && i+1 < len(content) && content[i+1] == '\n' {
			collapsed = append(collapsed, len(view))
			view = append(view, '\n')
			i++
			continue
		}
		view = append(view, content[i])
	}
	return view, collapsed
}

// rawLFOffset maps a view offset to the raw offset it came from: every
// collapsed pair starting before it shifts the view one byte left, so adding
// their count restores the raw position. A match ending on a collapsed newline
// therefore covers the whole preceding "\r\n", and the view's end maps to
// len(content).
func rawLFOffset(collapsed []int, viewOffset int) int {
	return viewOffset + sort.SearchInts(collapsed, viewOffset)
}

// findMutateMatches returns non-overlapping raw ranges of content that
// old_string matches. Exact byte matches are tried first; any that split a
// CRLF pair are discarded because they would strand a bare "\r". Only when
// nothing survives and old contains "\n" is old normalised to LF and
// searched in the LF view, with the ranges mapped back to raw offsets. An
// empty old never matches.
func findMutateMatches(content []byte, old string) []mutateMatch {
	if old == "" {
		return nil
	}
	oldBytes := []byte(old)
	matches := rawExactMatches(content, oldBytes)
	if len(matches) > 0 {
		return matches
	}
	if !bytes.Contains(oldBytes, []byte("\n")) {
		return nil
	}
	normalized := bytes.ReplaceAll(oldBytes, []byte("\r\n"), []byte("\n"))
	view, collapsed := lfView(content)
	for i := 0; i+len(normalized) <= len(view); {
		offset := bytes.Index(view[i:], normalized)
		if offset < 0 {
			break
		}
		start := i + offset
		end := start + len(normalized)
		matches = append(matches, mutateMatch{start: rawLFOffset(collapsed, start), end: rawLFOffset(collapsed, end)})
		i = end
	}
	return matches
}

// countAssertionMatches counts assertion matches. Raw bytes are counted first,
// including text that splits a CRLF pair, so an assert_absent guard keeps its
// raw strength and empty text keeps bytes.Count's rune-boundary result. When no
// raw match exists and text contains "\n", text is normalised to LF and
// counted in the LF view, so assertions written for an LF file also see a CRLF
// file.
func countAssertionMatches(content []byte, text string) int {
	textBytes := []byte(text)
	if raw := bytes.Count(content, textBytes); raw > 0 {
		return raw
	}
	if !bytes.Contains(textBytes, []byte("\n")) {
		return 0
	}
	normalized := bytes.ReplaceAll(textBytes, []byte("\r\n"), []byte("\n"))
	// The whole LF view is counted here; only the raw-offset mapping lfView
	// also returns is omitted.
	view := content
	if bytes.Contains(content, []byte("\r\n")) {
		view = bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	}
	return bytes.Count(view, normalized)
}

// rawExactMatches finds non-overlapping exact matches in raw content and
// drops those that begin on the LF byte of a CRLF pair or end on the CR byte
// of one. A dropped candidate advances a single byte so a valid match
// overlapping it is still found; a kept match advances past its end.
func rawExactMatches(content, old []byte) []mutateMatch {
	var matches []mutateMatch
	for i := 0; i+len(old) <= len(content); {
		offset := bytes.Index(content[i:], old)
		if offset < 0 {
			break
		}
		start := i + offset
		end := start + len(old)
		if splitsCRLFPair(content, start, end) {
			i = start + 1
			continue
		}
		matches = append(matches, mutateMatch{start: start, end: end})
		i = end
	}
	return matches
}

func splitsCRLFPair(content []byte, start, end int) bool {
	if start > 0 && content[start] == '\n' && content[start-1] == '\r' {
		return true
	}
	return end > 0 && end < len(content) && content[end-1] == '\r' && content[end] == '\n'
}

// applyMutateMatches replaces each raw match with replacement, leaving every
// byte outside the matches untouched. Matches must be sorted and
// non-overlapping, as findMutateMatches returns them. Matches are raw
// coordinates into content, so a single forward copy with a cursor reproduces
// last-to-first splicing without shifting earlier offsets. Only two line
// endings occur, so the variants cache keeps a many-match mixed-ending file
// at two replacement builds however many matches it has.
func applyMutateMatches(content []byte, matches []mutateMatch, replacement string) []byte {
	if len(matches) == 0 {
		return content
	}
	variants := mutateEndingVariants{replacement: replacement}
	dominantEnding := ""
	out := make([]byte, 0, len(content))
	prev := 0
	for _, match := range matches {
		ending := matchedLineEnding(content, match)
		if ending == "" {
			if dominantEnding == "" {
				dominantEnding = dominantLineEnding(content)
			}
			ending = dominantEnding
		}
		out = append(out, content[prev:match.start]...)
		out = append(out, variants.bytes(ending)...)
		prev = match.end
	}
	out = append(out, content[prev:]...)
	return out
}

// mutateEndingVariants builds replacement once per line ending, so matches
// sharing an ending reuse the same bytes.
type mutateEndingVariants struct {
	replacement string
	lf, crlf    []byte
}

// bytes reports replacement with every newline written as ending, building
// that variant on first use. Endings are only "\n" or "\r\n", and both
// variants are immutable, so a variant may be appended to repeatedly.
func (v *mutateEndingVariants) bytes(ending string) []byte {
	if ending == "\r\n" {
		if v.crlf == nil {
			v.crlf = mutateReplacementBytes(ending, v.replacement)
		}
		return v.crlf
	}
	if v.lf == nil {
		v.lf = mutateReplacementBytes(ending, v.replacement)
	}
	return v.lf
}

// mutateReplacementBytes normalises replacement to LF, keeping lone CR bytes,
// then writes each newline with ending.
func mutateReplacementBytes(ending, replacement string) []byte {
	normalized := bytes.ReplaceAll([]byte(replacement), []byte("\r\n"), []byte("\n"))
	if !bytes.Contains(normalized, []byte("\n")) {
		return normalized
	}
	return bytes.ReplaceAll(normalized, []byte("\n"), []byte(ending))
}

// matchedLineEnding returns the first line ending inside match, or "" when the
// region has no line break.
func matchedLineEnding(content []byte, match mutateMatch) string {
	for i := match.start; i < match.end; i++ {
		switch content[i] {
		case '\r':
			if i+1 < match.end && content[i+1] == '\n' {
				return "\r\n"
			}
		case '\n':
			return "\n"
		}
	}
	return ""
}

// dominantLineEnding reports the content's prevailing line ending, counting
// CRLF pairs against lone LF bytes; a tie means LF.
func dominantLineEnding(content []byte) string {
	crlf, lf := countLineEndings(content)
	if crlf > lf {
		return "\r\n"
	}
	return "\n"
}

func countLineEndings(content []byte) (crlf, lf int) {
	for i := 0; i < len(content); i++ {
		if content[i] != '\n' {
			continue
		}
		if i > 0 && content[i-1] == '\r' {
			crlf++
			continue
		}
		lf++
	}
	return crlf, lf
}

// normalizeMutateWrite converts LF content to CRLF only when original is
// CRLF-dominant and content carries no CR at all, so an explicit CR style or
// an LF or tied original is written exactly as given.
func normalizeMutateWrite(content, original []byte) []byte {
	if bytes.Contains(content, []byte("\r")) {
		return content
	}
	crlf, lf := countLineEndings(original)
	if crlf <= lf {
		return content
	}
	return bytes.ReplaceAll(content, []byte("\n"), []byte("\r\n"))
}
