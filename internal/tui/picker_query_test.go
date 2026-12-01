package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestNewPickerQueryDefaults(t *testing.T) {
	t.Parallel()
	q := newPickerQuery()
	if got := q.Value(); got != "" {
		t.Fatalf("Value = %q, want empty", got)
	}
	if got := q.Position(); got != 0 {
		t.Fatalf("Position = %d, want 0", got)
	}
	if got := q.input.Prompt; got != "" {
		t.Fatalf("Prompt = %q, want empty", got)
	}
	if got := q.input.CharLimit; got != pickerQueryCharLimit {
		t.Fatalf("CharLimit = %d, want %d", got, pickerQueryCharLimit)
	}
	if !q.input.Focused() {
		t.Fatal("new picker query must be focused")
	}
	if q.input.KeyMap.DeleteWordBackward.Enabled() || q.input.KeyMap.DeleteWordForward.Enabled() {
		t.Fatal("textinput word delete bindings must be disabled")
	}
	if q.input.KeyMap.WordBackward.Enabled() || q.input.KeyMap.WordForward.Enabled() {
		t.Fatal("textinput word movement bindings must be disabled")
	}
}

func TestPickerQuerySetValueAndReset(t *testing.T) {
	t.Parallel()
	q := newPickerQuery()
	q.SetValue("abc")
	if got := q.Value(); got != "abc" {
		t.Fatalf("Value = %q, want abc", got)
	}
	if got := q.Position(); got != 3 {
		t.Fatalf("Position = %d, want the end of the value", got)
	}
	q.Reset()
	if got := q.Value(); got != "" {
		t.Fatalf("Value after Reset = %q, want empty", got)
	}
	if got := q.Position(); got != 0 {
		t.Fatalf("Position after Reset = %d, want 0", got)
	}
}

func TestPickerQueryUpdateReportsValueChanges(t *testing.T) {
	t.Parallel()
	q := newPickerQuery()

	next, changed := q.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !changed {
		t.Fatal("typing a rune must report a value change")
	}
	q = next

	next, changed = q.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if changed {
		t.Fatal("moving the cursor must not report a value change")
	}
	q = next
	if got := q.Position(); got != 0 {
		t.Fatalf("Position after left = %d, want 0", got)
	}

	next, changed = q.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if changed {
		t.Fatal("backspace at the start of the query must not report a value change")
	}
	_ = next
}

func TestPickerQueryUpdateInsertsAtCursor(t *testing.T) {
	t.Parallel()
	q := newPickerQuery()
	q.SetValue("ac")
	q = mustPickerUpdate(t, q, tea.KeyPressMsg{Code: tea.KeyLeft}, false)
	q = mustPickerUpdate(t, q, tea.KeyPressMsg{Code: 'b', Text: "b"}, true)
	if got := q.Value(); got != "abc" {
		t.Fatalf("Value = %q, want abc", got)
	}
	if got := q.Position(); got != 2 {
		t.Fatalf("Position = %d, want 2", got)
	}
}

func TestPickerQueryUpdatePastes(t *testing.T) {
	t.Parallel()
	q := newPickerQuery()
	q.SetValue("ab")
	q = mustPickerUpdate(t, q, tea.KeyPressMsg{Code: tea.KeyLeft}, false)
	q = mustPickerUpdate(t, q, tea.PasteMsg{Content: "XY\nZ"}, true)
	// Newlines are collapsed to spaces so the query stays single line.
	if got := q.Value(); got != "aXY Zb" {
		t.Fatalf("Value = %q, want %q", got, "aXY Zb")
	}
}

func TestPickerQueryUpdateCapsValueLength(t *testing.T) {
	t.Parallel()
	q := newPickerQuery()
	q = mustPickerUpdate(t, q, tea.PasteMsg{Content: strings.Repeat("x", pickerQueryCharLimit+50)}, true)
	if got := len([]rune(q.Value())); got != pickerQueryCharLimit {
		t.Fatalf("value length = %d, want %d", got, pickerQueryCharLimit)
	}
}

func TestPickerQueryWordEditing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		value     string
		cursorAt  int // -1 means end of value
		key       tea.KeyPressMsg
		wantValue string
		wantPos   int
	}{
		{
			name:      "ctrl+w kills the path component",
			value:     "see @internal/tui/model.go",
			cursorAt:  -1,
			key:       tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl},
			wantValue: "see @internal/tui/",
			wantPos:   len("see @internal/tui/"),
		},
		{
			name:      "alt+backspace kills the word",
			value:     "see @internal/tui/model_view.go",
			cursorAt:  -1,
			key:       tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt},
			wantValue: "see @internal/tui/model_view.",
			wantPos:   len("see @internal/tui/model_view."),
		},
		{
			name:      "ctrl+backspace deletes the whole word",
			value:     "fix foo-bar now",
			cursorAt:  -1,
			key:       tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModCtrl},
			wantValue: "fix foo-bar ",
			wantPos:   len("fix foo-bar "),
		},
		{
			name:      "ctrl+u deletes to the start",
			value:     "foo bar",
			cursorAt:  -1,
			key:       tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl},
			wantValue: "",
			wantPos:   0,
		},
		{
			name:      "ctrl+k deletes to the end",
			value:     "foo bar",
			cursorAt:  4,
			key:       tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl},
			wantValue: "foo ",
			wantPos:   4,
		},
		{
			name:      "alt+b moves back one word",
			value:     "fix foo-bar now",
			cursorAt:  -1,
			key:       tea.KeyPressMsg{Code: 'b', Mod: tea.ModAlt},
			wantValue: "fix foo-bar now",
			wantPos:   len("fix foo-bar "),
		},
		{
			name:      "alt+f moves forward one word",
			value:     "fix foo-bar now",
			cursorAt:  0,
			key:       tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt},
			wantValue: "fix foo-bar now",
			wantPos:   3,
		},
		{
			name:      "home moves to the start",
			value:     "abc",
			cursorAt:  -1,
			key:       tea.KeyPressMsg{Code: tea.KeyHome},
			wantValue: "abc",
			wantPos:   0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := newPickerQuery()
			q.SetValue(tc.value)
			if tc.cursorAt >= 0 {
				q.input.SetCursor(tc.cursorAt)
			}
			q = mustPickerUpdate(t, q, tc.key, tc.wantValue != tc.value)
			if got := q.Value(); got != tc.wantValue {
				t.Fatalf("Value = %q, want %q", got, tc.wantValue)
			}
			if got := q.Position(); got != tc.wantPos {
				t.Fatalf("Position = %d, want %d", got, tc.wantPos)
			}
		})
	}
}

func TestPickerQueryView(t *testing.T) {
	t.Parallel()
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff0000"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#808080"))

	empty := newPickerQuery()
	if got, want := stripANSI(empty.View(40, accent.Render("@"), muted.Render("search files"))), "@ search files"; got != want {
		t.Fatalf("empty view = %q, want %q", got, want)
	}

	typed := newPickerQuery()
	typed.SetValue("model")
	view := typed.View(40, accent.Render("@"), muted.Render("search files"))
	if got := stripANSI(view); !strings.HasPrefix(got, "@ model") {
		t.Fatalf("typed view = %q, want the query after the prefix", got)
	}
	if again := typed.View(40, accent.Render("@"), muted.Render("search files")); again != view {
		t.Fatal("View must be deterministic for render memoization")
	}
	if got := lipgloss.Width(view); got > 40 {
		t.Fatalf("view width = %d, want at most 40", got)
	}

	long := newPickerQuery()
	long.SetValue(strings.Repeat("abcdefghij", 10))
	longView := long.View(30, "@", "hint")
	if got := lipgloss.Width(longView); got > 30 {
		t.Fatalf("long query view width = %d, want at most 30", got)
	}
	if !strings.Contains(stripANSI(longView), "abcdefghij") {
		t.Fatalf("long query view = %q, want the tail of the query", stripANSI(longView))
	}
}

// mustPickerUpdate applies msg and asserts whether the query value changed.
func mustPickerUpdate(t *testing.T, q pickerQuery, msg tea.Msg, wantChanged bool) pickerQuery {
	t.Helper()
	next, changed := q.Update(msg)
	if changed != wantChanged {
		t.Fatalf("Update(%v) changed = %v, want %v", msg, changed, wantChanged)
	}
	return next
}
