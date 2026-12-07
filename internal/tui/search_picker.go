package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// maxDisplay is how many candidate rows a search picker shows at once, and how
// far pgup/pgdown move the selection.
const maxDisplay = 8

// searchPickerUpdateResult says what updateSearchPicker did with a message.
type searchPickerUpdateResult int

const (
	searchPickerIgnored searchPickerUpdateResult = iota
	searchPickerHandled
	searchPickerClosed
)

var (
	searchPickerUpKeys   = key.NewBinding(key.WithKeys("up", "ctrl+p"))
	searchPickerDownKeys = key.NewBinding(key.WithKeys("down", "ctrl+n"))
)

// updateSearchPicker routes msg for a search picker with the default
// maxDisplay row viewport.
func updateSearchPicker[T any](query *pickerQuery, selection *int, scrollOffset *int, candidates *[]T, allEntries []T, msg tea.Msg, filter func(query string, entries []T) []T) searchPickerUpdateResult {
	return updateSearchPickerWithPageSize(query, selection, scrollOffset, candidates, allEntries, maxDisplay, msg, filter)
}

// updateSearchPickerWithPageSize routes msg for a search picker: esc closes it,
// enter is handled by the caller, up/down and ctrl+p/ctrl+n move one entry,
// pgup/pgdown move one pageSize page, and every other key or paste edits the
// query. A query edit re-filters the candidates and resets the selection and
// scroll position. A pageSize below one is treated as one row so movement and
// offsets stay valid.
func updateSearchPickerWithPageSize[T any](query *pickerQuery, selection *int, scrollOffset *int, candidates *[]T, allEntries []T, pageSize int, msg tea.Msg, filter func(query string, entries []T) []T) searchPickerUpdateResult {
	pageSize = max(pageSize, 1)
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case msg.Code == tea.KeyEsc:
			return searchPickerClosed
		case msg.Code == tea.KeyEnter:
			return searchPickerHandled
		case key.Matches(msg, searchPickerUpKeys):
			moveSearchPickerSelectionWithPageSize(selection, scrollOffset, len(*candidates), -1, pageSize)
			return searchPickerHandled
		case key.Matches(msg, searchPickerDownKeys):
			moveSearchPickerSelectionWithPageSize(selection, scrollOffset, len(*candidates), 1, pageSize)
			return searchPickerHandled
		case msg.Code == tea.KeyPgUp:
			moveSearchPickerSelectionWithPageSize(selection, scrollOffset, len(*candidates), -pageSize, pageSize)
			return searchPickerHandled
		case msg.Code == tea.KeyPgDown:
			moveSearchPickerSelectionWithPageSize(selection, scrollOffset, len(*candidates), pageSize, pageSize)
			return searchPickerHandled
		}
	case tea.PasteMsg:
		// Pasted text edits the query below.
	default:
		return searchPickerIgnored
	}

	next, changed := query.Update(msg)
	*query = next
	if changed {
		*candidates = filter(next.Value(), allEntries)
		*selection = 0
		*scrollOffset = 0
	}
	return searchPickerHandled
}

// moveSearchPickerSelection moves selection by delta, clamped to the candidate
// range, and scrolls it into view in the default maxDisplay row viewport.
func moveSearchPickerSelection(selection *int, scrollOffset *int, count int, delta int) {
	moveSearchPickerSelectionWithPageSize(selection, scrollOffset, count, delta, maxDisplay)
}

// moveSearchPickerSelectionWithPageSize moves selection by delta, clamped to
// the candidate range, and scrolls it into view in a pageSize row viewport.
func moveSearchPickerSelectionWithPageSize(selection *int, scrollOffset *int, count int, delta int, pageSize int) {
	if count <= 0 {
		return
	}
	*selection = min(max(*selection+delta, 0), count-1)
	scrollSearchPickerIntoViewWithPageSize(selection, scrollOffset, pageSize)
}

func scrollSearchPickerIntoView(selection *int, scrollOffset *int) {
	scrollSearchPickerIntoViewWithPageSize(selection, scrollOffset, maxDisplay)
}

// scrollSearchPickerIntoViewWithPageSize keeps selection inside the pageSize
// row window and leaves scrollOffset non-negative. A pageSize below one is
// treated as one row.
func scrollSearchPickerIntoViewWithPageSize(selection *int, scrollOffset *int, pageSize int) {
	pageSize = max(pageSize, 1)
	if *selection >= *scrollOffset+pageSize {
		*scrollOffset = *selection - pageSize + 1
	}
	if *selection < *scrollOffset {
		*scrollOffset = *selection
	}
	if *scrollOffset < 0 {
		*scrollOffset = 0
	}
}

// clipMatchIndexes keeps the ascending byte offsets below length. A truncated
// row passes the length of its kept text, so offsets that now point at the
// ellipsis are not highlighted.
func clipMatchIndexes(indexes []int, length int) []int {
	n := 0
	for n < len(indexes) && indexes[n] < length {
		n++
	}
	return indexes[:n]
}

// truncateMatchedText cuts text to maxWidth cells on a rune boundary, ending a cut
// text with "…", and clips matched byte offsets to the kept text.
func truncateMatchedText(text string, matched []int, maxWidth int) (string, []int) {
	if lipgloss.Width(text) <= maxWidth {
		return text, matched
	}
	runes := []rune(text)
	for len(runes) > 0 && lipgloss.Width(string(runes))+lipgloss.Width("…") > maxWidth {
		runes = runes[:len(runes)-1]
	}
	kept := string(runes)
	return kept + "…", clipMatchIndexes(matched, len(kept))
}
