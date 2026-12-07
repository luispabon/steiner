package tui

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// usageTestNow is the fixed clock for render tests (Wednesday 14 Oct 2026, 12:00 UTC).
var usageTestNow = time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)

func usageTestFrame(t *testing.T, views ...quota.AccountView) usageFrame {
	t.Helper()
	m := newModel(Config{}, nil)
	if m.styles == nil {
		t.Fatal("newModel left styles unset")
	}
	return usageFrame{views: views, now: usageTestNow, styles: m.styles, width: 80}
}

func usageStrippedLines(f usageFrame) []string {
	lines := usageBodyLines(f)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansi.Strip(l)
	}
	return out
}

func usageContains(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// usageSGRRe matches one SGR escape and captures its parameters.
var usageSGRRe = regexp.MustCompile("\x1b\\[([0-9;]*)m")

// usageStyled renders text with style. It fails when no SGR is produced, so a
// style assertion cannot pass on unstyled text.
func usageStyled(t *testing.T, style lipgloss.Style, text string) string {
	t.Helper()
	out := style.Render(text)
	if !strings.Contains(out, "\x1b[") {
		t.Fatalf("style rendered %q without SGR, so style checks cannot observe it", out)
	}
	return out
}

// usageOpenSGR returns the SGR parameters, joined by ";", that are open where
// text first appears in s. A reset clears them.
func usageOpenSGR(t *testing.T, s, text string) string {
	t.Helper()
	i := strings.Index(s, text)
	if i < 0 {
		t.Fatalf("%q missing from %q", text, s)
	}
	var open []string
	for _, m := range usageSGRRe.FindAllStringSubmatch(s[:i], -1) {
		if m[1] == "" || m[1] == "0" {
			open = nil
			continue
		}
		open = append(open, m[1])
	}
	return strings.Join(open, ";")
}

// usageTrimSpinner drops the leading spinner frame and its space from a stripped
// refreshing freshness string. It fails when no one-cell frame leads the text.
func usageTrimSpinner(t *testing.T, s string) string {
	t.Helper()
	frame, rest, ok := strings.Cut(s, " ")
	if !ok || lipgloss.Width(frame) != 1 {
		t.Fatalf("freshness %q lacks a one-cell spinner frame", s)
	}
	return rest
}

func TestUsageLevelFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		pct  float64
		want usageLevel
	}{
		{0, usageLevelNormal},
		{46, usageLevelNormal},
		{74, usageLevelNormal},
		{75, usageLevelWarn},
		{89.9, usageLevelWarn},
		{90, usageLevelError},
		{92, usageLevelError},
	}
	for _, tt := range tests {
		if got := usageLevelFor(tt.pct); got != tt.want {
			t.Errorf("usageLevelFor(%v) = %v, want %v", tt.pct, got, tt.want)
		}
	}
}

func TestUsageBarCells(t *testing.T) {
	t.Parallel()
	tests := []struct {
		pct    float64
		filled int
	}{
		{0, 0}, {46, 11}, {74, 18}, {92, 22}, {100, 24}, {150, 24},
	}
	for _, tt := range tests {
		bar := usageBar(tt.pct)
		if got := strings.Count(bar, "█"); got != tt.filled {
			t.Errorf("usageBar(%v) filled = %d, want %d", tt.pct, got, tt.filled)
		}
		if got := strings.Count(bar, "░"); got != usageBarCells-tt.filled {
			t.Errorf("usageBar(%v) empty = %d, want %d", tt.pct, got, usageBarCells-tt.filled)
		}
	}
}

func TestUsageHeaderActiveMarkerAndRightAlignment(t *testing.T) {
	t.Parallel()
	fetched := usageTestNow.Add(-3 * time.Minute)
	tests := []struct {
		name   string
		active bool
		prefix string
	}{
		{"active", true, "● work"},
		{"inactive", false, "  work"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				ProviderType: "claude_subscription",
				DisplayAlias: "work",
				Active:       tt.active,
				Latest:       &quota.Snapshot{Plan: "Max", FetchedAt: fetched},
			})
			header := usageStrippedLines(f)[0]
			if !strings.HasPrefix(header, tt.prefix) {
				t.Errorf("header %q does not start with %q", header, tt.prefix)
			}
			if strings.Contains(header, "claude_subscription") {
				t.Errorf("header %q repeats the provider type, want the alias only", header)
			}
			if !strings.HasSuffix(header, "Max · updated 3m ago") {
				t.Errorf("header %q does not end with plan and freshness", header)
			}
			if w := lipgloss.Width(header); w != f.width {
				t.Errorf("header width = %d, want %d", w, f.width)
			}
		})
	}
}

func TestUsageFreshness(t *testing.T) {
	t.Parallel()
	fetched := usageTestNow.Add(-5 * time.Minute)
	tests := []struct {
		name       string
		view       quota.AccountView
		refreshing bool
		spinner    bool
		want       string
	}{
		{"updated", quota.AccountView{Latest: &quota.Snapshot{FetchedAt: fetched}}, false, false, "updated 5m ago"},
		{"snapshot during overlay refresh", quota.AccountView{Latest: &quota.Snapshot{FetchedAt: fetched}}, true, true, "refreshing…"},
		{"refreshing account", quota.AccountView{Refreshing: true}, false, true, "refreshing…"},
		{"error with age", quota.AccountView{Latest: &quota.Snapshot{FetchedAt: fetched}, Err: "401"}, false, false, "updated 5m ago · unavailable: 401"},
		{"error without snapshot", quota.AccountView{Err: "401"}, false, false, "unavailable: 401"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t)
			f.refreshing = tt.refreshing
			got := ansi.Strip(usageFreshness(f, tt.view))
			if tt.spinner {
				got = usageTrimSpinner(t, got)
			}
			if got != tt.want {
				t.Errorf("usageFreshness() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUsageFreshnessDuringGlobalRefresh(t *testing.T) {
	t.Parallel()
	fetched := usageTestNow.Add(-5 * time.Minute)
	tests := []struct {
		name string
		view quota.AccountView
		want string
	}{
		{"in-flight account", quota.AccountView{Refreshing: true, Latest: &quota.Snapshot{FetchedAt: fetched}}, "refreshing…"},
		{"snapshot during refresh", quota.AccountView{Latest: &quota.Snapshot{FetchedAt: fetched}}, "refreshing…"},
		{"snapshot error during refresh", quota.AccountView{Latest: &quota.Snapshot{FetchedAt: fetched}, Err: "401"}, "refreshing… · unavailable: 401"},
		{"error without snapshot during refresh", quota.AccountView{Err: "401"}, "refreshing… · unavailable: 401"},
		{"never fetched", quota.AccountView{}, "refreshing…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t)
			f.refreshing = true
			got := usageTrimSpinner(t, ansi.Strip(usageFreshness(f, tt.view)))
			if got != tt.want {
				t.Errorf("usageFreshness() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUsageResetTime(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{"today", usageTestNow.Add(3*time.Hour + 30*time.Minute), "15:30"},
		{"within seven days", time.Date(2026, 10, 16, 9, 15, 0, 0, time.UTC), "Fri 09:15"},
		{"beyond seven days", time.Date(2026, 10, 30, 9, 15, 0, 0, time.UTC), "30 Oct"},
	}
	for _, tt := range tests {
		if got := usageResetTime(tt.at, usageTestNow); got != tt.want {
			t.Errorf("%s: usageResetTime() = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestUsageWindowLineMeterAndReset(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Latest: &quota.Snapshot{Windows: []quota.Window{
			{Label: "5h", UsedPercent: 74, ResetsAt: usageTestNow.Add(2*time.Hour + 5*time.Minute)},
		}},
	})
	lines := usageStrippedLines(f)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), lines)
	}
	line := lines[1]
	if !strings.Contains(line, strings.Repeat("█", 18)+strings.Repeat("░", 6)) {
		t.Errorf("window bar wrong in %q", line)
	}
	for _, want := range []string{"5h", " 74%", "14:05 (2h05m)"} {
		if !strings.Contains(line, want) {
			t.Errorf("window line %q missing %q", line, want)
		}
	}
}

func TestUsageWindowLineMultiDayReset(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Latest: &quota.Snapshot{Windows: []quota.Window{
			{Label: "weekly", UsedPercent: 46, ResetsAt: usageTestNow.Add(41 * time.Hour)},
		}},
	})
	line := usageStrippedLines(f)[1]
	if !strings.Contains(line, "(1d17h)") {
		t.Errorf("window line %q missing the days and hours countdown", line)
	}
}

func TestUsageTrendLines(t *testing.T) {
	t.Parallel()
	emptyAt := time.Date(2026, 10, 14, 15, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		p    quota.Projection
		want string
	}{
		{"empty before reset", quota.Projection{OK: true, BeforeReset: true, EmptyAt: emptyAt}, "  └─ trend: empty by 15:00"},
		{"lasts past reset", quota.Projection{OK: true}, "  └─ trend: lasts past reset ✓"},
		{"no projection", quota.Projection{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				DisplayAlias:      "work",
				Latest:            &quota.Snapshot{Windows: []quota.Window{{Label: "5h", UsedPercent: 46, ResetsAt: usageTestNow.Add(2 * time.Hour)}}},
				WindowProjections: []quota.Projection{tt.p},
			})
			lines := usageStrippedLines(f)
			if tt.want == "" {
				if usageContains(lines, "trend:") {
					t.Errorf("unexpected trend line in %q", lines)
				}
				return
			}
			if !usageContains(lines, tt.want) {
				t.Errorf("lines %q missing %q", lines, tt.want)
			}
		})
	}
}

func TestUsageWindowTrendLimitReached(t *testing.T) {
	t.Parallel()
	const limitRow = "  └─ trend: limit reached ✗"
	forecast := quota.Projection{OK: true, BeforeReset: true, EmptyAt: usageTestNow.Add(time.Hour)}
	tests := []struct {
		name    string
		pct     float64
		proj    quota.Projection
		wantPct string
		want    string
	}{
		{"below rounding threshold keeps the forecast", 99.4, forecast, " 99%", "  └─ trend: empty by 13:00 (before reset) ✗"},
		{"rounds up to full", 99.5, forecast, "100%", limitRow},
		{"exactly full", 100, quota.Projection{}, "100%", limitRow},
		{"full with a stale forecast", 100, forecast, "100%", limitRow},
		{"over capacity", 140, quota.Projection{}, "140%", limitRow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				DisplayAlias:      "work",
				Latest:            &quota.Snapshot{Windows: []quota.Window{{Label: "5h", UsedPercent: tt.pct, ResetsAt: usageTestNow.Add(2 * time.Hour)}}},
				WindowProjections: []quota.Projection{tt.proj},
			})
			lines := usageAccountLines(f, f.views[0])
			if len(lines) != 3 {
				t.Fatalf("got %d lines, want header, window and trend: %q", len(lines), lines)
			}
			if window := ansi.Strip(lines[1]); !strings.Contains(window, tt.wantPct) {
				t.Errorf("window row %q does not show %q", window, tt.wantPct)
			}
			if got := ansi.Strip(lines[2]); got != tt.want {
				t.Errorf("trend row = %q, want %q", got, tt.want)
			}
			if tt.want == limitRow {
				if got, want := lines[2], usageStyled(t, f.styles.ErrorStyle, limitRow); got != want {
					t.Errorf("limit row = %q, want the error style %q", got, want)
				}
			}
		})
	}
}

func TestUsageWindowTrendDropsPassedForecast(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		emptyAt time.Time
		want    string
	}{
		{"future forecast", usageTestNow.Add(30 * time.Minute), "  └─ trend: empty by 12:30 (before reset) ✗"},
		{"forecast at render time", usageTestNow, ""},
		{"forecast in the past", usageTestNow.Add(-30 * time.Minute), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				DisplayAlias:      "work",
				Latest:            &quota.Snapshot{Windows: []quota.Window{{Label: "5h", UsedPercent: 92, ResetsAt: usageTestNow.Add(2 * time.Hour)}}},
				WindowProjections: []quota.Projection{{OK: true, BeforeReset: true, EmptyAt: tt.emptyAt}},
			})
			lines := usageAccountLines(f, f.views[0])
			if tt.want == "" {
				if len(lines) != 2 {
					t.Fatalf("got %d lines, want header and window only: %q", len(lines), lines)
				}
				return
			}
			if len(lines) != 3 || ansi.Strip(lines[2]) != tt.want {
				t.Errorf("lines = %q, want trend row %q", lines, tt.want)
			}
		})
	}
}

func TestUsageBudgetLine(t *testing.T) {
	t.Parallel()
	limit := 50.0
	resets := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	f := usageTestFrame(t, quota.AccountView{
		DisplayAlias: "work",
		Latest: &quota.Snapshot{Budgets: []quota.Budget{
			{Label: "month", Used: 40, Limit: &limit, Period: "monthly", ResetsAt: &resets},
		}},
	})
	lines := usageStrippedLines(f)
	line := lines[1]
	for _, want := range []string{strings.Repeat("█", 19) + strings.Repeat("░", 5), "$40.00 / $50.00", "monthly", "31 Oct (16d12h)"} {
		if !strings.Contains(line, want) {
			t.Errorf("budget line %q missing %q", line, want)
		}
	}
}

func TestUsageBudgetCurrencyRendering(t *testing.T) {
	t.Parallel()
	limit := 50.0
	resets := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		currency  string
		want      string
		wantSpend string
	}{
		{"no currency keeps dollar", "", "$40.00 / $50.00", "today $0.40"},
		{"usd keeps dollar", "USD", "$40.00 / $50.00", "today $0.40"},
		{"lowercase usd keeps dollar", "usd", "$40.00 / $50.00", "today $0.40"},
		{"eur uses euro sign", "EUR", "€40.00 / €50.00", "today €0.40"},
		{"padded lowercase eur uses euro sign", " eur ", "€40.00 / €50.00", "today €0.40"},
		{"other code prefixes the amount", "GBP", "GBP 40.00 / GBP 50.00", "today GBP 0.40"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := usageTestFrame(t, quota.AccountView{
				DisplayAlias: "work",
				Latest: &quota.Snapshot{Budgets: []quota.Budget{
					{Label: "month", Used: 40, Limit: &limit, Currency: tt.currency, Period: "monthly", ResetsAt: &resets},
					{Label: "today", Used: 0.4, Currency: tt.currency},
				}},
			})
			lines := usageStrippedLines(f)
			if len(lines) != 3 {
				t.Fatalf("got %d lines, want header, budget and spend: %q", len(lines), lines)
			}
			if !strings.Contains(lines[1], tt.want) {
				t.Errorf("budget row %q missing %q", lines[1], tt.want)
			}
			if want := "  spend        " + tt.wantSpend; lines[2] != want {
				t.Errorf("spend row = %q, want %q", lines[2], want)
			}
		})
	}
}

func TestUsageSpendAndCreditsRows(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		DisplayAlias: "work",
		Latest: &quota.Snapshot{
			Budgets: []quota.Budget{
				{Label: "today", Used: 0.4},
				{Label: "week", Used: 3.1},
				{Label: "month", Used: 12.5},
			},
			Credits: "$9.99",
		},
	})
	rawLines := usageAccountLines(f, f.views[0])
	if want := usageStyled(t, lipgloss.NewStyle().Bold(true), "spend"); !strings.Contains(rawLines[1], want) {
		t.Errorf("spend row %q does not render spend in bold", rawLines[1])
	}
	lines := usageStrippedLines(f)
	want := []string{
		"  spend        today $0.40 · week $3.10 · month $12.50",
		"  credits      $9.99",
	}
	if len(lines) != 3 || lines[1] != want[0] || lines[2] != want[1] {
		t.Errorf("got %q, want spend and credits rows %q", lines, want)
	}
}

func TestUsageResetCreditRows(t *testing.T) {
	t.Parallel()
	available := 2
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "codex",
		DisplayAlias: "work",
		Latest: &quota.Snapshot{
			Windows:               []quota.Window{{Label: "5h", Duration: 5 * time.Hour, UsedPercent: 10}},
			ResetCreditsAvailable: &available,
			ResetCredits: []quota.ResetCredit{
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2026, 12, 13, 4, 11, 9, 0, time.UTC)},
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)},
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2026, 12, 12, 20, 32, 51, 524107000, time.UTC)},
			},
		},
	})
	lines := usageStrippedLines(f)
	want := []string{
		"  resets       2 available",
		"  reset 1      expires 2026-12-12 20:32:51 UTC",
		"  reset 2      expires 2026-12-13 04:11:09 UTC",
	}
	if len(lines) != 5 || lines[1] != want[0] || lines[2] != want[1] || lines[3] != want[2] {
		t.Errorf("got %q, want reset rows under the header: %q", lines, want)
	}
	if !strings.Contains(lines[4], "5h") {
		t.Errorf("window row %q does not follow reset rows", lines[4])
	}
}

func TestUsageResetCreditRowsFitNarrowWidth(t *testing.T) {
	t.Parallel()
	available := 2
	tests := []struct {
		name         string
		width        int
		fullCountRow bool
	}{
		{"expiry rows truncate first", 30, true},
		{"count row truncates too", 20, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				ProviderType: "codex",
				DisplayAlias: "work",
				Latest: &quota.Snapshot{
					ResetCreditsAvailable: &available,
					ResetCredits: []quota.ResetCredit{
						{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2026, 12, 12, 20, 32, 51, 0, time.UTC)},
					},
				},
			})
			f.width = tt.width
			lines := usageStrippedLines(f)
			if len(lines) != 3 {
				t.Fatalf("got %d lines, want header, count and one expiry: %q", len(lines), lines)
			}
			count := lines[1]
			if w := lipgloss.Width(count); w > tt.width {
				t.Errorf("count row %q width %d exceeds %d", count, w, tt.width)
			}
			if !strings.HasPrefix(count, "  resets") {
				t.Errorf("count row %q lost its label", count)
			}
			if tt.fullCountRow {
				if want := "  resets       2 available"; count != want {
					t.Errorf("count row = %q, want %q", count, want)
				}
			} else if !strings.HasSuffix(count, "…") {
				t.Errorf("count row %q is not truncated with an ellipsis", count)
			}
			expiry := lines[2]
			if w := lipgloss.Width(expiry); w > tt.width {
				t.Errorf("expiry row %q width %d exceeds %d", expiry, w, tt.width)
			}
			if !strings.HasSuffix(expiry, "…") {
				t.Errorf("expiry row %q is not truncated with an ellipsis", expiry)
			}
		})
	}
}

func TestUsageResetCreditRowsHiddenWithoutAvailableCount(t *testing.T) {
	t.Parallel()
	zero := 0
	tests := []struct {
		name      string
		available *int
	}{
		{"nil count", nil},
		{"zero count", &zero},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				ProviderType: "codex",
				DisplayAlias: "work",
				Latest: &quota.Snapshot{
					ResetCreditsAvailable: tt.available,
					ResetCredits: []quota.ResetCredit{
						{ResetType: "codex_rate_limits", ExpiresAt: usageTestNow.Add(48 * time.Hour)},
					},
				},
			})
			if lines := usageStrippedLines(f); len(lines) != 1 {
				t.Errorf("got %q, want only the header row", lines)
			}
		})
	}
}

func TestUsageSpendOnlyRowHasNoDuplicateLabel(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		DisplayAlias: "litellm",
		Latest: &quota.Snapshot{
			Budgets: []quota.Budget{{Label: "spend", Used: 3.25}},
		},
	})
	rawLines := usageAccountLines(f, f.views[0])
	if want := usageStyled(t, lipgloss.NewStyle().Bold(true), "spend"); !strings.Contains(rawLines[1], want) {
		t.Errorf("spend row %q does not render spend in bold", rawLines[1])
	}
	lines := usageStrippedLines(f)
	want := "  spend        $3.25"
	if len(lines) != 2 || lines[1] != want {
		t.Errorf("got %q, want spend row %q", lines, want)
	}
}

func TestUsageRowLabelSeparator(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		label string
		want  string
	}{
		{"short label aligned to column", "5h", "  5h           X"},
		{"label filling column keeps separator", "abcdefghijklm", "  abcdefghijklm X"},
		{"label past column keeps separator", "codex_other 5h", "  codex_other 5h X"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ansi.Strip(usageRow(tt.label, "X")); got != tt.want {
				t.Errorf("usageRow(%q) = %q, want %q", tt.label, got, tt.want)
			}
		})
	}
}

func TestUsageLongWindowLabelBarSeparator(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "codex",
		DisplayAlias: "work",
		Latest: &quota.Snapshot{Windows: []quota.Window{
			{Label: "codex_other 5h", UsedPercent: 10},
		}},
	})
	line := usageStrippedLines(f)[1]
	want := "  codex_other 5h " + strings.Repeat("█", 2) + strings.Repeat("░", 22) + "  10%"
	if line != want {
		t.Errorf("window row = %q, want %q", line, want)
	}
}

func TestUsageStaticUnavailableRow(t *testing.T) {
	t.Parallel()
	const reason = "API key mode: no subscription usage"
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "openai",
		DisplayAlias: "api",
		Unavailable:  reason,
	})
	lines := usageStrippedLines(f)
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
	}
	if !strings.HasSuffix(lines[0], reason) {
		t.Errorf("row %q does not end with %q", lines[0], reason)
	}
}

func TestUsageErrorRows(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Err:          "401 unauthorized",
	})
	lines := usageStrippedLines(f)
	if len(lines) != 1 || !strings.HasSuffix(lines[0], "unavailable: 401 unauthorized") {
		t.Errorf("error row = %q, want one line ending with unavailable error", lines)
	}
}

func TestUsageEmptyState(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t)
	lines := usageStrippedLines(f)
	if len(lines) != 1 || lines[0] != "No configured providers report subscription usage." {
		t.Errorf("empty state = %q", lines)
	}
}

func TestUsageBudgetLineExactRow(t *testing.T) {
	t.Parallel()
	limit := 50.0
	resets := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	f := usageTestFrame(t, quota.AccountView{
		DisplayAlias: "work",
		Latest: &quota.Snapshot{Budgets: []quota.Budget{
			{Label: "month", Used: 40, Limit: &limit, Period: "monthly", ResetsAt: &resets},
		}},
	})
	got := usageStrippedLines(f)[1]
	want := "  month        " + strings.Repeat("█", 19) + strings.Repeat("░", 5) + " $40.00 / $50.00  monthly  31 Oct (16d12h)"
	if got != want {
		t.Errorf("budget row = %q, want %q", got, want)
	}
}

func TestUsageHeaderTruncatesLongErrorWithinWidth(t *testing.T) {
	t.Parallel()
	const width = 32
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Active:       true,
		Latest:       &quota.Snapshot{Plan: "Max", FetchedAt: usageTestNow.Add(-3 * time.Minute)},
		Err:          strings.Repeat("upstream returned an unexpected payload ", 8),
	})
	f.width = width
	header := usageStrippedLines(f)[0]
	if w := lipgloss.Width(header); w != width {
		t.Errorf("header width = %d, want %d: %q", w, width, header)
	}
	if !strings.HasPrefix(header, "● work") || !strings.Contains(header, "…") {
		t.Errorf("header %q lost its label or was not truncated", header)
	}
}

func TestUsageOverlayBoxKeepsWidthWithLongError(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m.usageOverlay = m.usageOverlay.Open()
	m.usageOverlay.OverlayShell = m.usageOverlay.WithDimensions(50, 40)
	m.usageOverlay.views = []quota.AccountView{{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Active:       true,
		Err:          strings.Repeat("upstream error ", 20),
	}}
	lines := strings.Split(ansi.Strip(m.usageOverlay.View()), "\n")
	if len(lines) < 2 {
		t.Fatalf("overlay rendered %d lines", len(lines))
	}
	width := lipgloss.Width(lines[0])
	if width > 50 {
		t.Errorf("overlay width = %d, exceeds terminal width 50", width)
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w != width {
			t.Errorf("overlay line %d width = %d, want %d: %q", i, w, width, l)
		}
	}
}

func TestUsageHeaderUsesCardLabelForAliasAndPlan(t *testing.T) {
	t.Parallel()
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Active:       true,
		Latest:       &quota.Snapshot{Plan: "Max", FetchedAt: usageTestNow.Add(-3 * time.Minute)},
	})
	header := usageAccountLines(f, f.views[0])[0]
	for _, text := range []string{"work", "Max"} {
		if want := usageStyled(t, f.styles.CardLabel, text); !strings.Contains(header, want) {
			t.Errorf("header %q lacks the CardLabel style for %q", header, text)
		}
	}
}

func TestUsagePeriodLabelsBoldNotAccented(t *testing.T) {
	t.Parallel()
	limit := 50.0
	f := usageTestFrame(t)
	accent := usageOpenSGR(t, usageStyled(t, f.styles.Accent, "X"), "X")
	if accent == "" {
		t.Fatal("accent style has no SGR parameters to compare against")
	}
	tests := []struct {
		name  string
		label string
		line  string
	}{
		{"window", "5h", usageWindowLine(f, quota.Window{Label: "5h", UsedPercent: 10})},
		{"budget", "month", usageBudgetLine(f, quota.Budget{Label: "month", Used: 4, Limit: &limit})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			open := usageOpenSGR(t, tt.line, tt.label)
			if !slices.Contains(strings.Split(open, ";"), "1") {
				t.Errorf("%q label SGR %q lacks bold", tt.label, open)
			}
			if strings.Contains(open, accent) {
				t.Errorf("%q label SGR %q carries the accent colour", tt.label, open)
			}
		})
	}
}

func TestUsageTrendRowGlyphStyle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		p      quota.Projection
		text   string
		styled func(t *testing.T, s *theme.Styles) string
	}{
		{"lasts past reset", quota.Projection{OK: true}, "  └─ trend: lasts past reset ✓", func(t *testing.T, s *theme.Styles) string {
			return "  └─ trend: lasts past reset " + usageStyled(t, s.SuccessStyle, "✓")
		}},
		{"empty before reset", quota.Projection{OK: true, BeforeReset: true, EmptyAt: usageTestNow.Add(time.Hour)}, "  └─ trend: empty by 13:00 (before reset) ✗", func(t *testing.T, s *theme.Styles) string {
			return usageStyled(t, s.WarningStyle, "  └─ trend: empty by 13:00 (before reset) ") + usageStyled(t, s.ErrorStyle, "✗")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t, quota.AccountView{
				DisplayAlias:      "work",
				Latest:            &quota.Snapshot{Windows: []quota.Window{{Label: "5h", UsedPercent: 46, ResetsAt: usageTestNow.Add(2 * time.Hour)}}},
				WindowProjections: []quota.Projection{tt.p},
			})
			lines := usageAccountLines(f, f.views[0])
			if len(lines) != 3 {
				t.Fatalf("got %d lines, want header, window and trend: %q", len(lines), lines)
			}
			if got := ansi.Strip(lines[2]); got != tt.text {
				t.Errorf("trend row = %q, want %q", got, tt.text)
			}
			if want := tt.styled(t, f.styles); !strings.HasSuffix(lines[2], want) {
				t.Errorf("trend row %q does not end with the styled suffix %q", lines[2], want)
			}
		})
	}
}

func TestUsageRefreshingFreshnessUsesAccentSpinner(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		overlay bool
		view    quota.AccountView
	}{
		{"account refreshing", false, quota.AccountView{Refreshing: true}},
		{"snapshot during overlay refresh", true, quota.AccountView{Latest: &quota.Snapshot{FetchedAt: usageTestNow.Add(-5 * time.Minute)}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := usageTestFrame(t)
			f.refreshing = tt.overlay
			raw := usageFreshness(f, tt.view)
			frame, ok := strings.CutSuffix(ansi.Strip(raw), " refreshing…")
			if !ok || lipgloss.Width(frame) != 1 {
				t.Fatalf("freshness %q, want a one-cell spinner frame then \" refreshing…\"", ansi.Strip(raw))
			}
			if want := usageStyled(t, f.styles.Accent, frame); !strings.Contains(raw, want) {
				t.Errorf("freshness %q does not style the spinner frame with the accent", raw)
			}
		})
	}
}

func TestUsageProviderBlocksSeparatedByRule(t *testing.T) {
	t.Parallel()
	first := usageTestFullView()
	f := usageTestFrame(t, first, quota.AccountView{DisplayAlias: "home", Unavailable: "no credentials"})
	lines := usageStrippedLines(f)
	rule := len(usageAccountLines(f, first))
	if rule >= len(lines) {
		t.Fatalf("got %d lines, want a second block after row %d", len(lines), rule)
	}
	want := strings.Repeat("─", f.width)
	if got := lines[rule]; got != want {
		t.Errorf("row %d = %q, want a rule of %d ─ cells", rule, got, f.width)
	}
	if raw, styled := usageBodyLines(f)[rule], usageStyled(t, f.styles.FgMute, want); raw != styled {
		t.Errorf("rule %q is not the FgMute style of the inner width", raw)
	}
}

func TestUsageRenderIsPure(t *testing.T) {
	t.Parallel()
	limit := 10.0
	f := usageTestFrame(t, quota.AccountView{
		ProviderType: "claude_subscription",
		DisplayAlias: "work",
		Active:       true,
		Latest: &quota.Snapshot{
			Plan:      "Max",
			FetchedAt: usageTestNow.Add(-time.Minute),
			Windows:   []quota.Window{{Label: "daily", UsedPercent: 92, ResetsAt: usageTestNow.Add(time.Hour)}},
			Budgets:   []quota.Budget{{Label: "month", Used: 1, Limit: &limit}},
		},
	})
	first := usageBodyLines(f)
	second := usageBodyLines(f)
	if strings.Join(first, "\n") != strings.Join(second, "\n") {
		t.Error("two renders of the same frame differ")
	}
}
