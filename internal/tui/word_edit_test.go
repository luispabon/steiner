package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestClassifyWordEditKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		msg  tea.KeyPressMsg
		want wordEditAction
	}{
		{"alt+backspace", tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt}, wordEditDeleteBack},
		{"ctrl+alt+h", tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl | tea.ModAlt}, wordEditDeleteBack},
		{"ctrl+backspace", tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModCtrl}, wordEditDeleteBack},
		{"ctrl+w", tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}, wordEditDeletePathBack},
		{"alt+d", tea.KeyPressMsg{Code: 'd', Mod: tea.ModAlt}, wordEditDeleteForward},
		{"alt+delete", tea.KeyPressMsg{Code: tea.KeyDelete, Mod: tea.ModAlt}, wordEditDeleteForward},
		{"ctrl+delete", tea.KeyPressMsg{Code: tea.KeyDelete, Mod: tea.ModCtrl}, wordEditDeleteForward},
		{"alt+b", tea.KeyPressMsg{Code: 'b', Mod: tea.ModAlt}, wordEditMoveBack},
		{"alt+left", tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModAlt}, wordEditMoveBack},
		{"ctrl+left", tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl}, wordEditMoveBack},
		{"alt+f", tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt}, wordEditMoveForward},
		{"alt+right", tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModAlt}, wordEditMoveForward},
		{"ctrl+right", tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl}, wordEditMoveForward},
		{"plain backspace", tea.KeyPressMsg{Code: tea.KeyBackspace}, wordEditNone},
		{"ctrl+h", tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl}, wordEditNone},
		{"ctrl+k", tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl}, wordEditNone},
		{"plain left", tea.KeyPressMsg{Code: tea.KeyLeft}, wordEditNone},
		{"alt+x", tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt}, wordEditNone},
		{"shift+alt+left", tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModAlt | tea.ModShift}, wordEditNone},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := classifyWordEditKey(tc.msg); got != tc.want {
				t.Errorf("classifyWordEditKey(%q) = %d, want %d", tc.msg.String(), got, tc.want)
			}
		})
	}
}

// TestApplyWordEditSequences replays the D2 worked examples and the forward
// and path-component counterparts.
func TestApplyWordEditSequences(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		input  string
		pos    int // -1 places the cursor at the end of input
		action wordEditAction
		want   []string
	}{
		{
			name:   "bash backward-kill-word over a path",
			input:  "see @internal/tui/model_view.go",
			pos:    -1,
			action: wordEditDeleteBack,
			want:   []string{"see @internal/tui/model_view.", "see @internal/tui/model_", "see @internal/tui/"},
		},
		{
			name:   "bash backward-kill-word over hyphenated words",
			input:  "fix foo-bar now",
			pos:    -1,
			action: wordEditDeleteBack,
			want:   []string{"fix foo-bar ", "fix foo-", "fix "},
		},
		{
			name:   "fish path component delete",
			input:  "see @internal/tui/model.go now",
			pos:    len([]rune("see @internal/tui/model.go")),
			action: wordEditDeletePathBack,
			want:   []string{"see @internal/tui/ now", "see @internal/ now", "see @ now", "see  now"},
		},
		{
			name:   "fish path component delete skips trailing whitespace",
			input:  "fix the bug ",
			pos:    -1,
			action: wordEditDeletePathBack,
			want:   []string{"fix the "},
		},
		{
			name:   "bash kill-word forward",
			input:  "fix foo-bar now",
			pos:    0,
			action: wordEditDeleteForward,
			want:   []string{" foo-bar now", "-bar now", " now"},
		},
		{
			name:   "bash kill-word forward over punctuation",
			input:  "foo.bar",
			pos:    0,
			action: wordEditDeleteForward,
			want:   []string{".bar", ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runes := []rune(tc.input)
			pos := tc.pos
			if pos < 0 {
				pos = len(runes)
			}
			for i, want := range tc.want {
				got, nextPos := applyWordEdit(runes, pos, tc.action)
				if string(got) != want {
					t.Fatalf("step %d: got %q, want %q", i+1, string(got), want)
				}
				if tc.action == wordEditDeleteBack && nextPos != len([]rune(want)) {
					t.Fatalf("step %d: cursor = %d, want %d", i+1, nextPos, len([]rune(want)))
				}
				runes, pos = got, nextPos
			}
		})
	}
}

func TestApplyWordEditEdges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		input      string
		pos        int
		action     wordEditAction
		want       string
		wantCursor int
	}{
		{"empty delete back", "", 0, wordEditDeleteBack, "", 0},
		{"empty delete path", "", 0, wordEditDeletePathBack, "", 0},
		{"empty delete forward", "", 0, wordEditDeleteForward, "", 0},
		{"empty move back", "", 0, wordEditMoveBack, "", 0},
		{"empty move forward", "", 0, wordEditMoveForward, "", 0},
		{"delete back at zero", "alpha", 0, wordEditDeleteBack, "alpha", 0},
		{"delete forward past end", "alpha", 10, wordEditDeleteForward, "alpha", 5},
		{"only separators delete back", "---", 3, wordEditDeleteBack, "", 0},
		{"only separators delete path", "@/=:@", 5, wordEditDeletePathBack, "", 0},
		{"unicode letters delete back", "héllo wörld", 11, wordEditDeleteBack, "héllo ", 6},
		{"unicode delete path", "héllo/wörld", 11, wordEditDeletePathBack, "héllo/", 6},
		{"trailing whitespace delete path", "path/to/file   ", 15, wordEditDeletePathBack, "path/to/", 8},
		{"whitespace only delete path", "   ", 3, wordEditDeletePathBack, "", 0},
		{"underscore splits words", "foo_bar", 7, wordEditDeleteBack, "foo_", 4},
		{"digit word", "item1", 5, wordEditDeleteBack, "", 0},
		{"delete forward at end", "alpha", 5, wordEditDeleteForward, "alpha", 5},
		{"move back at zero", "alpha", 0, wordEditMoveBack, "alpha", 0},
		{"move forward at end", "alpha", 5, wordEditMoveForward, "alpha", 5},
		{"move back over punctuation", "foo-bar", 7, wordEditMoveBack, "foo-bar", 4},
		{"move forward over punctuation", "foo-bar", 0, wordEditMoveForward, "foo-bar", 3},
		{"negative position clamps", "alpha", -3, wordEditDeleteForward, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, pos := applyWordEdit([]rune(tc.input), tc.pos, tc.action)
			if string(got) != tc.want {
				t.Fatalf("value = %q, want %q", string(got), tc.want)
			}
			if pos != tc.wantCursor {
				t.Fatalf("cursor = %d, want %d", pos, tc.wantCursor)
			}
		})
	}
}

func TestWordBoundaryHelpers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		pos   int
		start int
		end   int
		path  int
	}{
		{"empty", "", 0, 0, 0, 0},
		{"word end", "alpha beta", 10, 6, 10, 6},
		{"word middle", "alpha beta", 8, 6, 10, 6},
		{"word start", "alpha beta", 6, 0, 10, 0},
		{"separator run", "foo.-bar", 4, 0, 8, 0},
		{"underscore is not a path separator", "foo_bar", 7, 4, 7, 0},
		{"unicode word", "héllo wörld", 11, 6, 11, 6},
		{"path separators", "dir/file.go", 11, 9, 11, 4},
		{"path at separator", "dir/file", 4, 0, 8, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runes := []rune(tc.input)
			if got := bashWordStartBefore(runes, tc.pos); got != tc.start {
				t.Errorf("bashWordStartBefore = %d, want %d", got, tc.start)
			}
			if got := bashWordEndAfter(runes, tc.pos); got != tc.end {
				t.Errorf("bashWordEndAfter = %d, want %d", got, tc.end)
			}
			if got := pathComponentStartBefore(runes, tc.pos); got != tc.path {
				t.Errorf("pathComponentStartBefore = %d, want %d", got, tc.path)
			}
		})
	}
}
