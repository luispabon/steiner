package tui

import (
	"image/color"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/fuzzymatch"
	"github.com/luispabon/steiner/internal/tui/theme"
)

type slashOverlayMatch struct {
	commandIndexes []int
	nameIndexes    []int
	descIndexes    []int
}

// fuzzyHit is one entry that matched a query. field is the index of the matched
// field in the entry's fields, or -1 for an empty query. positions are byte
// offsets within that field.
type fuzzyHit[T any] struct {
	entry     T
	index     int
	field     int
	score     int
	positions []int
}

// fuzzyRank matches query against each entry's fields. tiered=false ranks by the
// best field score, then lower field, then input order. tiered=true ranks by the
// lowest matching field, then score, then input order. An empty or whitespace
// query returns all entries in input order with field -1 and nil positions.
func fuzzyRank[T any](entries []T, query string, fields func(T) []string, tiered bool) []fuzzyHit[T] {
	p := fuzzymatch.NewPattern(query)
	hits := make([]fuzzyHit[T], 0, len(entries))
	if p.Empty() {
		for i, entry := range entries {
			hits = append(hits, fuzzyHit[T]{entry: entry, index: i, field: -1})
		}
		return hits
	}

	for i, entry := range entries {
		var best *fuzzyHit[T]
		for f, text := range fields(entry) {
			score, positions, ok := p.Match(text)
			if !ok || best != nil && (tiered || score <= best.score) {
				continue
			}
			best = &fuzzyHit[T]{entry: entry, index: i, field: f, score: score, positions: positions}
		}
		if best != nil {
			hits = append(hits, *best)
		}
	}

	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if tiered && a.field != b.field {
			return a.field < b.field
		}
		if a.score != b.score {
			return a.score > b.score
		}
		return a.field < b.field
	})
	return hits
}

// fuzzyMatchSlashItems ranks items by command, then name, then desc. A leading
// "/" in query is ignored.
func fuzzyMatchSlashItems(items []slashOverlayItem, query string) ([]slashOverlayItem, []slashOverlayMatch) {
	q := strings.TrimSpace(strings.TrimPrefix(query, "/"))
	hits := fuzzyRank(items, q, func(item slashOverlayItem) []string {
		return []string{item.command, item.name, item.desc}
	}, true)

	results := make([]slashOverlayItem, 0, len(hits))
	matchData := make([]slashOverlayMatch, 0, len(hits))
	for _, hit := range hits {
		var m slashOverlayMatch
		switch hit.field {
		case 0:
			m.commandIndexes = hit.positions
		case 1:
			m.nameIndexes = hit.positions
		case 2:
			m.descIndexes = hit.positions
		}
		results = append(results, hit.entry)
		matchData = append(matchData, m)
	}
	return results, matchData
}

// renderMatchedText renders text with the runes at matchedIndexes (byte
// offsets) highlighted, emitting one styled segment per run of equal state.
// baseStyle must be a plain colour style (no padding, width, or borders).
func renderMatchedText(text string, matchedIndexes []int, baseStyle lipgloss.Style, matchedColor color.Color) string {
	if text == "" {
		return ""
	}
	if !sort.IntsAreSorted(matchedIndexes) {
		matchedIndexes = append([]int(nil), matchedIndexes...)
		sort.Ints(matchedIndexes)
	}

	highlight := theme.HighlightStyle(theme.ColorHex(matchedColor))
	var b strings.Builder
	next := 0
	runStart := 0
	runMatched := false
	flush := func(end int) {
		if end == runStart {
			return
		}
		if runMatched {
			b.WriteString(highlight.Render(text[runStart:end]))
		} else {
			b.WriteString(baseStyle.Render(text[runStart:end]))
		}
	}
	for idx := range text {
		for next < len(matchedIndexes) && matchedIndexes[next] < idx {
			next++
		}
		isMatched := next < len(matchedIndexes) && matchedIndexes[next] == idx
		if isMatched != runMatched {
			flush(idx)
			runStart, runMatched = idx, isMatched
		}
	}
	flush(len(text))
	return b.String()
}
