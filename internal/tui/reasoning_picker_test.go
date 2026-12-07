package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestReasoningPickerOpenBuildsOptions(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{
		SupportedEfforts:      []string{"low", "medium", "high"},
		ProviderDefaultEffort: "medium",
	}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")

	if !p.IsOpen() {
		t.Fatal("expected picker to be open")
	}
	if p.modelName != "gpt-5" {
		t.Fatalf("expected modelName gpt-5, got %q", p.modelName)
	}
	// default + 3 concrete efforts
	if len(p.candidates) != 4 {
		t.Fatalf("expected 4 candidates, got %d", len(p.candidates))
	}
	if !p.candidates[0].IsProviderDefault {
		t.Fatalf("expected first candidate to be default, got %+v", p.candidates[0])
	}
	wantValues := []string{"", "low", "medium", "high"}
	for i, want := range wantValues {
		if p.candidates[i].Value != want {
			t.Errorf("candidate[%d].Value = %q, want %q", i, p.candidates[i].Value, want)
		}
	}
}

func TestReasoningPickerOmitsUnsupportedEfforts(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"medium", "high"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")

	for _, opt := range p.candidates {
		if opt.Value == "none" {
			t.Fatalf("did not expect unsupported effort 'none' in candidates: %+v", p.candidates)
		}
	}
}

func TestReasoningPickerMarksCurrentEffort(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}
	current := provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "high"}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, current, "")

	opt, ok := p.SelectedOption()
	if !ok {
		t.Fatal("expected a selected option")
	}
	if !opt.IsCurrent || opt.Value != "high" {
		t.Fatalf("expected selection to land on current effort 'high', got %+v", opt)
	}
}

func TestReasoningPickerMarksCurrentProviderDefault(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium"}}
	current := provider.ReasoningOverride{Kind: provider.ReasoningOverrideProviderDefault}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, current, "")

	opt, ok := p.SelectedOption()
	if !ok {
		t.Fatal("expected a selected option")
	}
	if !opt.IsCurrent || !opt.IsProviderDefault {
		t.Fatalf("expected selection to land on default, got %+v", opt)
	}
}

func TestReasoningPickerMarksConfiguredEffortCurrentWhenNoOverride(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "medium")

	opt, ok := p.SelectedOption()
	if !ok {
		t.Fatal("expected a selected option")
	}
	if !opt.IsCurrent || opt.Value != "medium" {
		t.Fatalf("expected selection to land on configured effort 'medium', got %+v", opt)
	}
}

func TestReasoningPickerMarksProviderDefaultCurrentWhenNoOverrideAndNoConfiguredEffort(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")

	opt, ok := p.SelectedOption()
	if !ok {
		t.Fatal("expected a selected option")
	}
	if !opt.IsCurrent || !opt.IsProviderDefault {
		t.Fatalf("expected selection to land on default, got %+v", opt)
	}
}

func TestReasoningPickerOverrideWinsOverConfiguredEffort(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}
	current := provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "high"}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, current, "medium")

	opt, ok := p.SelectedOption()
	if !ok {
		t.Fatal("expected a selected option")
	}
	if !opt.IsCurrent || opt.Value != "high" {
		t.Fatalf("expected session override to win over configured effort, got %+v", opt)
	}
}

func TestReasoningPickerFilter(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")

	msg := tea.KeyPressMsg{Code: 'h', Text: "h"}
	p, _ = p.Update(msg)

	if len(p.candidates) != 1 {
		t.Fatalf("expected 1 candidate after filtering 'h', got %d: %+v", len(p.candidates), p.candidates)
	}
	if p.candidates[0].Value != "high" {
		t.Fatalf("expected candidate 'high', got %+v", p.candidates[0])
	}
}

func TestReasoningPickerWhitespaceQueryReturnsAll(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")
	p, _ = p.Update(tea.PasteMsg{Content: " "})
	if p.query.Value() != " " {
		t.Fatalf("query = %q, want a single space", p.query.Value())
	}
	if len(p.candidates) != 4 {
		t.Fatalf("candidates = %d, want all 4 options for a blank query", len(p.candidates))
	}
}

func TestReasoningPickerHighlightsMatchedLabel(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")
	p, _ = p.Update(tea.PasteMsg{Content: "hi"})
	if len(p.candidates) != 1 || p.candidates[0].Value != "high" {
		t.Fatalf("candidates = %+v, want only high", p.candidates)
	}
	highlight := theme.HighlightStyle(theme.ColorHex(styles.AccentColor))
	// The view re-encodes styled runs per cell, so each matched rune is checked alone.
	view := p.View()
	for _, want := range []string{"h", "i"} {
		if !strings.Contains(view, highlight.Render(want)) {
			t.Fatalf("view has no highlighted %q for query hi", want)
		}
	}
}

func TestReasoningPickerCloseOnEsc(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low"}}

	p := newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "")
	p, _ = p.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	if p.IsOpen() {
		t.Fatal("expected picker to be closed after Esc")
	}
}

func TestReasoningOverrideFromOption(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  reasoningEffortOption
		want provider.ReasoningOverride
	}{
		{
			name: "default",
			opt:  reasoningEffortOption{IsProviderDefault: true},
			want: provider.ReasoningOverride{Kind: provider.ReasoningOverrideProviderDefault},
		},
		{
			name: "explicit effort",
			opt:  reasoningEffortOption{Value: "medium"},
			want: provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "medium"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := reasoningOverrideFromOption(tt.opt)
			if got != tt.want {
				t.Errorf("reasoningOverrideFromOption(%+v) = %+v, want %+v", tt.opt, got, tt.want)
			}
		})
	}
}

func TestReasoningOverrideLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		o    provider.ReasoningOverride
		want string
	}{
		{"effort", provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "medium"}, "medium"},
		{"default", provider.ReasoningOverride{Kind: provider.ReasoningOverrideProviderDefault}, "default"},
		{"none", provider.ReasoningOverride{Kind: provider.ReasoningOverrideNone}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := reasoningOverrideLabel(tt.o); got != tt.want {
				t.Errorf("reasoningOverrideLabel(%+v) = %q, want %q", tt.o, got, tt.want)
			}
		})
	}
}

// TestReasoningPickerCurrentValueStyle checks the applied effort renders as
// bold accent text independent of the focused row and of query matches, and
// leaves descriptions untouched.
func TestReasoningPickerCurrentValueStyle(t *testing.T) {
	useTrueColor(t)
	amber := strings.ToLower(theme.AccentPresets["amber"])
	styles := testStyles(amber)
	caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "medium", "high"}}
	current := provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "high"}

	focused := newReasoningPickerOverlay(styles).Open("gpt-5", caps, current, "")
	line := pickerLineWith(t, focused.render(60), "high")
	cells, start, end := pickerCellsForRun(t, line, "high")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsUnderlined(t, cells, start, end, false)
	assertPickerCellsForeground(t, cells, start, end, amber)

	// The cursor prefix keeps the focus background and stays unbolded.
	if got := cells[2].Content; got != ">" {
		t.Fatalf("cell 2 = %q, want the selection prefix", got)
	}
	assertPickerCellsBold(t, cells, 2, 4, false)
	if got, want := theme.ColorHex(cells[2].Style.Bg), theme.ColorHex(styles.PaletteItemActive.GetBackground()); got != want {
		t.Fatalf("focused prefix background = %q, want focus background %q", got, want)
	}

	// A non-current row keeps the plain foreground.
	cells, start, end = pickerCellsForRun(t, pickerLineWith(t, focused.render(60), "medium"), "medium")
	assertPickerCellsBold(t, cells, start, end, false)
	assertPickerCellsForeground(t, cells, start, end, theme.Fg)

	// The applied effort stays bold accent once the cursor leaves its row.
	unfocused, _ := focused.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if opt, ok := unfocused.SelectedOption(); !ok || opt.Value == "high" {
		t.Fatalf("selection = %+v, want cursor moved off the current effort", opt)
	}
	line = pickerLineWith(t, unfocused.render(60), "high")
	if strings.Contains(stripANSI(line), "> ") {
		t.Fatalf("current row still holds the cursor: %q", stripANSI(line))
	}
	cells, start, end = pickerCellsForRun(t, line, "high")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsForeground(t, cells, start, end, amber)

	// Matched glyphs underline on top of the bold current style, unmatched
	// glyphs stay bold without an underline.
	matched, _ := newReasoningPickerOverlay(styles).Open("gpt-5", caps, current, "").Update(tea.PasteMsg{Content: "hi"})
	line = pickerLineWith(t, matched.render(60), "high")
	cells, start, end = pickerCellsForRun(t, line, "high")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsUnderlined(t, cells, start, start+2, true)
	assertPickerCellsUnderlined(t, cells, start+2, end, false)

	// The description keeps its muted, unbolded style.
	defaultCaps := provider.ReasoningCapabilities{
		SupportedEfforts:      []string{"low", "medium", "high"},
		ProviderDefaultEffort: "medium",
	}
	defaultCurrent := provider.ReasoningOverride{Kind: provider.ReasoningOverrideProviderDefault}
	line = pickerLineWith(t, newReasoningPickerOverlay(styles).Open("gpt-5", defaultCaps, defaultCurrent, "").render(60), "default (medium)")
	cells, start, end = pickerCellsForRun(t, line, "default")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsForeground(t, cells, start, end, amber)
	cells, start, end = pickerCellsForRun(t, line, "(medium)")
	assertPickerCellsBold(t, cells, start, end, false)
	assertPickerCellsForeground(t, cells, start, end, theme.FgMute)

	// The applied effort follows accent changes.
	blue := strings.ToLower(theme.AccentPresets["blue"])
	blueLine := pickerLineWith(t, newReasoningPickerOverlay(testStyles(blue)).Open("gpt-5", caps, current, "").render(60), "high")
	cells, start, end = pickerCellsForRun(t, blueLine, "high")
	assertPickerCellsForeground(t, cells, start, end, blue)
}
