package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func (s sidebarState) lines(width, innerHeight int) []string {
	static := s.staticLines(width)
	if len(static) > innerHeight {
		static = static[:innerHeight]
	}

	files := s.modifiedFiles
	availForFiles := max(0, innerHeight-len(static))
	overflow := innerHeight > 0 && len(files) > availForFiles
	displayCount := len(files)
	if overflow {
		displayCount = max(0, availForFiles-1)
	}

	lines := static
	for i := 0; i < displayCount && i < len(files); i++ {
		lines = append(lines, s.modifiedFileLine(files[i], width))
	}
	if overflow && availForFiles > 0 {
		lines = append(lines, s.styledWithBg(s.styles.FgMute, fmt.Sprintf("↓ %d more", len(files)-displayCount)))
	}
	return lines
}

// staticPrefixLines returns the fixed lines that precede the sub-agents section.
func (s sidebarState) staticPrefixLines(width int) []string {
	lines := append([]string{}, s.brandLines(width)...)
	lines = append(lines, lipgloss.NewStyle().Background(lipgloss.Color(s.styles.Palette.SidebarBG)).Render(""))
	lines = append(lines, s.separatorLine(width))
	if s.oneshotPhase != "" {
		lines = append(lines, "", s.oneshotPhaseLine(width))
	}
	lines = append(lines, s.modelSection(width)...)
	lines = append(lines, s.contextSection(width)...)
	lines = append(lines, s.statusSection(width)...)
	return lines
}

// rosterTargetAtRow returns the agent ID of the roster row at inner row index row,
// or "" when that row is not a clickable roster row.
func (s sidebarState) rosterTargetAtRow(innerHeight, row int) string {
	return s.rosterLayout().targetAt(innerHeight, row)
}

// rosterLayout is the sidebar geometry roster hit-testing needs: the number of
// lines above the roster and the agent ID each roster line targets.
type rosterLayout struct {
	prefix  int
	targets []string
}

func (s sidebarState) rosterLayout() rosterLayout {
	width := sidebarWidth - sidebarPadH*2 // same inner width renderSidebar lays out with
	_, targets := s.subAgentsRows(width)
	return rosterLayout{prefix: len(s.staticPrefixLines(width)), targets: targets}
}

func (l rosterLayout) targetAt(innerHeight, row int) string {
	if row < 0 || row >= innerHeight {
		return ""
	}
	idx := row - l.prefix
	if idx < 0 || idx >= len(l.targets) {
		return ""
	}
	return l.targets[idx]
}

func (s sidebarState) staticLines(width int) []string {
	lines := s.staticPrefixLines(width)
	lines = append(lines, s.subAgentsSection(width)...)
	lines = append(lines, s.performanceSection(width)...)
	lines = append(lines, s.repositorySection(width)...)
	lines = append(lines, "", cardLabel(fmt.Sprintf("modified files · %d", len(s.modifiedFiles)), s.styles))
	return lines
}

func (s sidebarState) modelSection(width int) []string {
	fgBright := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(lipgloss.Color(s.styles.Palette.SidebarBG))
	fgDim := s.styles.FgDim.Background(lipgloss.Color(s.styles.Palette.SidebarBG))

	reasoning := strings.TrimSpace(s.reasoning)
	model := fitText(formatModelEffort(safeText(s.model), reasoning), width)
	provider := strings.TrimSpace(s.providerName)
	if provider == "" {
		provider = stripProviderURL(s.provider)
	}

	var line1 string
	switch {
	case provider == "":
		line1 = fgBright.Render(model)
	case lipgloss.Width(provider)+1+lipgloss.Width(model) <= width:
		line1 = fgDim.Render(provider+"/") + fgBright.Render(model)
	default:
		remaining := width - lipgloss.Width(model) - 1
		if remaining < 4 {
			line1 = fgBright.Render(model)
		} else {
			line1 = fgDim.Render(fitText(provider, remaining)+"/") + fgBright.Render(model)
		}
	}

	lines := []string{"", cardLabel("model", s.styles), line1}

	profile := strings.TrimSpace(s.profile)
	if profile != "" {
		lines = append(lines, cardFieldN("profile:", 9, s.styles.FgDim, fitText(profile, width-9), s.styles))
	}

	return lines
}

// sandboxStatusStyle returns the colour for a sandbox status value: green
// for active, amber for unavailable, red for bypassed, dim otherwise.
func sandboxStatusStyle(status string, styles *theme.Styles) lipgloss.Style {
	switch status {
	case "active":
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Added))
	case "unavailable":
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Warn))
	case "bypassed":
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Removed))
	default:
		return styles.FgDim
	}
}

// orchestrationLevelStyle returns the colour for an orchestration level
// value: green for standard, amber for low, dim otherwise.
func orchestrationLevelStyle(level string, styles *theme.Styles) lipgloss.Style {
	switch level {
	case "standard":
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Added))
	case "low":
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Warn))
	default:
		return styles.FgDim
	}
}

// statusSection renders the compact sandbox/orchestration/skill/MCP/LSP
// status block. Returns nil when all rows are absent, so no stray blank line
// is emitted.
func (s sidebarState) statusSection(width int) []string {
	const keyW = 14
	fgBright := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))

	var rows []string
	if status := strings.TrimSpace(s.sandboxStatus); status != "" {
		rows = append(rows, cardFieldAccent("SANDBOX", keyW, sandboxStatusStyle(status, s.styles), fitText(status, width-keyW), s.styles))
	}
	if level := strings.TrimSpace(s.orchestrationLevel); level != "" {
		rows = append(rows, cardFieldAccent("ORCHESTRATION", keyW, orchestrationLevelStyle(level, s.styles), fitText(level, width-keyW), s.styles))
	}
	if skill := strings.TrimSpace(s.activeSkill); skill != "" {
		rows = append(rows, cardFieldAccent("SKILL", keyW, fgBright, fitText(skill, width-keyW), s.styles))
	}
	if spinner, count := s.mcpRow(); count != "" {
		mcpStyle := fgBright
		if s.mcpFailed {
			mcpStyle = s.styles.ErrorStyle
		}
		if spinner != "" {
			row := cardFieldAccent("MCP", keyW, s.styles.FgMute, spinner+" ", s.styles) +
				s.styledWithBg(mcpStyle, count)
			rows = append(rows, row)
		} else {
			rows = append(rows, cardFieldAccent("MCP", keyW, mcpStyle, count, s.styles))
		}
	}
	if spinner, text := s.lspRow(width - keyW); text != "" {
		lspStyle := fgBright
		switch {
		case s.lspFailed:
			lspStyle = s.styles.ErrorStyle
		case !s.lspStarting && s.lspActive == s.lspTotalKnown && s.lspTotalKnown > 0:
			lspStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Added))
		}
		if spinner != "" {
			row := cardFieldAccent("LSP", keyW, s.styles.FgMute, spinner+" ", s.styles) +
				s.styledWithBg(lspStyle, text)
			rows = append(rows, row)
		} else {
			rows = append(rows, cardFieldAccent("LSP", keyW, lspStyle, text, s.styles))
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return append([]string{""}, rows...)
}

// separatorLine renders the separator line with the mode label centered.
// When mode is "plan" or "build", renders a width-filling line of dashes
// with the mode label centered (e.g. "──── plan ────"). Dashes use a muted
// mode color; the label uses the full mode color. When no mode is set,
// returns all dashes in mute color.
func (s sidebarState) separatorLine(width int) string {
	mode := strings.TrimSpace(s.execMode)
	switch mode {
	case "plan":
		label := " plan "
		dashCount := max(0, width-len(label))
		left := dashCount / 2
		right := dashCount - left
		dashStyle := lipgloss.NewStyle().
			Foreground(lipgloss.Color(theme.DelegateThinkingLine)).
			Background(lipgloss.Color(s.styles.Palette.SidebarBG))
		labelStyle := s.styles.ModePlanStyle.Background(lipgloss.Color(s.styles.Palette.SidebarBG))
		return dashStyle.Render(strings.Repeat("─", left)) +
			labelStyle.Render(label) +
			dashStyle.Render(strings.Repeat("─", right))
	case "build":
		label := " build "
		dashCount := max(0, width-len(label))
		left := dashCount / 2
		right := dashCount - left
		dashStyle := lipgloss.NewStyle().
			Foreground(lipgloss.Color(theme.ToolGrnLine)).
			Background(lipgloss.Color(s.styles.Palette.SidebarBG))
		labelStyle := s.styles.ModeBuildStyle.Background(lipgloss.Color(s.styles.Palette.SidebarBG))
		return dashStyle.Render(strings.Repeat("─", left)) +
			labelStyle.Render(label) +
			dashStyle.Render(strings.Repeat("─", right))
	default:
		return s.styledWithBg(s.styles.FgMute, strings.Repeat("─", max(0, width)))
	}
}

func (s sidebarState) contextSection(width int) []string {
	lines := []string{
		"",
		cardLabel("context", s.styles),
		s.contextGaugeLine(width),
	}
	if dot := s.compactDotLine(); dot != "" {
		lines = append(lines, dot)
	}
	return lines
}

func (s sidebarState) repositorySection(width int) []string {
	maxWD := min(25, max(1, width-7))
	lines := []string{
		"",
		cardLabel("repository", s.styles),
		cardField("workdir", s.styles.FgDim, fitTextMiddle(s.workdirSummary(), maxWD), s.styles),
		s.branchLine(width),
	}
	if s.ahead > 0 {
		lines = append(lines, cardField("ahead", s.styles.FgDim, fmt.Sprintf("%d commits", s.ahead), s.styles))
	}
	return lines
}

func (s sidebarState) performanceSection(width int) []string {
	w := width - 7
	const keyW = 10
	latestLong, latestShort := "latest req", "req"
	if s.lastRequestCompaction {
		latestLong, latestShort = "compaction req", "compact"
	}
	lines := []string{
		"",
		cardLabel("performance", s.styles),
		cardFieldN("duration", keyW, s.styles.FgDim, fitText(formatDuration(s.perfDurationMs), w-keyW+7), s.styles),
		cardFieldN("ttft", keyW, s.styles.FgDim, fitText(formatDuration(s.perfTTFTMs), w-keyW+7), s.styles),
		cardFieldN("tps", keyW, s.styles.FgDim, fitText(formatTPS(s.perfOutputTPS), w-keyW+7), s.styles),
		cardFieldN("cache hit", keyW, s.styles.FgDim, fitText(formatCacheHitWithScope(s.lastRequestCacheRate, s.lastRequestCacheRateOK, latestLong, latestShort, w-keyW+7), w-keyW+7), s.styles),
		cardFieldN("", keyW, s.styles.FgDim, fitText(formatCacheHitWithScope(s.sessionCacheHitRate, s.sessionCacheHitRateOK, "session", "sess", w-keyW+7), w-keyW+7), s.styles),
	}
	if cache := s.cacheValueLine(w); cache != "" {
		lines = append(lines, cache)
	}
	return append(lines, s.startedRow(w), s.runtimeRow(w))
}

// formatRuntimeElapsed formats the accumulated active runtime as HH:MM:SS,
// or "—" when the session has not started.
func formatRuntimeElapsed(active bool, seconds int64) string {
	if !active {
		return "—"
	}
	if seconds < 0 {
		seconds = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, (seconds%3600)/60, seconds%60)
}

// startedRow renders the session start time, or "n/a" before the first prompt.
func (s sidebarState) startedRow(width int) string {
	const keyW = 10
	value := s.startedLocal
	if value == "" {
		value = "n/a"
	}
	return cardFieldN("started", keyW, s.styles.FgDim, fitText(value, width-keyW+7), s.styles)
}

// runtimeRow renders the accumulated active runtime: HH:MM in the value colour
// with the seconds and preceding colon in the faint key colour, matching the
// "runtime" label.
func (s sidebarState) runtimeRow(width int) string {
	const keyW = 10
	if !s.runtimeActive {
		return cardFieldN("runtime", keyW, s.styles.FgDim, fitText("—", width-keyW+7), s.styles)
	}
	full := formatRuntimeElapsed(true, s.runtimeElapsedSec)
	splitAt := strings.LastIndex(full, ":")
	hhmm, ss := full[:splitAt], full[splitAt:]
	valueWidth := width - keyW + 7
	if valueWidth < len(full) {
		return cardFieldN("runtime", keyW, s.styles.FgDim, fitText(full, valueWidth), s.styles)
	}
	keyStyle := s.styles.FgFaint.Background(lipgloss.Color(s.styles.Palette.SidebarBG))
	valStyle := s.styles.FgDim.Background(lipgloss.Color(s.styles.Palette.SidebarBG))
	return keyStyle.Render(fmt.Sprintf("%-*s", keyW, "runtime")) + valStyle.Render(hhmm) + keyStyle.Render(ss)
}

// formatCacheHitWithScope renders a cache hit rate with its scope when it
// fits, falling back to the short scope label and then the bare value.
func formatCacheHitWithScope(rate float64, ok bool, long, short string, width int) string {
	value := formatCacheHitRate(rate, ok)
	full := value + " · " + long
	if lipgloss.Width(full) <= width {
		return full
	}
	abbreviated := value + " · " + short
	if lipgloss.Width(abbreviated) <= width {
		return abbreviated
	}
	return value
}

// formatCacheHitRate renders the hit rate as "78.2%" or "—" when undefined.
func formatCacheHitRate(rate float64, ok bool) string {
	if !ok {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", rate*100)
}

// formatDuration formats ms as "1.2s" or "340ms"
func formatDuration(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	return fmt.Sprintf("%dms", ms)
}

// formatTPS formats tokens/sec as "42.1 t/s"
func formatTPS(tps float64) string {
	if tps <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f t/s", tps)

}

// oneshotPhaseLine renders the centered oneshot phase indicator that sits
// below the mode separator and its blank row: the bold accent ONESHOT label,
// the normal-weight accent marker, then the bold white uppercase stage. The
// line is left-padded by half its remaining width to center it, and the stage
// is cell-truncated to the row width, so the line never wraps.
func (s sidebarState) oneshotPhaseLine(width int) string {
	const label, marker = "ONESHOT", "  ▸  "
	bg := lipgloss.Color(s.styles.Palette.SidebarBG)
	phase := truncateRunes(strings.ToUpper(strings.TrimSpace(s.oneshotPhase)), width-lipgloss.Width(label+marker))
	contentWidth := lipgloss.Width(label + marker + phase)
	pad := lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", max(0, (width-contentWidth)/2)))
	return pad +
		s.styles.CardLabel.Background(bg).Render(label) +
		s.styles.Accent.Background(bg).Render(marker) +
		lipgloss.NewStyle().
			Foreground(lipgloss.Color(theme.Fg)).
			Bold(true).
			Background(bg).
			Render(phase)
}
