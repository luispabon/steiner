package theme

import (
	"fmt"
	"image/color"
	"maps"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

// styleSnap builds the same snapshot format as styleSnapshot so expected
// strings can be spelled out from theme constants.
func styleSnap(fg, bg string, bold bool, padding string) string {
	return fmt.Sprintf("fg=%s bg=%s bold=%t italic=false padding=%s", fg, bg, bold, padding)
}

func TestBuildStylesMapKeySets(t *testing.T) {
	styles := BuildStyles(AccentAmber)

	toolKeys := []string{"bash", "fetch_url", "glob", "grep", "mutate", "read", "read_file", "search", "todo"}
	delegateKeys := []string{"advisor", "code", "documentor", "evaluate", "explore", "research", "review", "sanity_check", "vision"}

	tests := []struct {
		name string
		got  map[string]lipgloss.Style
		want []string
	}{
		{name: "tool tag styles", got: styles.ToolTagStyles, want: toolKeys},
		{name: "tool border styles", got: styles.ToolBorderStyles, want: toolKeys},
		{name: "delegate tag styles", got: styles.DelegateTagStyles, want: delegateKeys},
		{name: "delegate border styles", got: styles.DelegateBorderStyles, want: delegateKeys},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := slices.Sorted(maps.Keys(tt.got))
			if !slices.Equal(got, tt.want) {
				t.Fatalf("keys = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestBuildStylesAccentDrivenFields pins every field that tracks the runtime
// accent, including which structures the derived soft and line blends reach.
func TestBuildStylesAccentDrivenFields(t *testing.T) {
	for _, accent := range []string{AccentPresets["blue"], AccentPresets["purple"], AccentPresets["coral"]} {
		t.Run(accent, func(t *testing.T) {
			styles := BuildStyles(accent)
			a := strings.ToLower(accent)
			soft := strings.ToLower(blendHex(accent, Bg, 0.09))
			line := strings.ToLower(blendHex(accent, Bg, 0.35))
			black := strings.ToLower(Black)
			userSoft := strings.ToLower(UserSoft)

			if got := terminalColorSnapshot(styles.AccentColor); got != a {
				t.Errorf("AccentColor = %q, want %q", got, a)
			}

			tests := []struct {
				name string
				got  lipgloss.Style
				want string
			}{
				{name: "Accent", got: styles.Accent, want: styleSnap(a, "", false, "0,0,0,0")},
				{name: "AccentBg", got: styles.AccentBg, want: styleSnap(black, a, false, "0,0,0,0")},
				{name: "StatusTag", got: styles.StatusTag, want: styleSnap(a, "", true, "0,0,0,0")},
				{name: "AccentSoft", got: styles.AccentSoft, want: styleSnap(soft, "", false, "0,0,0,0")},
				{name: "AccentLine", got: styles.AccentLine, want: styleSnap(line, "", false, "0,0,0,0")},
				{name: "ApprovalHighlight", got: styles.ApprovalHighlight, want: styleSnap(a, soft, false, "0,0,0,0")},
				{name: "CardLabel", got: styles.CardLabel, want: styleSnap(a, "", true, "0,0,0,0")},
				{name: "UserBar", got: styles.UserBar, want: styleSnap(a, "", false, "0,0,0,0")},
				{name: "CommandPrefixStyle", got: styles.CommandPrefixStyle, want: styleSnap(a, userSoft, true, "0,0,0,0")},
				{name: "ImageMarkerStyle", got: styles.ImageMarkerStyle, want: styleSnap(a, userSoft, true, "0,0,0,0")},
				{name: "PaletteItemActive", got: styles.PaletteItemActive, want: styleSnap("", soft, false, "0,0,0,0")},
				{name: "ToolBorderDefault", got: styles.ToolBorderDefault, want: styleSnap(line, "", false, "0,0,0,0")},
				{name: "DelegateBorderDefault", got: styles.DelegateBorderDefault, want: styleSnap(line, "", false, "0,0,0,0")},
			}

			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					if got := styleSnapshot(tt.got); got != tt.want {
						t.Errorf("style snapshot = %q, want %q", got, tt.want)
					}
				})
			}

			borderSides := []struct {
				name string
				got  color.Color
			}{
				{name: "top", got: styles.InputFocusBorder.GetBorderTopForeground()},
				{name: "right", got: styles.InputFocusBorder.GetBorderRightForeground()},
				{name: "bottom", got: styles.InputFocusBorder.GetBorderBottomForeground()},
				{name: "left", got: styles.InputFocusBorder.GetBorderLeftForeground()},
			}
			for _, side := range borderSides {
				if got := terminalColorSnapshot(side.got); got != line {
					t.Errorf("InputFocusBorder %s foreground = %q, want %q", side.name, got, line)
				}
			}
		})
	}
}

// TestBuildStylesFixedFieldsIgnoreAccent distinguishes palette constants that
// merely share the default amber hue from fields driven by the active accent.
func TestBuildStylesFixedFieldsIgnoreAccent(t *testing.T) {
	fixed := []struct {
		name string
		get  func(Styles) lipgloss.Style
		want string
	}{
		{name: "tool tag bash", get: func(s Styles) lipgloss.Style { return s.ToolTagStyles["bash"] }, want: styleSnap(strings.ToLower(Black), strings.ToLower(AccentAmber), true, "0,1,0,1")},
		{name: "delegate tag code", get: func(s Styles) lipgloss.Style { return s.DelegateTagStyles["code"] }, want: styleSnap(strings.ToLower(AccentAmber), "", true, "0,0,0,0")},
		{name: "tool border bash", get: func(s Styles) lipgloss.Style { return s.ToolBorderStyles["bash"] }, want: styleSnap(strings.ToLower(ToolAmberLine), "", false, "0,0,0,0")},
		{name: "delegate border code", get: func(s Styles) lipgloss.Style { return s.DelegateBorderStyles["code"] }, want: styleSnap(strings.ToLower(ToolAmberLine), "", false, "0,0,0,0")},
		{name: "tool tag mcp", get: func(s Styles) lipgloss.Style { return s.ToolTagMCP }, want: styleSnap(strings.ToLower(Black), strings.ToLower(DelegateViolet), true, "0,1,0,1")},
		{name: "tool border mcp", get: func(s Styles) lipgloss.Style { return s.ToolBorderMCP }, want: styleSnap(strings.ToLower(DelegateVioletLine), "", false, "0,0,0,0")},
		{name: "selection", get: func(s Styles) lipgloss.Style { return s.SelectionStyle }, want: styleSnap("", "#3a4a5a", false, "0,0,0,0")},
		{name: "mode plan", get: func(s Styles) lipgloss.Style { return s.ModePlanStyle }, want: styleSnap(strings.ToLower(Thinking), "", true, "0,0,0,0")},
		{name: "mode build", get: func(s Styles) lipgloss.Style { return s.ModeBuildStyle }, want: styleSnap(strings.ToLower(ToolGrn), "", true, "0,0,0,0")},
		{name: "error style", get: func(s Styles) lipgloss.Style { return s.ErrorStyle }, want: styleSnap(strings.ToLower(Removed), "", false, "0,0,0,0")},
		{name: "warning style", get: func(s Styles) lipgloss.Style { return s.WarningStyle }, want: styleSnap(strings.ToLower(Warn), "", false, "0,0,0,0")},
		{name: "success style", get: func(s Styles) lipgloss.Style { return s.SuccessStyle }, want: styleSnap(strings.ToLower(Added), "", false, "0,0,0,0")},
	}

	for _, tt := range fixed {
		t.Run(tt.name, func(t *testing.T) {
			for _, accent := range []string{AccentAmber, AccentPresets["blue"], AccentPresets["purple"]} {
				if got := styleSnapshot(tt.get(BuildStyles(accent))); got != tt.want {
					t.Errorf("BuildStyles(%q) snapshot = %q, want %q", accent, got, tt.want)
				}
			}
		})
	}
}

// TestBuildStylesInternalUsesExplicitAccentVariants proves the soft and line
// arguments flow to their consumers independently of accentHex, rather than
// being re-derived inside buildStylesInternal.
func TestBuildStylesInternalUsesExplicitAccentVariants(t *testing.T) {
	const (
		accent = "#112233"
		soft   = "#aabbcc"
		line   = "#ddeeff"
	)
	styles := buildStylesInternal(accent, soft, line, DefaultPalette())

	tests := []struct {
		name string
		got  lipgloss.Style
		want string
	}{
		{name: "AccentSoft", got: styles.AccentSoft, want: styleSnap(soft, "", false, "0,0,0,0")},
		{name: "AccentLine", got: styles.AccentLine, want: styleSnap(line, "", false, "0,0,0,0")},
		{name: "ApprovalHighlight", got: styles.ApprovalHighlight, want: styleSnap(accent, soft, false, "0,0,0,0")},
		{name: "PaletteItemActive", got: styles.PaletteItemActive, want: styleSnap("", soft, false, "0,0,0,0")},
		{name: "ToolBorderDefault", got: styles.ToolBorderDefault, want: styleSnap(line, "", false, "0,0,0,0")},
		{name: "DelegateBorderDefault", got: styles.DelegateBorderDefault, want: styleSnap(line, "", false, "0,0,0,0")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := styleSnapshot(tt.got); got != tt.want {
				t.Errorf("style snapshot = %q, want %q", got, tt.want)
			}
		})
	}

	if got := terminalColorSnapshot(styles.InputFocusBorder.GetBorderTopForeground()); got != line {
		t.Errorf("InputFocusBorder foreground = %q, want %q", got, line)
	}
	if got := terminalColorSnapshot(styles.AccentColor); got != accent {
		t.Errorf("AccentColor = %q, want %q", got, accent)
	}
}
