package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// pickerQueryCharLimit caps a picker query at 256 characters.
const pickerQueryCharLimit = 256

// pickerQuery is the single-line search input shared by every search picker. It
// wraps a bubbles textinput so cursor movement, home/end, ctrl+u/ctrl+k and
// paste behave like a real input; word editing follows the composer rules in
// word_edit.go.
//
// The input lives behind a pointer because a textinput.Model is large enough to
// blow the Model size budget when embedded eight times. Every mutation installs
// a fresh copy, so a render memo keyed on the pickerQuery sees a new pointer
// after any update, cursor-only moves included. The copy is shallow: the
// textinput's rune slices may be shared, so a value taken before an update must
// not be read afterwards.
type pickerQuery struct {
	input *textinput.Model
}

// newPickerQuery returns an empty, focused picker query.
func newPickerQuery() pickerQuery {
	ti := textinput.New()
	ti.Prompt = ""
	ti.CharLimit = pickerQueryCharLimit
	// Word editing runs through classifyWordEditKey so a picker matches the
	// composer; the textinput's whitespace-delimited bindings must never fire.
	for _, b := range []*key.Binding{
		&ti.KeyMap.WordForward, &ti.KeyMap.WordBackward,
		&ti.KeyMap.DeleteWordBackward, &ti.KeyMap.DeleteWordForward,
	} {
		b.SetEnabled(false)
	}
	ti.SetStyles(pickerQueryStyles())
	ti.Focus()
	return pickerQuery{input: &ti}
}

// pickerQueryStyles keeps the typed query unstyled, as the picker headers drew
// it, and makes the cursor block deterministic so View can be memoized.
func pickerQueryStyles() textinput.Styles {
	styles := textinput.DefaultDarkStyles()
	styles.Focused.Text = lipgloss.NewStyle()
	styles.Cursor.Blink = false
	return styles
}

// textInput returns a copy of the underlying input. A zero pickerQuery (a zero
// overlay) reports a zero input rather than panicking.
func (q pickerQuery) textInput() textinput.Model {
	if q.input == nil {
		return textinput.Model{}
	}
	return *q.input
}

// Value returns the query text.
func (q pickerQuery) Value() string { return q.textInput().Value() }

// Position returns the cursor position in runes.
func (q pickerQuery) Position() int { return q.textInput().Position() }

// SetValue replaces the query text and moves the cursor to its end.
func (q *pickerQuery) SetValue(value string) {
	next := q.textInput()
	next.SetValue(value)
	next.CursorEnd()
	q.input = &next
}

// Reset clears the query text.
func (q *pickerQuery) Reset() {
	if q.input == nil {
		*q = newPickerQuery()
		return
	}
	q.SetValue("")
}

// Update applies msg and reports whether the query text changed. Word-editing
// keys take the shared bash/fish rules; every other key, paste included, goes
// to the textinput.
func (q pickerQuery) Update(msg tea.Msg) (pickerQuery, bool) {
	ti := q.textInput()
	before := ti.Value()
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		if action := classifyWordEditKey(keyMsg); action != wordEditNone {
			out, pos := applyWordEdit([]rune(before), ti.Position(), action)
			ti.SetValue(string(out))
			ti.SetCursor(pos)
			q.input = &ti
			return q, ti.Value() != before
		}
	}
	// The textinput's only command is a ctrl+v clipboard read, which pickers do
	// not use.
	ti, _ = ti.Update(msg)
	q.input = &ti
	return q, ti.Value() != before
}

// View renders the picker header: prefix, then the query with its cursor, or
// hint verbatim when the query is empty. width is the whole header width and a
// longer query scrolls inside it. hint is pre-styled because pickers show the
// highlighted entry in the accent style or a muted placeholder.
func (q pickerQuery) View(width int, prefix, hint string) string {
	line := prefix + " "
	ti := q.textInput()
	if ti.Value() == "" {
		return line + hint
	}
	ti.SetWidth(max(0, width-lipgloss.Width(line)-1)) // one column for the cursor
	ti.SetCursor(ti.Position())                       // refit the viewport to this width
	return line + strings.TrimRight(ti.View(), " ")
}
