package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func newWordEditModel(t *testing.T) *Model {
	t.Helper()
	m := newModel(Config{}, nil)
	return updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
}

// setComposerCaret replaces the composer draft and places the caret at row,col.
func setComposerCaret(m *Model, value string, row, col int) {
	m.restoreCursorFromRuneOffset(value, cursorRuneOffset(value, row, col))
}

func altBackspaceKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt}
}

func ctrlWKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}
}

func TestComposerWordDeleteBackKeys(t *testing.T) {
	t.Parallel()
	keys := map[string]tea.KeyPressMsg{
		"alt+backspace":  altBackspaceKey(),
		"ctrl+alt+h":     {Code: 'h', Mod: tea.ModCtrl | tea.ModAlt},
		"ctrl+backspace": {Code: tea.KeyBackspace, Mod: tea.ModCtrl},
	}
	for name, key := range keys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newWordEditModel(t)
			setComposerCaret(m, "see @internal/tui/model_view.go", 0, len([]rune("see @internal/tui/model_view.go")))
			want := []string{"see @internal/tui/model_view.", "see @internal/tui/model_", "see @internal/tui/"}
			for i, w := range want {
				m = updateModel(t, m, key)
				if got := m.input.Value(); got != w {
					t.Fatalf("step %d: value = %q, want %q", i+1, got, w)
				}
				if got, wantCol := m.input.Column(), len([]rune(w)); got != wantCol {
					t.Fatalf("step %d: column = %d, want %d", i+1, got, wantCol)
				}
			}
		})
	}
}

func TestComposerWordDeletePathComponent(t *testing.T) {
	t.Parallel()
	m := newWordEditModel(t)
	setComposerCaret(m, "see @internal/tui/model.go now", 0, len([]rune("see @internal/tui/model.go")))

	want := []string{"see @internal/tui/ now", "see @internal/ now", "see @ now", "see  now"}
	for i, w := range want {
		m = updateModel(t, m, ctrlWKey())
		if got := m.input.Value(); got != w {
			t.Fatalf("step %d: value = %q, want %q", i+1, got, w)
		}
		wantCol := len([]rune("see @internal/tui/"))
		switch i {
		case 1:
			wantCol = len([]rune("see @internal/"))
		case 2:
			wantCol = len([]rune("see @"))
		case 3:
			wantCol = len([]rune("see "))
		}
		if got := m.input.Column(); got != wantCol {
			t.Fatalf("step %d: column = %d, want %d", i+1, got, wantCol)
		}
	}
}

func TestComposerWordDeleteForwardKeys(t *testing.T) {
	t.Parallel()
	keys := map[string]tea.KeyPressMsg{
		"alt+d":       {Code: 'd', Mod: tea.ModAlt},
		"alt+delete":  {Code: tea.KeyDelete, Mod: tea.ModAlt},
		"ctrl+delete": {Code: tea.KeyDelete, Mod: tea.ModCtrl},
	}
	for name, key := range keys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newWordEditModel(t)
			setComposerCaret(m, "fix foo-bar now", 0, 0)
			for i, w := range []string{" foo-bar now", "-bar now", " now"} {
				m = updateModel(t, m, key)
				if got := m.input.Value(); got != w {
					t.Fatalf("step %d: value = %q, want %q", i+1, got, w)
				}
				if got := m.input.Column(); got != 0 {
					t.Fatalf("step %d: column = %d, want 0", i+1, got)
				}
			}
		})
	}
}

func TestComposerWordMoveKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  tea.KeyPressMsg
	}{{"alt+right", tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModAlt}},
		{"ctrl+right", tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl}},
		{"alt+f", tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newWordEditModel(t)
			setComposerCaret(m, "fix the bug", 0, 0)
			for i, wantCol := range []int{3, 7, 11} {
				m = updateModel(t, m, tc.key)
				if got := m.input.Column(); got != wantCol {
					t.Fatalf("step %d: column = %d, want %d", i+1, got, wantCol)
				}
			}
			if got := m.input.Value(); got != "fix the bug" {
				t.Fatalf("moves changed value to %q", got)
			}
		})
	}
}

func TestComposerWordMoveBackKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  tea.KeyPressMsg
	}{{"alt+left", tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModAlt}},
		{"ctrl+left", tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl}},
		{"alt+b", tea.KeyPressMsg{Code: 'b', Mod: tea.ModAlt}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newWordEditModel(t)
			setComposerCaret(m, "fix the bug", 0, len([]rune("fix the bug")))
			for i, wantCol := range []int{8, 4, 0} {
				m = updateModel(t, m, tc.key)
				if got := m.input.Column(); got != wantCol {
					t.Fatalf("step %d: column = %d, want %d", i+1, got, wantCol)
				}
			}
			m = updateModel(t, m, tc.key)
			if got := m.input.Column(); got != 0 {
				t.Fatalf("column at start = %d, want 0", got)
			}
		})
	}
}

func TestComposerWordEditLineBoundaries(t *testing.T) {
	t.Parallel()
	t.Run("back delete joins lines", func(t *testing.T) {
		t.Parallel()
		m := newWordEditModel(t)
		setComposerCaret(m, "alpha beta\ngamma delta", 1, 0)
		m = updateModel(t, m, altBackspaceKey())
		if got, want := m.input.Value(), "alpha betagamma delta"; got != want {
			t.Fatalf("value = %q, want %q", got, want)
		}
		if got, want := m.input.Line(), 0; got != want {
			t.Fatalf("line = %d, want %d", got, want)
		}
		if got, want := m.input.Column(), len([]rune("alpha beta")); got != want {
			t.Fatalf("column = %d, want %d", got, want)
		}
		m = updateModel(t, m, altBackspaceKey())
		if got, want := m.input.Value(), "alpha gamma delta"; got != want {
			t.Fatalf("value after second delete = %q, want %q", got, want)
		}
	})
	t.Run("path delete joins lines", func(t *testing.T) {
		t.Parallel()
		m := newWordEditModel(t)
		setComposerCaret(m, "see @internal/\ntui", 1, 0)
		m = updateModel(t, m, ctrlWKey())
		if got, want := m.input.Value(), "see @internal/tui"; got != want {
			t.Fatalf("value = %q, want %q", got, want)
		}
	})
	t.Run("forward delete pulls up next line", func(t *testing.T) {
		t.Parallel()
		m := newWordEditModel(t)
		setComposerCaret(m, "alpha\ngamma delta", 0, len([]rune("alpha")))
		m = updateModel(t, m, tea.KeyPressMsg{Code: 'd', Mod: tea.ModAlt})
		if got, want := m.input.Value(), "alphagamma delta"; got != want {
			t.Fatalf("value = %q, want %q", got, want)
		}
	})
	t.Run("move back wraps to previous row end", func(t *testing.T) {
		t.Parallel()
		m := newWordEditModel(t)
		setComposerCaret(m, "alpha\nbeta", 1, 0)
		m = updateModel(t, m, tea.KeyPressMsg{Code: 'b', Mod: tea.ModAlt})
		if got, want := m.input.Line(), 0; got != want {
			t.Fatalf("line = %d, want %d", got, want)
		}
		if got, want := m.input.Column(), len([]rune("alpha")); got != want {
			t.Fatalf("column = %d, want %d", got, want)
		}
	})
	t.Run("move forward wraps to next row start", func(t *testing.T) {
		t.Parallel()
		m := newWordEditModel(t)
		setComposerCaret(m, "alpha\nbeta", 0, len([]rune("alpha")))
		m = updateModel(t, m, tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt})
		if got, want := m.input.Line(), 1; got != want {
			t.Fatalf("line = %d, want %d", got, want)
		}
		if got := m.input.Column(); got != 0 {
			t.Fatalf("column = %d, want 0", got)
		}
	})
}

// narrowComposerRows is a composer draft whose first two logical rows are wide
// enough to soft-wrap in a 100-column model, so visual rows outnumber logical
// rows above the caret.
func narrowComposerRows() string {
	return strings.Join([]string{strings.Repeat("x", 250), strings.Repeat("x", 250), "abc def"}, "\n")
}

func TestComposerWordEditKeepsCaretOnSoftWrappedRow(t *testing.T) {
	t.Parallel()
	m := newWordEditModel(t)
	value := narrowComposerRows()
	setComposerCaret(m, value, 2, len("abc def"))
	if got := m.input.Line(); got != 2 {
		t.Fatalf("caret row before the edit = %d, want 2", got)
	}

	m = updateModel(t, m, altBackspaceKey())
	if got, want := m.input.Value(), strings.Join([]string{strings.Repeat("x", 250), strings.Repeat("x", 250), "abc "}, "\n"); got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	if got, want := m.input.Line(), 2; got != want {
		t.Fatalf("caret row after the edit = %d, want %d", got, want)
	}
	if got, want := m.input.Column(), len("abc "); got != want {
		t.Fatalf("caret column after the edit = %d, want %d", got, want)
	}
}

func TestRestoreCursorFromRuneOffsetAcrossSoftWrappedRows(t *testing.T) {
	t.Parallel()
	m := newWordEditModel(t)
	value := narrowComposerRows()

	m.restoreCursorFromRuneOffset(value, cursorRuneOffset(value, 2, 4))
	if got, want := m.input.Line(), 2; got != want {
		t.Fatalf("caret row = %d, want %d", got, want)
	}
	if got, want := m.input.Column(), 4; got != want {
		t.Fatalf("caret column = %d, want %d", got, want)
	}
}

func TestComposerCtrlHDeletesOneRune(t *testing.T) {
	t.Parallel()
	m := newWordEditModel(t)
	setComposerCaret(m, "alpha beta", 0, len([]rune("alpha beta")))
	m = updateModel(t, m, tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl})
	if got, want := m.input.Value(), "alpha bet"; got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got, want := m.input.Value(), "alpha be"; got != want {
		t.Fatalf("value after backspace = %q, want %q", got, want)
	}
}

func TestComposerWordDeleteUsesBashWordBoundaries(t *testing.T) {
	t.Parallel()
	m := newWordEditModel(t)
	setComposerCaret(m, "foo_bar", 0, len([]rune("foo_bar")))
	m = updateModel(t, m, altBackspaceKey())
	if got, want := m.input.Value(), "foo_"; got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
}

func TestComposerWordEditResyncsFilePicker(t *testing.T) {
	t.Parallel()
	m := newModel(Config{WorkingDir: filePickerFixtureDir(t)}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updateModel(t, m, tea.KeyPressMsg{Code: '@', Text: "@"})
	for _, r := range "go" {
		m = updateModel(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if !m.filePicker.IsOpen() {
		t.Fatal("expected file picker open after @go")
	}
	m = updateModel(t, m, altBackspaceKey())
	if got, want := m.input.Value(), "@"; got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	if !m.filePicker.IsOpen() {
		t.Fatal("expected file picker to stay open")
	}
	if got := m.filePicker.query; got != "" {
		t.Fatalf("picker query = %q, want empty", got)
	}
}

func TestComposerCtrlWResyncsFilePicker(t *testing.T) {
	t.Parallel()
	m := newModel(Config{WorkingDir: filePickerFixtureDir(t)}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updateModel(t, m, tea.KeyPressMsg{Code: '@', Text: "@"})
	for _, r := range "internal/tui/" {
		m = updateModel(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if got, want := m.filePicker.query, "internal/tui/"; got != want {
		t.Fatalf("picker query = %q, want %q", got, want)
	}
	m = updateModel(t, m, ctrlWKey())
	if got, want := m.input.Value(), "@internal/"; got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	if got, want := m.filePicker.query, "internal/"; got != want {
		t.Fatalf("picker query = %q, want %q", got, want)
	}
}

func TestComposerWordDeleteKeepsImageMarker(t *testing.T) {
	t.Parallel()
	m := newWordEditModel(t)
	m.imageMarkers = []imageMarker{{label: "[img-1]"}}
	setComposerCaret(m, "see [img-1] foo", 0, len([]rune("see [img-1] foo")))
	m = updateModel(t, m, altBackspaceKey())
	if got, want := m.input.Value(), "see [img-1] "; got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	if len(m.imageMarkers) != 1 {
		t.Fatalf("imageMarkers = %d, want 1", len(m.imageMarkers))
	}
}
