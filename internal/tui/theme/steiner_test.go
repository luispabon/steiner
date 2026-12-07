package theme

import (
	"strings"
	"testing"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
)

func TestBuildGlamourStyleSheet_nonNil(t *testing.T) {
	opt := BuildGlamourStyleSheet("#E8814B")
	if opt == nil {
		t.Fatal("BuildGlamourStyleSheet returned nil")
	}
}

func TestBuildGlamourStyleSheet_rendersBold(t *testing.T) {
	opt := BuildGlamourStyleSheet("#E8814B")
	r, err := glamour.NewTermRenderer(
		opt,
		glamour.WithWordWrap(80),
	)
	if err != nil {
		t.Fatalf("creating renderer: %v", err)
	}

	out, err := r.Render("**bold text**")
	if err != nil {
		t.Fatalf("rendering bold: %v", err)
	}
	if !strings.Contains(out, "bold text") {
		t.Errorf("rendered output lost text: %q", out)
	}
	// The bold SGR parameter (;1m) must immediately precede the text; presence of
	// unrelated ANSI (e.g. the accent color code) is not sufficient to prove Bold is set.
	if !strings.Contains(out, ";1mbold text") {
		t.Errorf("rendered output missing bold SGR code before text: %q", out)
	}
}

func TestBuildGlamourStyleSheet_rendersHeading(t *testing.T) {
	opt := BuildGlamourStyleSheet("#E8814B")
	r, err := glamour.NewTermRenderer(
		opt,
		glamour.WithWordWrap(80),
	)
	if err != nil {
		t.Fatalf("creating renderer: %v", err)
	}

	out, err := r.Render("# Heading")
	if err != nil {
		t.Fatalf("rendering heading: %v", err)
	}
	if !strings.Contains(out, "Heading") {
		t.Errorf("rendered output lost text: %q", out)
	}
	// Presence of any ANSI is not sufficient (the heading color/background alone would
	// still emit escapes); require the bold SGR parameter directly before the text.
	// Note: glamour's ANSI256 rendering of this heading's indexed color already emits
	// ";1m" as part of the color code itself, so this check does not fully isolate the
	// Heading.Bold field in this style — it still catches a regression that drops the
	// heading's styling entirely.
	if !strings.Contains(out, ";1mHeading") {
		t.Errorf("rendered output missing bold SGR code before text: %q", out)
	}
}

func TestBuildGlamourStyleSheet_unorderedListMarker(t *testing.T) {
	tests := []struct {
		name     string
		markdown string
	}{
		{
			name:     "asterisk marker",
			markdown: "* item one\n* item two\n",
		},
		{
			name:     "hyphen marker",
			markdown: "- item one\n- item two\n",
		},
		{
			name:     "plus marker",
			markdown: "+ item one\n+ item two\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opt := BuildGlamourStyleSheet("#E8814B")
			r, err := glamour.NewTermRenderer(
				opt,
				glamour.WithWordWrap(80),
			)
			if err != nil {
				t.Fatalf("creating renderer: %v", err)
			}

			out, err := r.Render(tt.markdown)
			if err != nil {
				t.Fatalf("rendering markdown: %v", err)
			}

			cleaned := stripANSI(out)
			if !strings.Contains(cleaned, "* item one") {
				t.Errorf("rendered output missing '* item one': %q", cleaned)
			}
			if !strings.Contains(cleaned, "* item two") {
				t.Errorf("rendered output missing '* item two': %q", cleaned)
			}
			if strings.Contains(cleaned, "•") {
				t.Errorf("rendered output contains bullet character '•': %q", cleaned)
			}
		})
	}
}

func TestSteinerThemeColors(t *testing.T) {
	theme := steinerTheme{}
	tests := []struct {
		name    string
		getter  func() interface{}
		wantHex string
	}{
		{name: "Background", getter: func() interface{} { return theme.Background() }, wantHex: ColorHex(lipgloss.Color(Bg))},
		{name: "Foreground", getter: func() interface{} { return theme.Foreground() }, wantHex: ColorHex(lipgloss.Color(Fg))},
		{name: "Accent", getter: func() interface{} { return theme.Accent() }, wantHex: ColorHex(lipgloss.Color(AccentAmber))},
		{name: "Muted", getter: func() interface{} { return theme.Muted() }, wantHex: ColorHex(lipgloss.Color(FgMute))},
		{name: "Border", getter: func() interface{} { return theme.Border() }, wantHex: ColorHex(lipgloss.Color(Border))},
		{name: "Error", getter: func() interface{} { return theme.Error() }, wantHex: ColorHex(lipgloss.Color(Removed))},
		{name: "Warning", getter: func() interface{} { return theme.Warning() }, wantHex: ColorHex(lipgloss.Color(Warn))},
		{name: "Success", getter: func() interface{} { return theme.Success() }, wantHex: ColorHex(lipgloss.Color(Added))},
		{name: "SyntaxKeyword", getter: func() interface{} { return theme.SyntaxKeyword() }, wantHex: ColorHex(lipgloss.Color(AccentAmber))},
		{name: "SyntaxString", getter: func() interface{} { return theme.SyntaxString() }, wantHex: ColorHex(lipgloss.Color(Added))},
		{name: "SyntaxComment", getter: func() interface{} { return theme.SyntaxComment() }, wantHex: ColorHex(lipgloss.Color(FgMute))},
		{name: "SyntaxFunction", getter: func() interface{} { return theme.SyntaxFunction() }, wantHex: ColorHex(lipgloss.Color(User))},
		{name: "SyntaxNumber", getter: func() interface{} { return theme.SyntaxNumber() }, wantHex: ColorHex(lipgloss.Color(Warn))},
		{name: "SyntaxOperator", getter: func() interface{} { return theme.SyntaxOperator() }, wantHex: ColorHex(lipgloss.Color(Tool))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ColorHex(tt.getter().(interface {
				RGBA() (uint32, uint32, uint32, uint32)
			}))
			if got != tt.wantHex {
				t.Errorf("ColorHex(%s()) = %q, want %q", tt.name, got, tt.wantHex)
			}
		})
	}
}

func TestSteinerGlamourStyleSheet(t *testing.T) {
	theme := steinerTheme{}
	opt := theme.GlamourStyleSheet()
	if opt == nil {
		t.Fatal("GlamourStyleSheet() returned nil")
	}

	r, err := glamour.NewTermRenderer(opt, glamour.WithWordWrap(80))
	if err != nil {
		t.Fatalf("NewTermRenderer with steiner theme: %v", err)
	}
	if r == nil {
		t.Fatal("NewTermRenderer returned nil")
	}
}

func TestSteinerThemeLipGlossStylesMatchesBuildStyles(t *testing.T) {
	build := BuildStyles(AccentAmber)
	steiner := steinerTheme{}.LipGlossStyles()

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "tool tag default", got: styleSnapshot(steiner.ToolTagDefault), want: styleSnapshot(build.ToolTagDefault)},
		{name: "tool border default", got: styleSnapshot(steiner.ToolBorderDefault), want: styleSnapshot(build.ToolBorderDefault)},
		{name: "delegate border default", got: styleSnapshot(steiner.DelegateBorderDefault), want: styleSnapshot(build.DelegateBorderDefault)},
		{name: "tool tag grep", got: styleSnapshot(steiner.ToolTagStyles["grep"]), want: styleSnapshot(build.ToolTagStyles["grep"])},
		{name: "tool border read", got: styleSnapshot(steiner.ToolBorderStyles["read"]), want: styleSnapshot(build.ToolBorderStyles["read"])},
		{name: "delegate tag research", got: styleSnapshot(steiner.DelegateTagStyles["research"]), want: styleSnapshot(build.DelegateTagStyles["research"])},
		{name: "delegate border plan", got: styleSnapshot(steiner.DelegateBorderStyles["plan"]), want: styleSnapshot(build.DelegateBorderStyles["plan"])},
		{name: "palette item current", got: styleSnapshot(steiner.PaletteItemCurrent), want: styleSnapshot(build.PaletteItemCurrent)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("steiner snapshot = %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestBuildStylesPaletteItemCurrent(t *testing.T) {
	accents := []string{AccentAmber, AccentPresets["blue"], AccentPresets["purple"]}
	foregrounds := make(map[string]string, len(accents))

	for _, accent := range accents {
		style := BuildStyles(accent).PaletteItemCurrent

		fg := terminalColorSnapshot(style.GetForeground())
		if want := strings.ToLower(accent); fg != want {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent foreground = %q, want %q", accent, fg, want)
		}
		if prev, ok := foregrounds[fg]; ok {
			t.Errorf("BuildStyles(%q) and BuildStyles(%q) share foreground %q, want per-accent values", prev, accent, fg)
		}
		foregrounds[fg] = accent

		if !style.GetBold() {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent bold = false, want true", accent)
		}
		if bg := terminalColorSnapshot(style.GetBackground()); bg != "" {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent background = %q, want none", accent, bg)
		}
		if top, right, bottom, left := style.GetPadding(); top|right|bottom|left != 0 {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent padding = %d,%d,%d,%d, want zero", accent, top, right, bottom, left)
		}
		if top, right, bottom, left := style.GetMargin(); top|right|bottom|left != 0 {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent margin = %d,%d,%d,%d, want zero", accent, top, right, bottom, left)
		}
		if width := style.GetWidth(); width != 0 {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent width = %d, want 0", accent, width)
		}
		if maxWidth := style.GetMaxWidth(); maxWidth != 0 {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent max width = %d, want 0", accent, maxWidth)
		}
		if style.GetBorderTop() || style.GetBorderRight() || style.GetBorderBottom() || style.GetBorderLeft() {
			t.Errorf("BuildStyles(%q).PaletteItemCurrent has borders, want none", accent)
		}
	}
}
