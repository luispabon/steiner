package tui

import (
	"strings"
	"unicode"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// wordEditAction identifies the bash/fish word-editing edit a key performs.
// The zero value means the key is not a word-editing key.
type wordEditAction int

const (
	wordEditNone wordEditAction = iota
	wordEditDeleteBack
	wordEditDeletePathBack
	wordEditDeleteForward
	wordEditMoveBack
	wordEditMoveForward
)

var (
	wordEditDeleteBackKeys = key.NewBinding(key.WithKeys("alt+backspace", "ctrl+alt+h", "ctrl+backspace"))
	wordEditDeletePathKeys = key.NewBinding(key.WithKeys("ctrl+w"))
	wordEditDeleteFwdKeys  = key.NewBinding(key.WithKeys("alt+d", "alt+delete", "ctrl+delete"))
	wordEditMoveBackKeys   = key.NewBinding(key.WithKeys("alt+b", "alt+left", "ctrl+left"))
	wordEditMoveFwdKeys    = key.NewBinding(key.WithKeys("alt+f", "alt+right", "ctrl+right"))
)

// classifyWordEditKey maps a key press to the word-editing action it performs.
func classifyWordEditKey(msg tea.KeyPressMsg) wordEditAction {
	switch {
	case key.Matches(msg, wordEditDeleteBackKeys):
		return wordEditDeleteBack
	case key.Matches(msg, wordEditDeletePathKeys):
		return wordEditDeletePathBack
	case key.Matches(msg, wordEditDeleteFwdKeys):
		return wordEditDeleteForward
	case key.Matches(msg, wordEditMoveBackKeys):
		return wordEditMoveBack
	case key.Matches(msg, wordEditMoveFwdKeys):
		return wordEditMoveForward
	}
	return wordEditNone
}

// pathSeparators is fish's backward-kill-path-component separator set.
const pathSeparators = `/={,}'":@|;<>&`

// isBashWordRune reports whether r belongs to a bash word: letters and digits
// only, so '_' and punctuation separate words.
func isBashWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func clampCursor(pos, length int) int {
	return min(max(pos, 0), length)
}

// bashWordStartBefore returns the bash backward-kill-word deletion start: skip
// non-word runes left of pos, then the word run before them.
func bashWordStartBefore(rs []rune, pos int) int {
	i := clampCursor(pos, len(rs))
	for i > 0 && !isBashWordRune(rs[i-1]) {
		i--
	}
	for i > 0 && isBashWordRune(rs[i-1]) {
		i--
	}
	return i
}

// bashWordEndAfter is the forward mirror of bashWordStartBefore: skip non-word
// runes right of pos, then the word run after them.
func bashWordEndAfter(rs []rune, pos int) int {
	i := clampCursor(pos, len(rs))
	for i < len(rs) && !isBashWordRune(rs[i]) {
		i++
	}
	for i < len(rs) && isBashWordRune(rs[i]) {
		i++
	}
	return i
}

// pathComponentStartBefore returns the fish backward-kill-path-component
// deletion start: skip whitespace, then separators, then the run up to the next
// separator or whitespace left of pos.
func pathComponentStartBefore(rs []rune, pos int) int {
	i := clampCursor(pos, len(rs))
	for i > 0 && unicode.IsSpace(rs[i-1]) {
		i--
	}
	for i > 0 && strings.ContainsRune(pathSeparators, rs[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(rs[i-1]) && !strings.ContainsRune(pathSeparators, rs[i-1]) {
		i--
	}
	return i
}

// applyWordEdit applies action at pos over rs and returns the edited runes and
// the new cursor index.
func applyWordEdit(rs []rune, pos int, action wordEditAction) ([]rune, int) {
	pos = clampCursor(pos, len(rs))
	switch action {
	case wordEditDeleteBack:
		start := bashWordStartBefore(rs, pos)
		return append(rs[:start:start], rs[pos:]...), start
	case wordEditDeletePathBack:
		start := pathComponentStartBefore(rs, pos)
		return append(rs[:start:start], rs[pos:]...), start
	case wordEditDeleteForward:
		end := bashWordEndAfter(rs, pos)
		return append(rs[:pos:pos], rs[end:]...), pos
	case wordEditMoveBack:
		return rs, bashWordStartBefore(rs, pos)
	case wordEditMoveForward:
		return rs, bashWordEndAfter(rs, pos)
	}
	return rs, pos
}

// updateComposerInput routes a key press to the composer. Word-editing keys
// take the bash/fish rules; every other key goes to the textarea.
func (m *Model) updateComposerInput(msg tea.KeyPressMsg) tea.Cmd {
	action := classifyWordEditKey(msg)
	if action == wordEditNone {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return cmd
	}
	return m.applyComposerWordEdit(action)
}

// applyComposerWordEdit edits the logical row under the cursor. At a row
// boundary the textarea's own key handling runs, so a back-delete at column 0
// joins lines and a forward delete at the row end pulls up the next line.
func (m *Model) applyComposerWordEdit(action wordEditAction) tea.Cmd {
	row, col := m.input.Line(), m.input.Column()
	rows := strings.Split(m.input.Value(), "\n")
	if row < 0 || row >= len(rows) {
		return nil
	}
	runes := []rune(rows[row])
	switch action {
	case wordEditDeleteBack, wordEditDeletePathBack:
		if col == 0 {
			if row == 0 {
				return nil
			}
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
			return cmd
		}
	case wordEditDeleteForward:
		if col >= len(runes) {
			if row == len(rows)-1 {
				return nil
			}
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(tea.KeyPressMsg{Code: tea.KeyDelete})
			return cmd
		}
	case wordEditMoveBack:
		if col == 0 {
			if row == 0 {
				return nil
			}
			m.input.CursorUp()
			m.input.CursorEnd()
			return nil
		}
	case wordEditMoveForward:
		if col >= len(runes) {
			if row == len(rows)-1 {
				return nil
			}
			m.input.CursorDown()
			m.input.CursorStart()
			return nil
		}
	}
	out, newPos := applyWordEdit(runes, col, action)
	rows[row] = string(out)
	value := strings.Join(rows, "\n")
	m.restoreCursorFromRuneOffset(value, cursorRuneOffset(value, row, 0)+newPos)
	return nil
}
