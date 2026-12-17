package theme

import "charm.land/lipgloss/v2"

// toolTagStyles maps normalized tool names to pill styles.
func toolTagStyles() map[string]lipgloss.Style {
	return map[string]lipgloss.Style{
		"bash":      lipgloss.NewStyle().Background(lipgloss.Color(AccentAmber)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"read":      lipgloss.NewStyle().Background(lipgloss.Color(ToolCyan)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"read_file": lipgloss.NewStyle().Background(lipgloss.Color(ToolCyan)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"mutate":    lipgloss.NewStyle().Background(lipgloss.Color(ToolGrn)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"todo":      lipgloss.NewStyle().Background(lipgloss.Color(Warn)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"search":    lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"glob":      lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"fetch_url": lipgloss.NewStyle().Background(lipgloss.Color(ToolBlue)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
		"grep":      lipgloss.NewStyle().Background(lipgloss.Color(ToolMag)).Foreground(lipgloss.Color(Black)).Padding(0, 1).Bold(true),
	}
}

// toolBorderStyles maps normalized tool names to border foreground styles.
func toolBorderStyles() map[string]lipgloss.Style {
	return fgStyleMap(map[string]string{
		"bash":      ToolAmberLine,
		"read":      ToolCyanLine,
		"read_file": ToolCyanLine,
		"mutate":    ToolGrnLine,
		"todo":      WarnLine,
		"search":    ToolBlueLine,
		"glob":      ToolBlueLine,
		"fetch_url": ToolBlueLine,
		"grep":      ToolMagLine,
	})
}

// delegateTagStyles maps normalized delegate labels to pill styles.
func delegateTagStyles() map[string]lipgloss.Style {
	return map[string]lipgloss.Style{
		"explore":      lipgloss.NewStyle().Foreground(lipgloss.Color(ToolCyan)).Bold(true),
		"research":     lipgloss.NewStyle().Foreground(lipgloss.Color(DelegateViolet)).Bold(true),
		"code":         lipgloss.NewStyle().Foreground(lipgloss.Color(AccentAmber)).Bold(true),
		"evaluate":     lipgloss.NewStyle().Foreground(lipgloss.Color(Thinking)).Bold(true),
		"sanity_check": lipgloss.NewStyle().Foreground(lipgloss.Color(ToolMag)).Bold(true),
		"review":       lipgloss.NewStyle().Foreground(lipgloss.Color(DelegateReview)).Bold(true),
		"vision":       lipgloss.NewStyle().Foreground(lipgloss.Color(ToolBlue)).Bold(true),
		"documentor":   lipgloss.NewStyle().Foreground(lipgloss.Color(SyntaxBlue)).Bold(true),
		"advisor":      lipgloss.NewStyle().Foreground(lipgloss.Color(AdvisorGreen)).Bold(true),
	}
}

// delegateBorderStyles maps normalized delegate labels to border foreground
// styles.
func delegateBorderStyles() map[string]lipgloss.Style {
	return fgStyleMap(map[string]string{
		"explore":      ToolCyanLine,
		"research":     DelegateVioletLine,
		"code":         ToolAmberLine,
		"evaluate":     DelegateThinkingLine,
		"sanity_check": ToolMagLine,
		"review":       DelegateReviewLine,
		"vision":       ToolBlueLine,
		"documentor":   blendHex(SyntaxBlue, Bg, 0.30),
		"advisor":      AdvisorGreenLine,
	})
}
