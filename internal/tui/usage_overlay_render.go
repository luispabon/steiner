package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/tui/theme"
)

const (
	usageBarCells   = 24
	usageLabelWidth = 13
	// usageResetCreditRows caps the banked reset expiries the overlay shows.
	usageResetCreditRows = 2
	// usageResetCreditMinRoom is the fewest cells worth aligning reset text into.
	usageResetCreditMinRoom = 16
	usageWarnPercent        = 75
	usageErrorPercent       = 90
	usageEmptyText          = "No configured providers report subscription usage."
	usageDay                = 24 * time.Hour
	usageWeek               = 7 * usageDay
)

// usageLevel classifies a usage percentage for styling.
type usageLevel int

const (
	usageLevelNormal usageLevel = iota
	usageLevelWarn
	usageLevelError
)

// usageFrame holds every input of one body render. The renderer reads nothing
// else, so equal frames produce equal lines.
type usageFrame struct {
	views        []quota.AccountView
	now          time.Time
	refreshing   bool
	spinnerFrame int
	styles       *theme.Styles
	width        int
}

func usageLevelFor(pct float64) usageLevel {
	switch {
	case pct >= usageErrorPercent:
		return usageLevelError
	case pct >= usageWarnPercent:
		return usageLevelWarn
	default:
		return usageLevelNormal
	}
}

func usageLevelStyle(styles *theme.Styles, pct float64) lipgloss.Style {
	switch usageLevelFor(pct) {
	case usageLevelError:
		return styles.ErrorStyle
	case usageLevelWarn:
		return styles.WarningStyle
	default:
		return styles.SuccessStyle
	}
}

// usageBar returns a usageBarCells wide bar filled in proportion to pct.
func usageBar(pct float64) string {
	filled := int(math.Round(min(max(pct, 0), 100) / 100 * usageBarCells))
	return strings.Repeat("█", filled) + strings.Repeat("░", usageBarCells-filled)
}

// usageMeter returns the bar for pct, styled by pct, followed by text.
func usageMeter(f usageFrame, pct float64, text string) string {
	return usageLevelStyle(f.styles, pct).Render(usageBar(pct) + " " + text)
}

// usageBodyLines renders the overlay body, one entry per terminal row.
func usageBodyLines(f usageFrame) []string {
	if len(f.views) == 0 {
		return []string{f.styles.FgMute.Render(usageEmptyText)}
	}
	var lines []string
	for i, v := range f.views {
		if i > 0 {
			lines = append(lines, f.styles.FgMute.Render(strings.Repeat("─", f.width)))
		}
		lines = append(lines, usageAccountLines(f, v)...)
	}
	return lines
}

// usageAccountLines renders one account: a header row, then its windows,
// budgets, spend and credits when usage was read. Banked resets share the
// right side of the window rows.
func usageAccountLines(f usageFrame, v quota.AccountView) []string {
	marker := "  "
	if v.Active {
		marker = f.styles.SuccessStyle.Render("●") + " "
	}
	left := marker + f.styles.CardLabel.Render(v.DisplayAlias)
	lines := []string{usageAlignRight(left, usageHeaderRight(f, v), f.width)}
	if v.Latest == nil || v.Unavailable != "" {
		return lines
	}
	snap := v.Latest
	var windowRows []int
	for i, w := range snap.Windows {
		windowRows = append(windowRows, len(lines))
		lines = append(lines, usageWindowLine(f, w))
		lines = appendWindowTrend(lines, f, v.WindowProjections, i, w.UsedPercent)
	}
	lines = overlayResetCredits(lines, windowRows, f, snap)
	var spend []string
	for i, b := range snap.Budgets {
		if b.Limit == nil {
			text := fmt.Sprintf("%s%.2f", usageMoneyPrefix(b.Currency), b.Used)
			if b.Label != quota.BudgetLabelSpend {
				text = b.Label + " " + text
			}
			spend = append(spend, text)
			continue
		}
		lines = append(lines, usageBudgetLine(f, b))
		lines = appendTrend(lines, f, v.BudgetProjections, i)
	}
	if len(spend) > 0 {
		lines = append(lines, usageRow(lipgloss.NewStyle().Bold(true).Render("spend"), strings.Join(spend, " · ")))
	}
	if snap.Credits != "" {
		lines = append(lines, usageRow("credits", snap.Credits))
	}
	return lines
}

// resetCreditRightLines returns the right-side banked reset block: the available
// count and up to usageResetCreditRows soonest unexpired expiries. It returns
// nothing when the provider reports no available resets.
func resetCreditRightLines(f usageFrame, snap *quota.Snapshot) []string {
	if snap.ResetCreditsAvailable == nil || *snap.ResetCreditsAvailable <= 0 {
		return nil
	}
	style := f.styles.FgDim
	lines := []string{style.Bold(true).Render(fmt.Sprintf("Resets: %d available", *snap.ResetCreditsAvailable))}
	credits := quota.UnexpiredResetCredits(snap.ResetCredits, f.now)
	credits = credits[:min(len(credits), usageResetCreditRows)]
	for _, credit := range credits {
		when := credit.ExpiresAt.In(f.now.Location())
		lines = append(lines, style.Render(fmt.Sprintf("%s (%s)", when.Format("2 Jan 15:04"), usageResetCreditDuration(credit.ExpiresAt.Sub(f.now)))))
	}
	return lines
}

// usageResetCreditDuration renders a reset credit's remaining time without
// zero padding, such as 5d3h or 2h7m.
func usageResetCreditDuration(d time.Duration) string {
	days := int(d / (24 * time.Hour))
	hours := int(d/time.Hour) % 24
	if days > 0 {
		return fmt.Sprintf("%dd%dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, int(d/time.Minute)%60)
	}
	if minutes := int(d / time.Minute); minutes > 0 {
		return fmt.Sprintf("%dm", minutes)
	}
	return "<1m"
}

// overlayResetCredits aligns the reset block against consecutive rows starting
// at the first window, so its lines stay together even when window trends add
// rows. It keeps the whole block out of the body when a target row lacks room
// for its widest line, so the bars keep readable widths at narrow terminals.
// Without window rows it appends the block as its own rows.
func overlayResetCredits(lines []string, windowRows []int, f usageFrame, snap *quota.Snapshot) []string {
	right := resetCreditRightLines(f, snap)
	if len(right) == 0 {
		return lines
	}
	if len(windowRows) == 0 {
		return append(lines, right...)
	}
	widest := 0
	for _, row := range right {
		widest = max(widest, lipgloss.Width(row))
	}
	start := windowRows[0]
	for i := range right {
		index := start + i
		if index >= len(lines) {
			break
		}
		if f.width-lipgloss.Width(lines[index])-1 < max(usageResetCreditMinRoom, widest) {
			return lines
		}
	}
	for i, row := range right {
		index := start + i
		if index >= len(lines) {
			lines = append(lines, usageAlignRight("", row, f.width))
			continue
		}
		lines[index] = usageAlignRight(lines[index], row, f.width)
	}
	return lines
}

// appendTrend appends the trend row for projs[i] when that projection is usable.
func appendTrend(lines []string, f usageFrame, projs []quota.Projection, i int) []string {
	if i >= len(projs) || !projs[i].OK {
		return lines
	}
	if projs[i].BeforeReset {
		text := fmt.Sprintf("  └─ trend: empty by %s (before reset) ", usageResetTime(projs[i].EmptyAt, f.now))
		return append(lines, f.styles.WarningStyle.Render(text)+f.styles.ErrorStyle.Render("✗"))
	}
	return append(lines, "  └─ trend: lasts past reset "+f.styles.SuccessStyle.Render("✓"))
}

// usageAtLimit reports whether pct displays as a full window. It rounds half to
// even, the rounding the window row's %3.0f percentage text uses, so the trend
// row always agrees with the percentage shown beside it.
func usageAtLimit(pct float64) bool {
	return math.RoundToEven(pct) >= 100
}

// appendWindowTrend appends the trend row for the window projs[i] was projected
// from. A window that displays as full is already at its limit, so it reads as
// exhausted instead of forecast. A forecast whose time has already arrived is
// not a forecast and is dropped.
func appendWindowTrend(lines []string, f usageFrame, projs []quota.Projection, i int, pct float64) []string {
	if usageAtLimit(pct) {
		return append(lines, f.styles.ErrorStyle.Render("  └─ trend: limit reached ✗"))
	}
	if i < len(projs) && projs[i].OK && projs[i].BeforeReset && !projs[i].EmptyAt.After(f.now) {
		return lines
	}
	return appendTrend(lines, f, projs, i)
}

// usageRow renders a label padded to the label column, followed by value.
// A label at or past the column still gets one space before value.
func usageRow(label, value string) string {
	pad := max(usageLabelWidth-lipgloss.Width(label), 1)
	return "  " + label + strings.Repeat(" ", pad) + value
}

func usagePeriodRow(label, value string) string {
	return usageRow(lipgloss.NewStyle().Bold(true).Render(label), value)
}

func usageWindowLine(f usageFrame, w quota.Window) string {
	line := usagePeriodRow(w.Label, usageMeter(f, w.UsedPercent, fmt.Sprintf("%3.0f%%", w.UsedPercent)))
	if !w.ResetsAt.IsZero() {
		line += "  " + usageResetText(f, w.ResetsAt)
	}
	return line
}

// usageMoneyPrefix renders a budget currency as the prefix for an amount.
// Known currencies use their symbol whatever their case, any other non-empty
// code renders as the code followed by a space, and an empty code keeps "$"
// for the providers that report no currency.
func usageMoneyPrefix(currency string) string {
	code := strings.ToUpper(strings.TrimSpace(currency))
	switch code {
	case "EUR":
		return "€"
	case "", "USD":
		return "$"
	default:
		return code + " "
	}
}

func usageBudgetLine(f usageFrame, b quota.Budget) string {
	pct := 0.0
	if *b.Limit > 0 {
		pct = b.Used / *b.Limit * 100
	}
	prefix := usageMoneyPrefix(b.Currency)
	amounts := fmt.Sprintf("%s%.2f / %s%.2f", prefix, b.Used, prefix, *b.Limit)
	line := usagePeriodRow(b.Label, usageMeter(f, pct, amounts))
	if b.Period != "" {
		line += "  " + b.Period
	}
	if b.ResetsAt != nil {
		line += "  " + usageResetText(f, *b.ResetsAt)
	}
	return line
}

// usageHeaderRight renders the right side of an account header: the static
// unavailable reason, or the plan and freshness.
func usageHeaderRight(f usageFrame, v quota.AccountView) string {
	if v.Unavailable != "" {
		return f.styles.FgMute.Render(v.Unavailable)
	}
	var parts []string
	if v.Latest != nil && v.Latest.Plan != "" {
		parts = append(parts, f.styles.CardLabel.Render(v.Latest.Plan))
	}
	if fresh := usageFreshness(f, v); fresh != "" {
		parts = append(parts, fresh)
	}
	return strings.Join(parts, " · ")
}

// usageFreshness renders the refresh state, the age of the latest snapshot and
// any fetch error.
func usageFreshness(f usageFrame, v quota.AccountView) string {
	var parts []string
	switch {
	case v.Refreshing || f.refreshing:
		spinner := spinnerFrames[f.spinnerFrame%len(spinnerFrames)]
		parts = append(parts, f.styles.Accent.Render(spinner)+" refreshing…")
	case v.Latest != nil:
		parts = append(parts, "updated "+quota.ShortDuration(f.now.Sub(v.Latest.FetchedAt))+" ago")
	}
	if v.Err != "" {
		parts = append(parts, f.styles.ErrorStyle.Render("unavailable: "+v.Err))
	}
	return strings.Join(parts, " · ")
}

// usageResetText renders a reset time with the time left until it.
func usageResetText(f usageFrame, t time.Time) string {
	return usageResetTime(t, f.now) + " (" + quota.ShortDuration(t.Sub(f.now)) + ")"
}

// usageResetTime formats t in now's location: 15:04 on the same day, Mon 15:04
// within seven days, and 2 Jan beyond that.
func usageResetTime(t, now time.Time) string {
	t = t.In(now.Location())
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	switch {
	case y1 == y2 && m1 == m2 && d1 == d2:
		return t.Format("15:04")
	case t.Before(now.Add(usageWeek)):
		return t.Format("Mon 15:04")
	default:
		return t.Format("2 Jan")
	}
}

// usageAlignRight places right at the end of width. When both sides cannot
// fit, right is truncated first and then left, so the row never exceeds width.
// A width of zero or less joins the non-empty sides with one space.
func usageAlignRight(left, right string, width int) string {
	if width <= 0 {
		if right == "" {
			return left
		}
		return left + " " + right
	}
	if right == "" {
		return usageFit(left, width)
	}
	left = usageFit(left, width-2)
	room := width - lipgloss.Width(left) - 1
	if room <= 0 {
		return left
	}
	right = usageFit(right, room)
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	return left + strings.Repeat(" ", gap) + right
}

// usageFit truncates s to width cells with an ellipsis, closing any open style
// when it cuts.
func usageFit(s string, width int) string {
	if lipgloss.Width(s) <= width {
		return s
	}
	return ansi.Truncate(s, max(width, 0), "…") + "\x1b[0m"
}
