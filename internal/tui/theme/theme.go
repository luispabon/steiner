package theme

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
)

// Theme describes the colors and styles needed to render the TUI.
type Theme interface {
	Background() color.Color
	Foreground() color.Color
	Accent() color.Color
	Muted() color.Color
	Border() color.Color
	Error() color.Color
	Warning() color.Color
	Success() color.Color
	SyntaxKeyword() color.Color
	SyntaxString() color.Color
	SyntaxComment() color.Color
	SyntaxFunction() color.Color
	SyntaxNumber() color.Color
	SyntaxOperator() color.Color

	LipGlossStyles() Styles
	GlamourStyleSheet() glamour.TermRendererOption
}

// Palette contains the resolved seamless TUI surface colors.
type Palette struct {
	SidebarBG string
	ContentBG string
}

const (
	defaultSidebarBG = "#050505"
	defaultContentBG = "#000000"
)

// DefaultPalette returns the default TUI preference surface colors.
func DefaultPalette() Palette {
	return Palette{SidebarBG: defaultSidebarBG, ContentBG: defaultContentBG}
}

func canonicalHex(value string) (string, error) {
	if len(value) != 7 || value[0] != '#' {
		return "", fmt.Errorf("color must be #RRGGBB, got %q", value)
	}
	for _, c := range value[1:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return "", fmt.Errorf("color must be #RRGGBB, got %q", value)
		}
	}
	return strings.ToLower(value), nil
}

// ResolvePalette validates and canonicalizes configured surface colors. Empty
// values resolve to the default palette.
func ResolvePalette(sidebarBG, contentBG string) (Palette, error) {
	defaults := DefaultPalette()
	var err error
	if sidebarBG == "" {
		sidebarBG = defaults.SidebarBG
	}
	if contentBG == "" {
		contentBG = defaults.ContentBG
	}
	palette := Palette{}
	palette.SidebarBG, err = canonicalHex(sidebarBG)
	if err != nil {
		return Palette{}, fmt.Errorf("invalid sidebar background: %w", err)
	}
	palette.ContentBG, err = canonicalHex(contentBG)
	if err != nil {
		return Palette{}, fmt.Errorf("invalid content background: %w", err)
	}
	return palette, nil
}

// Styles groups all rendered styles for the TUI.
type Styles struct {
	Palette           Palette
	ContentPane       lipgloss.Style
	Sidebar           lipgloss.Style
	SidebarSection    lipgloss.Style
	SidebarLabel      lipgloss.Style
	SidebarValue      lipgloss.Style
	CardLabel         lipgloss.Style
	ToolBlock         lipgloss.Style
	ThinkingBlock     lipgloss.Style
	AssistantProse    lipgloss.Style
	ApprovalHighlight lipgloss.Style
	InputArea         lipgloss.Style
	StatusBar         lipgloss.Style
	Border            lipgloss.Style
	ErrorStyle        lipgloss.Style
	WarningStyle      lipgloss.Style
	SuccessStyle      lipgloss.Style

	// New elevation surfaces
	BgElev  lipgloss.Style // background for elevated panels
	BgElev2 lipgloss.Style // doubly-elevated surfaces
	BgInput lipgloss.Style // input bg

	// User message chrome
	UserBar lipgloss.Style // left-bar color for user messages
	UserBg  lipgloss.Style // user message background

	// Thinking block bar
	ThinkingBar lipgloss.Style // left-bar color for thinking blocks

	// ToolTagStyles maps normalized tool names to pill styles.
	ToolTagStyles map[string]lipgloss.Style
	// ToolTagDefault is the fallback pill style for unknown tools.
	ToolTagDefault lipgloss.Style

	// ToolBorderStyles maps normalized tool names to border styles.
	ToolBorderStyles map[string]lipgloss.Style
	// ToolBorderDefault is the fallback border style for unknown tools.
	ToolBorderDefault lipgloss.Style

	// ToolTagMCP is the pill style for an MCP-attributed tool call tag.
	ToolTagMCP lipgloss.Style
	// ToolBorderMCP is the border style for an MCP-attributed tool call frame.
	ToolBorderMCP lipgloss.Style

	// DelegateTagStyles maps normalized delegate labels to pill styles.
	DelegateTagStyles map[string]lipgloss.Style

	// DelegateBorderStyles maps normalized delegate labels to border styles.
	DelegateBorderStyles map[string]lipgloss.Style
	// DelegateBorderDefault is the fallback border style for unknown delegates.
	DelegateBorderDefault lipgloss.Style

	// Diff colors
	Added   lipgloss.Style // added lines (green)
	Removed lipgloss.Style // removed lines (red)
	Warn    lipgloss.Style // warning (amber)

	// Text tiers
	FgDim   lipgloss.Style
	FgFaint lipgloss.Style
	FgMute  lipgloss.Style

	// Computed from accent
	AccentSoft  lipgloss.Style // soft accent fill
	AccentLine  lipgloss.Style // accent border color
	AccentColor color.Color    // accent color as raw color value

	// Status bar key chip
	KeyChip lipgloss.Style

	// Accent text (fg only, no background)
	Accent lipgloss.Style
	// Accent background (accent bg + black fg)
	AccentBg lipgloss.Style

	// StatusTag is the bold accent-colored label used to mark system status
	// lines in the conversation view (e.g. "status" prefix).
	StatusTag lipgloss.Style

	// Input focus border ring
	InputFocusBorder lipgloss.Style

	// Overlay palette styles
	PaletteOverlay    lipgloss.Style
	PaletteInput      lipgloss.Style
	PaletteItem       lipgloss.Style
	PaletteItemActive lipgloss.Style
	// PaletteItemCurrent marks the applied picker value: bold accent text
	// without padding, width, background, or borders.
	PaletteItemCurrent lipgloss.Style

	// VDivider is the base style for the vertical divider between main column and sidebar.
	// Height must be applied per-frame: styles.VDivider.Height(h).Render("").
	VDivider lipgloss.Style

	// ContentPane variant used when the scrollbar is visible.
	ContentPaneWithScrollbar lipgloss.Style

	// CommandPrefixStyle highlights the command prefix in the input area.
	// Rebuilt on accent change.
	CommandPrefixStyle lipgloss.Style

	// ImageMarkerStyle renders image marker tokens in input lines.
	// Rebuilt on accent change.
	ImageMarkerStyle lipgloss.Style

	// Scrollbar
	Scrollbar      lipgloss.Style
	ScrollbarTrack lipgloss.Style

	// SelectionStyle is used to highlight mouse-selected text in the viewport.
	SelectionStyle lipgloss.Style

	// ModePlanStyle renders the "plan" execution mode badge/row.
	ModePlanStyle lipgloss.Style
	// ModeBuildStyle renders the "build" execution mode badge/row.
	ModeBuildStyle lipgloss.Style
}

// BuildStyles builds a full Styles from an accent hex color string.
// Used when the accent preset changes at runtime.
func BuildStyles(accentHex string, palettes ...Palette) Styles {
	palette := DefaultPalette()
	if len(palettes) > 0 {
		palette = palettes[0]
	}
	accentSoft := blendHex(accentHex, Bg, 0.09)
	accentLine := blendHex(accentHex, Bg, 0.35)
	return buildStylesInternal(accentHex, accentSoft, accentLine, palette)
}

// buildStylesInternal builds all Styles fields from an accent hex and pre-computed soft variants.
// Used by both steiner theme and BuildStyles.
func buildStylesInternal(accentHex, accentSoft, accentLine string, palette Palette) Styles {
	return Styles{
		Palette:           palette,
		ContentPane:       lipgloss.NewStyle().Background(lipgloss.Color(palette.ContentBG)).PaddingTop(1).PaddingLeft(3).PaddingRight(3),
		Sidebar:           lipgloss.NewStyle().Background(lipgloss.Color(palette.SidebarBG)),
		SidebarSection:    lipgloss.NewStyle().Foreground(lipgloss.Color(FgDim)),
		SidebarLabel:      lipgloss.NewStyle().Foreground(lipgloss.Color(FgFaint)),
		SidebarValue:      lipgloss.NewStyle().Foreground(lipgloss.Color(Fg)),
		CardLabel:         lipgloss.NewStyle().Foreground(lipgloss.Color(accentHex)).Bold(true),
		ToolBlock:         lipgloss.NewStyle().Background(lipgloss.Color(palette.ContentBG)).BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(lipgloss.Color(Tool)).Padding(1),
		ThinkingBlock:     lipgloss.NewStyle().Background(lipgloss.Color(palette.ContentBG)).BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(lipgloss.Color(Thinking)).Padding(1),
		AssistantProse:    lipgloss.NewStyle().Background(lipgloss.Color(palette.ContentBG)).Foreground(lipgloss.Color(Fg)),
		ApprovalHighlight: lipgloss.NewStyle().Background(lipgloss.Color(accentSoft)).Foreground(lipgloss.Color(accentHex)),
		InputArea:         lipgloss.NewStyle().Background(lipgloss.Color(BgInput)).Foreground(lipgloss.Color(Fg)),
		StatusBar:         lipgloss.NewStyle().Background(lipgloss.Color(palette.ContentBG)).Foreground(lipgloss.Color(FgDim)).Padding(0, 2),
		Border:            lipgloss.NewStyle().Foreground(lipgloss.Color(Border)),
		ErrorStyle:        lipgloss.NewStyle().Foreground(lipgloss.Color(Removed)),
		WarningStyle:      lipgloss.NewStyle().Foreground(lipgloss.Color(Warn)),
		SuccessStyle:      lipgloss.NewStyle().Foreground(lipgloss.Color(Added)),

		BgElev:  lipgloss.NewStyle().Background(lipgloss.Color(BgElev)),
		BgElev2: lipgloss.NewStyle().Background(lipgloss.Color(BgElev2)),
		BgInput: lipgloss.NewStyle().Background(lipgloss.Color(BgInput)),

		UserBar: lipgloss.NewStyle().Foreground(lipgloss.Color(accentHex)),
		UserBg:  lipgloss.NewStyle().Background(lipgloss.Color(UserSoft)).Foreground(lipgloss.Color(Fg)),

		ThinkingBar: lipgloss.NewStyle().Foreground(lipgloss.Color(Thinking)),

		ToolTagStyles: map[string]lipgloss.Style{
			"bash":      lipgloss.NewStyle().Background(lipgloss.Color(AccentAmber)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"read":      lipgloss.NewStyle().Background(lipgloss.Color(ToolCyan)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"read_file": lipgloss.NewStyle().Background(lipgloss.Color(ToolCyan)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"mutate":    lipgloss.NewStyle().Background(lipgloss.Color(ToolGrn)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"todo":      lipgloss.NewStyle().Background(lipgloss.Color(Warn)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"search":    lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"glob":      lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"fetch_url": lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
			"grep":      lipgloss.NewStyle().Background(lipgloss.Color(ToolMag)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		},
		ToolTagDefault: lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),

		ToolBorderStyles: fgStyleMap(map[string]string{
			"bash":      ToolAmberLine,
			"read":      ToolCyanLine,
			"read_file": ToolCyanLine,
			"mutate":    ToolGrnLine,
			"todo":      WarnLine,
			"search":    ToolBlueLine,
			"glob":      ToolBlueLine,
			"fetch_url": ToolBlueLine,
			"grep":      ToolMagLine,
		}),
		ToolBorderDefault: lipgloss.NewStyle().Foreground(lipgloss.Color(accentLine)),

		ToolTagMCP:    lipgloss.NewStyle().Background(lipgloss.Color(DelegateViolet)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		ToolBorderMCP: lipgloss.NewStyle().Foreground(lipgloss.Color(DelegateVioletLine)),

		DelegateTagStyles: map[string]lipgloss.Style{
			"explore":      lipgloss.NewStyle().Foreground(lipgloss.Color(ToolCyan)).Bold(true),
			"research":     lipgloss.NewStyle().Foreground(lipgloss.Color(DelegateViolet)).Bold(true),
			"code":         lipgloss.NewStyle().Foreground(lipgloss.Color(AccentAmber)).Bold(true),
			"evaluate":     lipgloss.NewStyle().Foreground(lipgloss.Color(Thinking)).Bold(true),
			"sanity_check": lipgloss.NewStyle().Foreground(lipgloss.Color(ToolMag)).Bold(true),
			"review":       lipgloss.NewStyle().Foreground(lipgloss.Color(DelegateReview)).Bold(true),
			"vision":       lipgloss.NewStyle().Foreground(lipgloss.Color(ToolBlue)).Bold(true),
			"documentor":   lipgloss.NewStyle().Foreground(lipgloss.Color(SyntaxBlue)).Bold(true),
			"advisor":      lipgloss.NewStyle().Foreground(lipgloss.Color(AdvisorGreen)).Bold(true),
		},

		DelegateBorderStyles: fgStyleMap(map[string]string{
			"explore":      ToolCyanLine,
			"research":     DelegateVioletLine,
			"code":         ToolAmberLine,
			"evaluate":     DelegateThinkingLine,
			"sanity_check": ToolMagLine,
			"review":       DelegateReviewLine,
			"vision":       ToolBlueLine,
			"documentor":   blendHex(SyntaxBlue, Bg, 0.30),
			"advisor":      AdvisorGreenLine,
		}),
		DelegateBorderDefault: lipgloss.NewStyle().Foreground(lipgloss.Color(accentLine)),

		Added:   lipgloss.NewStyle().Foreground(lipgloss.Color(Added)),
		Removed: lipgloss.NewStyle().Foreground(lipgloss.Color(Removed)),
		Warn:    lipgloss.NewStyle().Foreground(lipgloss.Color(Warn)),

		FgDim:   lipgloss.NewStyle().Foreground(lipgloss.Color(FgDim)),
		FgFaint: lipgloss.NewStyle().Foreground(lipgloss.Color(FgFaint)),
		FgMute:  lipgloss.NewStyle().Foreground(lipgloss.Color(FgMute)),

		AccentSoft:  lipgloss.NewStyle().Foreground(lipgloss.Color(accentSoft)),
		AccentLine:  lipgloss.NewStyle().Foreground(lipgloss.Color(accentLine)),
		AccentColor: lipgloss.Color(accentHex),

		Accent:   lipgloss.NewStyle().Foreground(lipgloss.Color(accentHex)),
		AccentBg: lipgloss.NewStyle().Background(lipgloss.Color(accentHex)).Foreground(lipgloss.Color(Black)),

		StatusTag: lipgloss.NewStyle().Foreground(lipgloss.Color(accentHex)).Bold(true),

		KeyChip: lipgloss.NewStyle().Background(lipgloss.Color(FgFaint)).Foreground(lipgloss.Color(Black)).Padding(0, 1),

		VDivider: lipgloss.NewStyle().
			Background(lipgloss.Color(BorderSoft)).
			Width(1),

		ContentPaneWithScrollbar: lipgloss.NewStyle().
			Background(lipgloss.Color(palette.ContentBG)).
			PaddingLeft(3).
			PaddingRight(2),

		CommandPrefixStyle: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color(accentHex)).
			Background(lipgloss.Color(UserSoft)),

		ImageMarkerStyle: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color(accentHex)).
			Background(lipgloss.Color(UserSoft)),

		Scrollbar: lipgloss.NewStyle().
			Background(lipgloss.Color(palette.ContentBG)).
			Foreground(lipgloss.Color(BorderSoft)),
		ScrollbarTrack: lipgloss.NewStyle().Background(lipgloss.Color(palette.ContentBG)),

		SelectionStyle: lipgloss.NewStyle().Background(lipgloss.Color("#3a4a5a")),

		ModePlanStyle:  lipgloss.NewStyle().Foreground(lipgloss.Color(Thinking)).Bold(true),
		ModeBuildStyle: lipgloss.NewStyle().Foreground(lipgloss.Color(ToolGrn)).Bold(true),

		InputFocusBorder: lipgloss.NewStyle().
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(lipgloss.Color(accentLine)),

		PaletteOverlay: lipgloss.NewStyle().
			Background(lipgloss.Color(BgElev)).
			Border(lipgloss.NormalBorder()).
			BorderForeground(lipgloss.Color(Border)),
		PaletteInput:       lipgloss.NewStyle().Foreground(lipgloss.Color(Fg)),
		PaletteItem:        lipgloss.NewStyle().Foreground(lipgloss.Color(Fg)),
		PaletteItemActive:  lipgloss.NewStyle().Background(lipgloss.Color(accentSoft)),
		PaletteItemCurrent: lipgloss.NewStyle().Foreground(lipgloss.Color(accentHex)).Bold(true),
	}
}

// fgStyleMap builds a map of foreground-only lipgloss styles from color key-value pairs.
func fgStyleMap(colors map[string]string) map[string]lipgloss.Style {
	m := make(map[string]lipgloss.Style, len(colors))
	for k, v := range colors {
		m[k] = lipgloss.NewStyle().Foreground(lipgloss.Color(v))
	}
	return m
}
