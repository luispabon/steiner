package tui

import (
	"regexp"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

func TestHandleUpdateCheckResultMsg(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		msg               updateCheckResultMsg
		wantAvailable     bool
		wantLatestVersion string
	}{
		{
			name:              "update available sets sidebar fields",
			msg:               updateCheckResultMsg{latestVersion: "v9.9.9", available: true},
			wantAvailable:     true,
			wantLatestVersion: "v9.9.9",
		},
		{
			name:              "no update leaves sidebar fields at zero value",
			msg:               updateCheckResultMsg{latestVersion: "v9.9.9", available: false},
			wantAvailable:     false,
			wantLatestVersion: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{}
			m.handleUpdateCheckResultMsg(tc.msg)
			if m.sidebar.updateAvailable != tc.wantAvailable {
				t.Errorf("sidebar.updateAvailable = %v, want %v", m.sidebar.updateAvailable, tc.wantAvailable)
			}
			if m.sidebar.latestVersion != tc.wantLatestVersion {
				t.Errorf("sidebar.latestVersion = %q, want %q", m.sidebar.latestVersion, tc.wantLatestVersion)
			}
		})
	}
}

func TestPasteToPickerQueryRoutesEachPicker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		open   func(*Model)
		query  func(*Model) string
		isOpen func(*Model) bool
	}{
		{
			name: "model picker",
			open: func(m *Model) {
				m.modelPicker = m.modelPicker.Open([]string{"alpha", "beta"}, "alpha")
			},
			query:  func(m *Model) string { return m.modelPicker.query.Value() },
			isOpen: func(m *Model) bool { return m.modelPicker.IsOpen() },
		},
		{
			name: "session picker",
			open: func(m *Model) {
				m.sessionPicker = m.sessionPicker.Open([]session.IndexEntry{
					{ID: "s1", Title: "alpha"},
					{ID: "s2", Title: "beta"},
				})
			},
			query:  func(m *Model) string { return m.sessionPicker.query.Value() },
			isOpen: func(m *Model) bool { return m.sessionPicker.IsOpen() },
		},
		{
			name: "sub-agent picker",
			open: func(m *Model) {
				m.subAgentPicker = m.subAgentPicker.Open(func(string) []subAgentPickerRow { return nil })
			},
			query:  func(m *Model) string { return m.subAgentPicker.query.Value() },
			isOpen: func(m *Model) bool { return m.subAgentPicker.IsOpen() },
		},
		{
			name: "oneshot resume picker",
			open: func(m *Model) {
				m.oneshotResumePicker = m.oneshotResumePicker.Open([]oneshot.ResumableRun{
					{RunID: "run-1", Task: "alpha", ResumePhase: "draft"},
				})
			},
			query:  func(m *Model) string { return m.oneshotResumePicker.query.Value() },
			isOpen: func(m *Model) bool { return m.oneshotResumePicker.IsOpen() },
		},
		{
			name: "plan picker",
			open: func(m *Model) {
				m.planPicker = m.planPicker.Open("/plan")
			},
			query:  func(m *Model) string { return m.planPicker.query.Value() },
			isOpen: func(m *Model) bool { return m.planPicker.IsOpen() },
		},
		{
			name: "accent picker",
			open: func(m *Model) {
				m.accentPicker = m.accentPicker.Open("amber")
			},
			query:  func(m *Model) string { return m.accentPicker.query.Value() },
			isOpen: func(m *Model) bool { return m.accentPicker.IsOpen() },
		},
		{
			name: "reasoning picker",
			open: func(m *Model) {
				m.reasoningPicker = m.reasoningPicker.Open(
					"gpt-5",
					provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "high"}},
					provider.ReasoningOverride{},
					"",
				)
			},
			query:  func(m *Model) string { return m.reasoningPicker.query.Value() },
			isOpen: func(m *Model) bool { return m.reasoningPicker.IsOpen() },
		},
		{
			name: "profile picker",
			open: func(m *Model) {
				m.profilePicker = m.profilePicker.Open([]string{"default", "fast"}, "default")
			},
			query:  func(m *Model) string { return m.profilePicker.query.Value() },
			isOpen: func(m *Model) bool { return m.profilePicker.IsOpen() },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
			m.input.SetValue("draft")
			tc.open(m)

			cmd, ok := m.pasteToPickerQuery(tea.PasteMsg{Content: "pasted"})
			if !ok {
				t.Fatal("pasteToPickerQuery returned ok=false, want the open picker to consume the paste")
			}
			if cmd != nil {
				t.Fatalf("pasteToPickerQuery returned cmd=%v, want nil", cmd)
			}
			if got := tc.query(m); got != "pasted" {
				t.Errorf("picker query = %q, want %q", got, "pasted")
			}
			if !tc.isOpen(m) {
				t.Error("picker closed on paste, want it to stay open")
			}
			if got := m.input.Value(); got != "draft" {
				t.Errorf("composer = %q, want %q", got, "draft")
			}
		})
	}
}

func TestPasteToPickerQueryPrecedence(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m.input.SetValue("draft")
	m.modelPicker = m.modelPicker.Open([]string{"alpha"}, "alpha")
	m.sessionPicker = m.sessionPicker.Open([]session.IndexEntry{{ID: "s1", Title: "alpha"}})
	m.subAgentPicker = m.subAgentPicker.Open(func(string) []subAgentPickerRow { return nil })
	m.oneshotResumePicker = m.oneshotResumePicker.Open([]oneshot.ResumableRun{{RunID: "run-1", Task: "alpha"}})
	m.planPicker = m.planPicker.Open("/plan")
	m.accentPicker = m.accentPicker.Open("amber")
	m.reasoningPicker = m.reasoningPicker.Open(
		"gpt-5",
		provider.ReasoningCapabilities{SupportedEfforts: []string{"low"}},
		provider.ReasoningOverride{},
		"",
	)
	m.profilePicker = m.profilePicker.Open([]string{"default", "fast"}, "default")
	contentWidth := m.contentWidth()
	if layout := m.profilePicker.layout(contentWidth, m.height, m.overlayAnchorOffset(contentWidth)); !layout.valid {
		t.Fatalf("setup: profile picker layout invalid: %+v", layout)
	}

	steps := []struct {
		name    string
		content string
		query   func(*Model) string
		close   func(*Model)
	}{
		{
			name:    "model picker wins first",
			content: "model-paste",
			query:   func(m *Model) string { return m.modelPicker.query.Value() },
			close:   func(m *Model) { m.modelPicker = m.modelPicker.Close() },
		},
		{
			name:    "session picker wins after model picker closes",
			content: "session-paste",
			query:   func(m *Model) string { return m.sessionPicker.query.Value() },
			close:   func(m *Model) { m.sessionPicker = m.sessionPicker.Close() },
		},
		{
			name:    "sub-agent picker wins after session picker closes",
			content: "sub-agent-paste",
			query:   func(m *Model) string { return m.subAgentPicker.query.Value() },
			close:   func(m *Model) { m.subAgentPicker = m.subAgentPicker.Close() },
		},
		{
			name:    "oneshot resume picker wins after sub-agent picker closes",
			content: "oneshot-paste",
			query:   func(m *Model) string { return m.oneshotResumePicker.query.Value() },
			close:   func(m *Model) { m.oneshotResumePicker = m.oneshotResumePicker.Close() },
		},
		{
			name:    "plan picker wins after oneshot resume picker closes",
			content: "plan-paste",
			query:   func(m *Model) string { return m.planPicker.query.Value() },
			close:   func(m *Model) { m.planPicker = m.planPicker.Close() },
		},
		{
			name:    "accent picker wins after plan picker closes",
			content: "accent-paste",
			query:   func(m *Model) string { return m.accentPicker.query.Value() },
			close:   func(m *Model) { m.accentPicker = m.accentPicker.Close() },
		},
		{
			name:    "reasoning picker wins after accent picker closes",
			content: "reasoning-paste",
			query:   func(m *Model) string { return m.reasoningPicker.query.Value() },
			close:   func(m *Model) { m.reasoningPicker = m.reasoningPicker.Close() },
		},
		{
			name:    "profile picker wins after reasoning picker closes",
			content: "profile-paste",
			query:   func(m *Model) string { return m.profilePicker.query.Value() },
		},
	}

	for _, step := range steps {
		cmd, ok := m.pasteToPickerQuery(tea.PasteMsg{Content: step.content})
		if !ok {
			t.Fatalf("%s: pasteToPickerQuery returned ok=false", step.name)
		}
		if cmd != nil {
			t.Fatalf("%s: pasteToPickerQuery returned cmd=%v, want nil", step.name, cmd)
		}
		if got := step.query(m); got != step.content {
			t.Fatalf("%s: picker query = %q, want %q", step.name, got, step.content)
		}
		if step.close != nil {
			step.close(m)
		}
	}
	if got := m.input.Value(); got != "draft" {
		t.Errorf("composer = %q, want %q", got, "draft")
	}
}

func TestPasteToPickerQueryProfileInvalidLayoutConsumesPaste(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 20, Height: 5})
	m.input.SetValue("draft")
	m.profilePicker = m.profilePicker.Open([]string{"default", "fast"}, "default")

	contentWidth := m.contentWidth()
	if layout := m.profilePicker.layout(contentWidth, m.height, m.overlayAnchorOffset(contentWidth)); layout.valid {
		t.Fatalf("setup: profile picker layout must be invalid, got %+v", layout)
	}
	selection := m.profilePicker.selection

	cmd, ok := m.pasteToPickerQuery(tea.PasteMsg{Content: "fa"})
	if !ok {
		t.Fatal("pasteToPickerQuery returned ok=false, want the invalid-layout picker to consume the paste")
	}
	if cmd != nil {
		t.Fatalf("pasteToPickerQuery returned cmd=%v, want nil", cmd)
	}
	if got := m.profilePicker.query.Value(); got != "" {
		t.Errorf("profile query = %q, want empty", got)
	}
	if m.profilePicker.selection != selection {
		t.Errorf("profile selection = %d, want unchanged %d", m.profilePicker.selection, selection)
	}
	if !m.profilePicker.IsOpen() {
		t.Error("profile picker closed on paste, want it to stay open")
	}
	if got := m.input.Value(); got != "draft" {
		t.Errorf("composer = %q, want %q", got, "draft")
	}
}

func TestPasteToPickerQueryFallsBackToComposer(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

	paste := tea.PasteMsg{Content: "hello"}
	cmd, ok := m.pasteToPickerQuery(paste)
	if ok {
		t.Fatal("pasteToPickerQuery returned ok=true with no picker open, want fallback")
	}
	if cmd != nil {
		t.Fatalf("pasteToPickerQuery returned cmd=%v, want nil", cmd)
	}
	if got := m.input.Value(); got != "" {
		t.Fatalf("composer = %q after direct fallback call, want empty", got)
	}

	m = updateModel(t, m, paste)
	if got := m.input.Value(); got != "hello" {
		t.Errorf("composer = %q, want %q after paste dispatch", got, "hello")
	}
}

func TestTokenBoundsAtVisualColumnEdges(t *testing.T) {
	t.Parallel()
	line := "你好 http://example.com next"
	starts, widths, total := visualColumns([]rune(line))
	wantStart := starts[3]
	wantEnd := starts[20] + widths[20]
	if wantStart != 5 || wantEnd != 23 || total != 28 {
		t.Fatalf("setup: visualColumns gave start=%d end=%d total=%d, want 5 23 28", wantStart, wantEnd, total)
	}

	tests := []struct {
		name         string
		col          int
		wantStartCol int
		wantEndCol   int
		wantOk       bool
	}{
		{
			name:   "column before token start is excluded",
			col:    wantStart - 1,
			wantOk: false,
		},
		{
			name:         "column at visual token start is inclusive",
			col:          wantStart,
			wantStartCol: wantStart,
			wantEndCol:   wantEnd,
			wantOk:       true,
		},
		{
			name:         "column on last visual cell is inclusive",
			col:          wantEnd - 1,
			wantStartCol: wantStart,
			wantEndCol:   wantEnd,
			wantOk:       true,
		},
		{
			name:   "column at exclusive visual end is excluded",
			col:    wantEnd,
			wantOk: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotStart, gotEnd, gotOk := tokenBoundsAt(line, tc.col, urlRegex, false)
			if gotStart != tc.wantStartCol || gotEnd != tc.wantEndCol || gotOk != tc.wantOk {
				t.Errorf("tokenBoundsAt(%q, %d) = (%d, %d, %v); want (%d, %d, %v)",
					line, tc.col, gotStart, gotEnd, gotOk, tc.wantStartCol, tc.wantEndCol, tc.wantOk)
			}
		})
	}
}

func TestTokenBoundsAtOutOfRange(t *testing.T) {
	t.Parallel()
	line := "ab /tmp/x y"
	tests := []struct {
		name string
		col  int
	}{
		{name: "negative column", col: -1},
		{name: "far negative column", col: -5},
		{name: "column at visual width", col: 11},
		{name: "column past visual width", col: 12},
		{name: "far past visual width", col: 999},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotStart, gotEnd, gotOk := tokenBoundsAt(line, tc.col, pathRegex, true)
			if gotStart != 0 || gotEnd != 0 || gotOk {
				t.Errorf("tokenBoundsAt(%q, %d) = (%d, %d, %v); want (0, 0, false)",
					line, tc.col, gotStart, gotEnd, gotOk)
			}
		})
	}
}

func TestTokenBoundsAtTrailingPunctuation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		line         string
		col          int
		re           *regexp.Regexp
		requireBound bool
		wantStartCol int
		wantEndCol   int
		wantOk       bool
	}{
		{
			name:         "URL followed by comma trims comma",
			line:         "see http://example.com, ok",
			col:          22,
			re:           urlRegex,
			wantStartCol: 4,
			wantEndCol:   22,
			wantOk:       true,
		},
		{
			name:   "column at exclusive end after trimmed comma is excluded",
			line:   "see http://example.com, ok",
			col:    23,
			re:     urlRegex,
			wantOk: false,
		},
		{
			name:         "URL followed by punctuation run trims every listed character",
			line:         `http://x.test.,;:!?)]}"'`,
			col:          23,
			re:           urlRegex,
			wantStartCol: 0,
			wantEndCol:   13,
			wantOk:       true,
		},
		{
			name:         "path followed by period trims period",
			line:         "see /home/a.txt.",
			col:          15,
			re:           pathRegex,
			requireBound: true,
			wantStartCol: 4,
			wantEndCol:   15,
			wantOk:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotStart, gotEnd, gotOk := tokenBoundsAt(tc.line, tc.col, tc.re, tc.requireBound)
			if gotStart != tc.wantStartCol || gotEnd != tc.wantEndCol || gotOk != tc.wantOk {
				t.Errorf("tokenBoundsAt(%q, %d) = (%d, %d, %v); want (%d, %d, %v)",
					tc.line, tc.col, gotStart, gotEnd, gotOk, tc.wantStartCol, tc.wantEndCol, tc.wantOk)
			}
		})
	}
}

// TestPathBoundsAtPunctuationOnlyToken covers path matches made entirely of
// trailing punctuation: trimming leaves a zero-width range at the token start.
func TestPathBoundsAtPunctuationOnlyToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		line         string
		col          int
		wantStartCol int
		wantEndCol   int
		wantOk       bool
	}{
		{
			name:         "single dot token",
			line:         ".",
			col:          0,
			wantStartCol: 0,
			wantEndCol:   0,
			wantOk:       true,
		},
		{
			name:         "double dot token",
			line:         "..",
			col:          0,
			wantStartCol: 0,
			wantEndCol:   0,
			wantOk:       true,
		},
		{
			name:         "inline single dot token",
			line:         "a . b",
			col:          2,
			wantStartCol: 2,
			wantEndCol:   2,
			wantOk:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotStart, gotEnd, gotOk := pathBoundsAt(tc.line, tc.col)
			if gotStart != tc.wantStartCol || gotEnd != tc.wantEndCol || gotOk != tc.wantOk {
				t.Errorf("pathBoundsAt(%q, %d) = (%d, %d, %v); want (%d, %d, %v)",
					tc.line, tc.col, gotStart, gotEnd, gotOk, tc.wantStartCol, tc.wantEndCol, tc.wantOk)
			}
		})
	}
}

func TestTokenBoundsAtBoundaryModes(t *testing.T) {
	t.Parallel()
	boxPrefix := "│"
	_, _, boxPrefixWidth := visualColumns([]rune(boxPrefix))
	boxToken := "/home/a"
	boxLine := boxPrefix + boxToken
	boxCol := boxPrefixWidth + 1
	boxStart := boxPrefixWidth
	boxEnd := boxPrefixWidth + len([]rune(boxToken))
	tests := []struct {
		name         string
		line         string
		col          int
		re           *regexp.Regexp
		requireBound bool
		wantStartCol int
		wantEndCol   int
		wantOk       bool
	}{
		{
			name:         "URL token rejects non-boundary prefix when boundary is required",
			line:         "xhttp://example.com",
			col:          5,
			re:           urlRegex,
			requireBound: true,
			wantOk:       false,
		},
		{
			name:         "URL token ignores non-boundary prefix without boundary requirement",
			line:         "xhttp://example.com",
			col:          5,
			re:           urlRegex,
			requireBound: false,
			wantStartCol: 1,
			wantEndCol:   19,
			wantOk:       true,
		},
		{
			name:         "path token rejects embedded match",
			line:         "x/home",
			col:          2,
			re:           pathRegex,
			requireBound: true,
			wantOk:       false,
		},
		{
			name:         "path token accepts embedded match without boundary check",
			line:         "x/home",
			col:          2,
			re:           pathRegex,
			requireBound: false,
			wantStartCol: 1,
			wantEndCol:   6,
			wantOk:       true,
		},
		{
			name:         "path token accepts opening parenthesis boundary",
			line:         "(/home/a)",
			col:          2,
			re:           pathRegex,
			requireBound: true,
			wantStartCol: 1,
			wantEndCol:   8,
			wantOk:       true,
		},
		{
			name:         "path token accepts box drawing boundary",
			line:         boxLine,
			col:          boxCol,
			re:           pathRegex,
			requireBound: true,
			wantStartCol: boxStart,
			wantEndCol:   boxEnd,
			wantOk:       true,
		},
		{
			name:         "path token accepts colon boundary",
			line:         "path:/home/a",
			col:          6,
			re:           pathRegex,
			requireBound: true,
			wantStartCol: 5,
			wantEndCol:   12,
			wantOk:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotStart, gotEnd, gotOk := tokenBoundsAt(tc.line, tc.col, tc.re, tc.requireBound)
			if gotStart != tc.wantStartCol || gotEnd != tc.wantEndCol || gotOk != tc.wantOk {
				t.Errorf("tokenBoundsAt(%q, %d) = (%d, %d, %v); want (%d, %d, %v)",
					tc.line, tc.col, gotStart, gotEnd, gotOk, tc.wantStartCol, tc.wantEndCol, tc.wantOk)
			}
		})
	}
}
