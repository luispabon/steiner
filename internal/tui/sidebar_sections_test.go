package tui

import (
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ms   int64
		want string
	}{
		{0, "—"},
		{-1, "—"},
		{500, "500ms"},
		{999, "999ms"},
		{1000, "1.0s"},
		{1200, "1.2s"},
		{5000, "5.0s"},
	}
	for _, tc := range cases {
		got := formatDuration(tc.ms)
		if got != tc.want {
			t.Errorf("formatDuration(%d) = %q, want %q", tc.ms, got, tc.want)
		}
	}
}

func TestFormatRuntimeElapsed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		active  bool
		seconds int64
		want    string
	}{
		{"inactive", false, 42, "—"},
		{"zero", true, 0, "00:00:00"},
		{"negative clamps", true, -5, "00:00:00"},
		{"seconds", true, 42, "00:00:42"},
		{"minute boundary", true, 60, "00:01:00"},
		{"minute 34", true, 94, "00:01:34"},
		{"hour boundary", true, 3600, "01:00:00"},
		{"hour minute second", true, 4054, "01:07:34"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatRuntimeElapsed(tc.active, tc.seconds); got != tc.want {
				t.Errorf("formatRuntimeElapsed(%t, %d) = %q, want %q", tc.active, tc.seconds, got, tc.want)
			}
		})
	}
}

func TestRuntimeRowTwoTone(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	keyStyle := styles.FgFaint.Background(lipgloss.Color(styles.Palette.SidebarBG))
	valStyle := styles.FgDim.Background(lipgloss.Color(styles.Palette.SidebarBG))

	cases := []struct {
		name     string
		sec      int64
		wantHHMM string
		wantSS   string
	}{
		{"minute 34", 94, "00:01", ":34"},
		{"hour rollover", 3600, "01:00", ":00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := sidebarState{styles: styles, runtimeActive: true, runtimeElapsedSec: tc.sec}
			want := keyStyle.Render("runtime   ") + valStyle.Render(tc.wantHHMM) + keyStyle.Render(tc.wantSS)
			if got := s.runtimeRow(32); got != want {
				t.Errorf("runtimeRow() = %q, want %q", got, want)
			}
			if w := lipgloss.Width(stripANSI(s.runtimeRow(32))); w > 32 {
				t.Errorf("runtimeRow() width = %d, want <= 32", w)
			}
		})
	}

	inactive := sidebarState{styles: styles}
	if got := inactive.runtimeRow(32); !strings.Contains(stripANSI(got), "—") {
		t.Errorf("inactive runtimeRow() = %q, want dash", got)
	}

	narrow := sidebarState{styles: styles, runtimeActive: true, runtimeElapsedSec: 4054}
	if w := lipgloss.Width(stripANSI(narrow.runtimeRow(8))); w > 15 {
		t.Errorf("narrow runtimeRow() width = %d, want <= 15", w)
	}
}

func TestStartedRow(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)

	s := sidebarState{styles: styles, startedLocal: "2026-11-04 09:30"}
	got := stripANSI(s.startedRow(32))
	if !strings.Contains(got, "started") || !strings.Contains(got, "2026-11-04 09:30") {
		t.Errorf("startedRow() = %q, want the started label and timestamp", got)
	}
	if w := lipgloss.Width(got); w > 32 {
		t.Errorf("startedRow() width = %d, want <= 32", w)
	}

	if got := stripANSI((sidebarState{styles: styles}).startedRow(32)); !strings.Contains(got, "n/a") {
		t.Errorf("startedRow() before the first prompt = %q, want n/a", got)
	}

	narrow := sidebarState{styles: styles, startedLocal: "2026-11-04 09:30"}
	if w := lipgloss.Width(stripANSI(narrow.startedRow(12))); w > 19 {
		t.Errorf("narrow startedRow() width = %d, want <= 19", w)
	}
}

func TestFormatTPS(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tps  float64
		want string
	}{
		{0, "—"},
		{-1, "—"},
		{42.1, "42.1 t/s"},
		{10.0, "10.0 t/s"},
	}
	for _, tc := range cases {
		got := formatTPS(tc.tps)
		if got != tc.want {
			t.Errorf("formatTPS(%f) = %q, want %q", tc.tps, got, tc.want)
		}
	}
}

func TestModelSectionProviderLabel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		provider     string
		providerName string
		model        string
		wantProvider string
		wantNoSlash  bool
	}{
		{
			name:         "uses providerName when set",
			provider:     "https://api.anthropic.com",
			providerName: "anthropic",
			model:        "claude-sonnet-5",
			wantProvider: "anthropic/",
		},
		{
			name:         "falls back to stripProviderURL when providerName empty",
			provider:     "https://api.openai.com",
			providerName: "",
			model:        "gpt-5",
			wantProvider: "api.openai.com/",
		},
		{
			name:         "shows model alone with no leading slash when both empty",
			provider:     "",
			providerName: "",
			model:        "gpt-5",
			wantNoSlash:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{
				provider:     tc.provider,
				providerName: tc.providerName,
				model:        tc.model,
				styles:       testStyles(theme.AccentAmber),
			}
			lines := s.modelSection(32)
			joined := strings.Join(lines, "\n")
			if !strings.Contains(joined, tc.model) {
				t.Errorf("modelSection() missing model %q in %q", tc.model, joined)
			}
			if tc.wantProvider != "" && !strings.Contains(joined, tc.wantProvider) {
				t.Errorf("modelSection() missing provider prefix %q in %q", tc.wantProvider, joined)
			}
			if tc.wantNoSlash && strings.Contains(joined, "/"+tc.model) {
				t.Errorf("modelSection() should not have a leading slash before model, got %q", joined)
			}
		})
	}
}

func TestModelSectionFittingKeepsModelIntact(t *testing.T) {
	t.Parallel()
	s := sidebarState{
		provider:     "https://a-very-long-provider-hostname.example.com",
		providerName: "",
		model:        "short-model",
		styles:       testStyles(theme.AccentAmber),
	}
	lines := s.modelSection(20)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, s.model) {
		t.Errorf("modelSection() must never truncate the model name, got %q", joined)
	}
}

func TestModelSectionReasoning(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		reasoning    string
		wantModel    string
		wantNoReason bool
	}{
		{name: "hidden when empty", wantModel: "gpt-5", wantNoReason: true},
		{name: "folds effort into model", reasoning: "medium", wantModel: "gpt-5/medium", wantNoReason: true},
		{name: "folds default into model", reasoning: "default", wantModel: "gpt-5/default", wantNoReason: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{model: "gpt-5", reasoning: tc.reasoning, styles: testStyles(theme.AccentAmber)}
			joined := strings.Join(s.modelSection(32), "\n")
			if !strings.Contains(joined, tc.wantModel) {
				t.Errorf("modelSection() missing model %q in %q", tc.wantModel, joined)
			}
			if tc.wantNoReason && strings.Contains(joined, "reasoning:") {
				t.Errorf("modelSection() should not contain reasoning label, got %q", joined)
			}
		})
	}
}

func TestModelSectionProfile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		profile string
		want    string
	}{
		{name: "shown", profile: "balanced", want: "profile: balanced"},
		{name: "omitted when empty", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{model: "gpt-5", profile: tc.profile, styles: testStyles(theme.AccentAmber)}
			joined := stripANSI(strings.Join(s.modelSection(32), "\n"))
			if tc.want == "" {
				if strings.Contains(joined, "profile:") {
					t.Errorf("modelSection() should omit empty profile, got %q", joined)
				}
				return
			}
			if !strings.Contains(joined, tc.want) {
				t.Errorf("modelSection() missing profile row %q in %q", tc.want, joined)
			}
		})
	}
}

func TestStatusSection(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	cases := []struct {
		name               string
		sandboxStatus      string
		orchestrationLevel string
		activeSkill        string
		mcpTotal           int
		mcpConnected       int
		wantRows           []string
		wantNil            bool
	}{
		{name: "all absent", wantNil: true},
		{name: "sandbox only", sandboxStatus: "active", wantRows: []string{"SANDBOX"}},
		{name: "orchestration only", orchestrationLevel: "standard", wantRows: []string{"ORCHESTRATION"}},
		{name: "skill only", activeSkill: "review", wantRows: []string{"SKILL"}},
		{name: "mcp only", mcpTotal: 1, mcpConnected: 1, wantRows: []string{"MCP"}},
		{
			name:               "all present",
			sandboxStatus:      "active",
			orchestrationLevel: "low",
			activeSkill:        "review",
			mcpTotal:           1,
			mcpConnected:       1,
			wantRows:           []string{"SANDBOX", "ORCHESTRATION", "SKILL", "MCP"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{
				sandboxStatus:      tc.sandboxStatus,
				orchestrationLevel: tc.orchestrationLevel,
				activeSkill:        tc.activeSkill,
				mcpTotal:           tc.mcpTotal,
				mcpConnected:       tc.mcpConnected,
				styles:             styles,
			}
			got := s.statusSection(32)
			if tc.wantNil {
				if got != nil {
					t.Errorf("statusSection() = %v, want nil", got)
				}
				return
			}
			joined := strings.Join(got, "\n")
			for _, row := range tc.wantRows {
				if !strings.Contains(joined, row) {
					t.Errorf("statusSection() missing row %q in %q", row, joined)
				}
			}
		})
	}
}

func TestStatusSectionAccentKeys(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := sidebarState{
		sandboxStatus: "active",
		activeSkill:   "review",
		mcpTotal:      1,
		mcpConnected:  1,
		styles:        styles,
	}
	got := s.statusSection(32)
	if len(got) != 4 {
		t.Fatalf("statusSection() len = %d, want 4 (blank + 3 rows)", len(got))
	}
	bg := lipgloss.Color(styles.Palette.SidebarBG)
	wantSandboxKey := styles.CardLabel.Background(bg).Render("SANDBOX       ")
	wantSkillKey := styles.CardLabel.Background(bg).Render("SKILL         ")
	wantMCPKey := styles.CardLabel.Background(bg).Render("MCP           ")
	rows := []struct {
		name string
		line string
		want string
	}{
		{"SANDBOX", got[1], wantSandboxKey},
		{"SKILL", got[2], wantSkillKey},
		{"MCP", got[3], wantMCPKey},
	}
	for _, tc := range rows {
		if !strings.HasPrefix(tc.line, tc.want) {
			t.Errorf("%s row = %q, want key prefix %q", tc.name, tc.line, tc.want)
		}
	}
}

func TestStatusSectionOrchestrationRow(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)

	t.Run("appears directly after SANDBOX and shares its key column", func(t *testing.T) {
		t.Parallel()
		s := sidebarState{
			sandboxStatus:      "active",
			orchestrationLevel: "low",
			activeSkill:        "review",
			styles:             styles,
		}
		got := s.statusSection(40)
		if len(got) != 4 {
			t.Fatalf("statusSection() len = %d, want 4 (blank + SANDBOX + ORCHESTRATION + SKILL)", len(got))
		}
		sandboxLine := stripANSI(got[1])
		orchLine := stripANSI(got[2])
		skillLine := stripANSI(got[3])
		if !strings.HasPrefix(sandboxLine, "SANDBOX") {
			t.Errorf("row[1] = %q, want SANDBOX first", sandboxLine)
		}
		if !strings.HasPrefix(orchLine, "ORCHESTRATION") {
			t.Errorf("row[2] = %q, want ORCHESTRATION directly after SANDBOX", orchLine)
		}
		if !strings.HasPrefix(skillLine, "SKILL") {
			t.Errorf("row[3] = %q, want SKILL after ORCHESTRATION", skillLine)
		}
		const keyW = 14
		if len(sandboxLine) < keyW || len(orchLine) < keyW || len(skillLine) < keyW {
			t.Fatalf("rows shorter than key width %d: %q %q %q", keyW, sandboxLine, orchLine, skillLine)
		}
		// All three values should start at the same display column.
		for _, tc := range []struct{ name, line, wantValue string }{
			{"SANDBOX", sandboxLine, "active"},
			{"ORCHESTRATION", orchLine, "low"},
			{"SKILL", skillLine, "review"},
		} {
			if !strings.HasPrefix(tc.line[keyW:], tc.wantValue) {
				t.Errorf("%s value column: line=%q, want %q starting at col %d", tc.name, tc.line, tc.wantValue, keyW)
			}
		}
	})

	t.Run("absent when level is empty", func(t *testing.T) {
		t.Parallel()
		s := sidebarState{
			sandboxStatus: "active",
			styles:        styles,
		}
		got := s.statusSection(40)
		joined := strings.Join(got, "\n")
		if strings.Contains(joined, "ORCHESTRATION") {
			t.Errorf("statusSection() = %q, want no ORCHESTRATION row when level is empty", joined)
		}
	})
}

func TestOrchestrationLevelStyle(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	tests := []struct {
		name  string
		level string
		want  lipgloss.Style
	}{
		{"standard is green", "standard", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Added))},
		{"low is amber", "low", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Warn))},
		{"unknown is dim", "weird", styles.FgDim},
		{"empty is dim", "", styles.FgDim},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := orchestrationLevelStyle(tt.level, styles)
			const probe = "x"
			if got.Render(probe) != tt.want.Render(probe) {
				t.Errorf("orchestrationLevelStyle(%q).Render(%q) = %q, want %q", tt.level, probe, got.Render(probe), tt.want.Render(probe))
			}
		})
	}
}

func TestStatusSectionSandboxStatusBoundedToWidth(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	const width = 32
	s := sidebarState{
		sandboxStatus: strings.Repeat("x", 40),
		styles:        styles,
	}
	got := s.statusSection(width)
	for _, line := range got {
		if w := lipgloss.Width(line); w > width {
			t.Errorf("statusSection() row width = %d, want <= %d, row = %q", w, width, line)
		}
	}
}

func TestSeparatorLineMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mode    string
		want    string
		hasMode bool
	}{
		{name: "plan", mode: "plan", want: " plan ", hasMode: true},
		{name: "build", mode: "build", want: " build ", hasMode: true},
		{name: "unset", mode: "", hasMode: false},
	}
	styles := testStyles(theme.AccentAmber)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{execMode: tc.mode, styles: styles}
			line := s.separatorLine(32)
			if tc.hasMode {
				if !strings.Contains(line, tc.want) {
					t.Errorf("separatorLine() missing %q in %q", tc.want, line)
				}
				if !strings.Contains(line, "─") {
					t.Errorf("separatorLine() missing dashes in %q", line)
				}
			} else {
				if strings.Contains(line, " plan ") || strings.Contains(line, " build ") {
					t.Errorf("separatorLine() should not contain mode label when mode unset, got %q", line)
				}
				if !strings.Contains(line, "─") {
					t.Errorf("separatorLine() should contain dashes, got %q", line)
				}
			}
		})
	}
}

func TestPerformanceSection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                  string
		perfDurationMs        int64
		perfTTFTMs            int64
		perfOutputTPS         float64
		sessionCacheHitRate   float64
		sessionCacheHitRateOK bool
		wantDuration          string
		wantTTFT              string
		wantTPS               string
		wantCacheHitValue     string
	}{
		{"all zeros", 0, 0, 0.0, 0.95, true, "—", "—", "—", "95.0%"},
		{"with duration", 1200, 0, 0.0, 0.95, true, "1.2s", "—", "—", "95.0%"},
		{"with ttft", 0, 340, 0.0, 0.95, true, "—", "340ms", "—", "95.0%"},
		{"with tps", 0, 0, 42.1, 0.95, true, "—", "—", "42.1 t/s", "95.0%"},
		{"all values", 1200, 340, 42.1, 0.95, true, "1.2s", "340ms", "42.1 t/s", "95.0%"},
		{"cache hit undefined", 0, 0, 0.0, 0.0, false, "—", "—", "—", "—"},
		{"cache hit zero percent", 0, 0, 0.0, 0.0, true, "—", "—", "—", "0.0%"},
		{"cache hit partial", 0, 0, 0.0, 0.782, true, "—", "—", "—", "78.2%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{
				perfDurationMs:        tc.perfDurationMs,
				perfTTFTMs:            tc.perfTTFTMs,
				perfOutputTPS:         tc.perfOutputTPS,
				sessionCacheHitRate:   tc.sessionCacheHitRate,
				sessionCacheHitRateOK: tc.sessionCacheHitRateOK,
				styles:                testStyles(theme.AccentAmber),
			}
			if got, want := len(s.performanceSection(32)), 9; got != want {
				t.Errorf("len(performanceSection()) = %d, want %d lines (blank line plus label plus seven value rows)", got, want)
			}
			got := s.performanceSection(32)
			if len(got) == 0 {
				t.Errorf("performanceSection() = empty, always want non-empty")
			}
			joined := strings.Join(got, "\n")
			if !strings.Contains(joined, "PERFORMANCE") {
				t.Errorf("performanceSection() missing label %q in %q", "PERFORMANCE", joined)
			}
			if !strings.Contains(joined, tc.wantDuration) {
				t.Errorf("performanceSection() missing duration value %q in %q", tc.wantDuration, joined)
			}
			if !strings.Contains(joined, tc.wantTTFT) {
				t.Errorf("performanceSection() missing ttft value %q in %q", tc.wantTTFT, joined)
			}
			if !strings.Contains(joined, tc.wantTPS) {
				t.Errorf("performanceSection() missing tps value %q in %q", tc.wantTPS, joined)
			}
			if !strings.Contains(joined, tc.wantCacheHitValue) {
				t.Errorf("performanceSection() missing cache hit value %q in %q", tc.wantCacheHitValue, joined)
			}
			if !strings.Contains(joined, "cache hit") {
				t.Errorf("performanceSection() missing cache hit label in %q", joined)
			}
		})
	}
}

// modeDividerIndex returns the index of the execution-mode divider row in
// lines, or -1 when absent.
func modeDividerIndex(lines []string) int {
	for i, line := range lines {
		if strings.Contains(stripANSI(line), " build ") {
			return i
		}
	}
	return -1
}

func TestSidebarOneshotPhaseBelowModeDivider(t *testing.T) {
	t.Parallel()
	cases := []struct {
		phase string
		want  string
		pad   int
	}{
		{"plan", "ONESHOT  ▸  PLAN", 8},
		{"implement", "ONESHOT  ▸  IMPLEMENT", 5},
		{"review", "ONESHOT  ▸  REVIEW", 7},
	}
	for _, tc := range cases {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{oneshotPhase: tc.phase, execMode: "build", styles: testStyles(theme.AccentAmber)}
			lines := s.staticLines(32)
			dividx := modeDividerIndex(lines)
			if dividx < 0 {
				t.Fatalf("staticLines missing build divider in %q", strings.Join(lines, "\n"))
			}
			if got := stripANSI(lines[dividx+1]); got != "" {
				t.Errorf("line after divider = %q, want one blank row", got)
			}
			if got, want := stripANSI(lines[dividx+2]), strings.Repeat(" ", tc.pad)+tc.want; got != want {
				t.Errorf("centered phase row = %q, want %q", got, want)
			}
			if got := stripANSI(lines[dividx+3]); got != "" {
				t.Errorf("line after phase = %q, want the model section's blank row", got)
			}
			if got := stripANSI(lines[dividx+4]); got != "MODEL" {
				t.Errorf("line after model blank = %q, want MODEL", got)
			}
			rows := 0
			for _, line := range lines {
				if strings.Contains(stripANSI(line), "ONESHOT") {
					rows++
				}
			}
			if rows != 1 {
				t.Errorf("ONESHOT rows = %d, want exactly one in %q", rows, strings.Join(lines, "\n"))
			}
		})
	}
}

func TestSidebarOneshotPhaseStyling(t *testing.T) {
	t.Parallel()
	useTrueColor(t)
	for _, accent := range []string{theme.AccentPresets["blue"], theme.AccentPresets["magenta"]} {
		t.Run(accent, func(t *testing.T) {
			styles := testStyles(accent)
			if accent == theme.Fg {
				t.Fatalf("test accent %q must differ from the phase white %q", accent, theme.Fg)
			}
			s := sidebarState{oneshotPhase: "implement", styles: styles}
			bg := lipgloss.Color(styles.Palette.SidebarBG)
			want := lipgloss.NewStyle().Background(bg).Render("     ") +
				styles.CardLabel.Background(bg).Render("ONESHOT") +
				styles.Accent.Background(bg).Render("  ▸  ") +
				lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Bold(true).Background(bg).Render("IMPLEMENT")
			if got := s.oneshotPhaseLine(32); got != want {
				t.Errorf("oneshotPhaseLine(32) = %q, want %q", got, want)
			}
		})
	}
}

func TestSidebarOneshotPhaseCentering(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		phase string
		left  int
	}{
		{"even remaining width", "plan", 8},
		{"odd remaining width", "implement", 5},
		{"full width truncation", "a-phase-name-longer-than-the-sidebar", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{oneshotPhase: tc.phase, styles: testStyles(theme.AccentPresets["blue"])}
			line := s.oneshotPhaseLine(32)
			text := stripANSI(line)
			left := len(text) - len(strings.TrimLeft(text, " "))
			if left != tc.left {
				t.Errorf("left padding = %d, want %d in %q", left, tc.left, text)
			}
			content := lipgloss.Width(strings.TrimLeft(text, " "))
			if right := 32 - left - content; right < left || right-left > 1 {
				t.Errorf("pads left %d right %d are not centered for %q", left, right, text)
			}
			if got := lipgloss.Width(line); got > 32 {
				t.Errorf("oneshotPhaseLine(%q) width = %d, want <= 32", tc.phase, got)
			}
		})
	}
}

func TestSidebarOneshotPhaseLineDoesNotWrap(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"implement", "a-phase-name-longer-than-the-sidebar"} {
		s := sidebarState{oneshotPhase: phase, styles: testStyles(theme.AccentAmber)}
		line := s.oneshotPhaseLine(32)
		if strings.Contains(line, "\n") {
			t.Errorf("oneshotPhaseLine(%q) wraps: %q", phase, line)
		}
		if got := lipgloss.Width(line); got > 32 {
			t.Errorf("oneshotPhaseLine(%q) width = %d, want <= 32", phase, got)
		}
	}
}

func TestSidebarOmitsOneshotPhaseWhenEmpty(t *testing.T) {
	t.Parallel()
	s := sidebarState{oneshotPhase: "", execMode: "build", styles: testStyles(theme.AccentAmber)}
	lines := s.staticLines(32)
	joined := strings.Join(lines, "\n")
	if strings.Contains(stripANSI(joined), "ONESHOT") {
		t.Errorf("staticLines should not contain 'ONESHOT', got %q", joined)
	}
	dividx := modeDividerIndex(lines)
	if dividx < 0 {
		t.Fatalf("staticLines missing build divider in %q", joined)
	}
	if got := stripANSI(lines[dividx+1]); got != "" {
		t.Errorf("line after divider = %q, want the model section's blank row", got)
	}
	if got := stripANSI(lines[dividx+2]); got != "MODEL" {
		t.Errorf("line after model blank = %q, want MODEL", got)
	}
}

func TestSidebarRosterHitTestingIncludesOneshotPhaseRow(t *testing.T) {
	t.Parallel()
	w := sidebarWidth - 2*sidebarPadH
	m := newModel(Config{}, nil)
	m.sidebar = sidebarState{
		execMode: "build",
		styles:   testStyles(theme.AccentAmber),
		subAgents: []rosterEntry{
			{agentID: "child-a", agentType: "code", status: rosterRunning, admitted: true},
		},
	}
	warm := m.cachedRosterLayout()
	if len(warm.targets) == 0 {
		t.Fatal("no roster targets")
	}

	m.sidebar.oneshotPhase = "implement"
	withPhase := m.cachedRosterLayout()
	if withPhase.prefix != warm.prefix+2 {
		t.Fatalf("cached roster prefix with phase = %d, want %d", withPhase.prefix, warm.prefix+2)
	}
	if fresh := m.sidebar.rosterLayout(); withPhase.prefix != fresh.prefix || !slices.Equal(withPhase.targets, fresh.targets) {
		t.Errorf("cached layout %+v != fresh %+v", withPhase, fresh)
	}
	clickable := 0
	for i, want := range withPhase.targets {
		if got := withPhase.targetAt(70, withPhase.prefix+i); got != want {
			t.Errorf("roster row %d: target %q, want %q", i, got, want)
		}
		if want != "" {
			clickable++
		}
	}
	if clickable == 0 {
		t.Error("no clickable roster rows")
	}
	if got := withPhase.targetAt(70, withPhase.prefix-1); got != "" {
		t.Errorf("row above the roster = %q, want none", got)
	}
	prefixLines := m.sidebar.staticPrefixLines(w)
	dividx := modeDividerIndex(prefixLines)
	if dividx < 0 || stripANSI(prefixLines[dividx+1]) != "" {
		t.Errorf("missing blank row directly below the divider in %q", strings.Join(prefixLines, "\n"))
	}
	if dividx < 0 || strings.TrimSpace(stripANSI(prefixLines[dividx+2])) != "ONESHOT  ▸  IMPLEMENT" {
		t.Errorf("phase row missing below the divider's blank row in %q", strings.Join(prefixLines, "\n"))
	}
	if dividx < 0 || stripANSI(prefixLines[dividx+3]) != "" || stripANSI(prefixLines[dividx+4]) != "MODEL" {
		t.Errorf("phase row not followed by one blank row and MODEL in %q", strings.Join(prefixLines, "\n"))
	}

	m.sidebar.oneshotPhase = ""
	restored := m.cachedRosterLayout()
	if restored.prefix != warm.prefix || !slices.Equal(restored.targets, warm.targets) {
		t.Errorf("cached layout after clearing phase = %+v, want %+v", restored, warm)
	}
}

func TestPerformanceSectionUsesLatestRequestLabel(t *testing.T) {
	t.Parallel()
	s := sidebarState{
		lastRequestCacheRate:   0.782,
		lastRequestCacheRateOK: true,
		styles:                 testStyles(theme.AccentAmber),
	}
	got := stripANSI(strings.Join(s.performanceSection(32), "\\n"))
	if !strings.Contains(got, "78.2% · latest req") {
		t.Errorf("performanceSection(32) missing normal latest-request label in %q", got)
	}
}

func TestPerformanceSectionLabelsCompactionLatestRequest(t *testing.T) {
	t.Parallel()
	s := sidebarState{
		lastRequestCacheRate:   0.782,
		lastRequestCacheRateOK: true,
		lastRequestCompaction:  true,
		styles:                 testStyles(theme.AccentAmber),
	}
	got := stripANSI(strings.Join(s.performanceSection(32), "\\n"))
	if !strings.Contains(got, "78.2% · compaction req") {
		t.Errorf("performanceSection(32) missing compaction label in %q", got)
	}
	if strings.Contains(got, "latest req") {
		t.Errorf("performanceSection(32) still shows the normal latest-request label in %q", got)
	}
}

func TestFormatCacheHitRate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		rate float64
		ok   bool
		want string
	}{
		{0.0, false, "—"},
		{0.0, true, "0.0%"},
		{0.782, true, "78.2%"},
		{1.0, true, "100.0%"},
		{0.123, true, "12.3%"},
	}
	for _, tc := range cases {
		got := formatCacheHitRate(tc.rate, tc.ok)
		if got != tc.want {
			t.Errorf("formatCacheHitRate(%f, %v) = %q, want %q", tc.rate, tc.ok, got, tc.want)
		}
	}
}

func TestFormatCacheHitWithScopeWidth(t *testing.T) {
	t.Parallel()
	cases := []struct {
		width int
		long  string
		short string
		want  string
	}{
		{15, "request", "req", "78.2% · request"},
		{11, "request", "req", "78.2% · req"},
		{5, "request", "req", "78.2%"},
		{12, "session", "sess", "78.2% · sess"},
	}
	for _, tc := range cases {
		if got := formatCacheHitWithScope(0.782, true, tc.long, tc.short, tc.width); got != tc.want {
			t.Errorf("formatCacheHitWithScope width %d = %q, want %q", tc.width, got, tc.want)
		}
	}
}

func TestContextGaugeLine(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	cases := []struct {
		name          string
		promptUsed    int
		contextBudget int
		wantContains  []string
		wantBarPrefix string
	}{
		{
			name:          "shows bar, percentage, and compact counts",
			promptUsed:    92_000,
			contextBudget: 1_000_000,
			wantContains:  []string{"9%", "92k", "1.0m"},
			wantBarPrefix: "▉",
		},
		{
			name:          "falls back to n/a when no budget set",
			promptUsed:    0,
			contextBudget: 0,
			wantContains:  []string{"n/a"},
		},
		{
			name:          "zero usage renders no glyphs",
			promptUsed:    0,
			contextBudget: 1_000_000,
			wantBarPrefix: "",
		},
		{
			name:          "tiny usage still renders a visible glyph",
			promptUsed:    1,
			contextBudget: 1_000_000,
			wantBarPrefix: "▏",
		},
		{
			name:          "partial eighth beyond a full cell",
			promptUsed:    125_000,
			contextBudget: 1_000_000,
			wantBarPrefix: "█▎",
		},
		{
			name:          "half full",
			promptUsed:    500_000,
			contextBudget: 1_000_000,
			wantBarPrefix: "█████",
		},
		{
			name:          "exactly full",
			promptUsed:    1_000_000,
			contextBudget: 1_000_000,
			wantBarPrefix: "██████████",
		},
		{
			name:          "over budget clamps to full",
			promptUsed:    2_000_000,
			contextBudget: 1_000_000,
			wantBarPrefix: "██████████",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sidebarState{promptUsed: tc.promptUsed, contextBudget: tc.contextBudget, styles: styles}
			got := s.contextGaugeLine(32)
			if w := lipgloss.Width(got); w != 32 {
				t.Errorf("contextGaugeLine() width = %d, want 32, got %q", w, stripANSI(got))
			}
			plain := stripANSI(got)
			for _, want := range tc.wantContains {
				if !strings.Contains(plain, want) {
					t.Errorf("contextGaugeLine() = %q, want to contain %q", plain, want)
				}
			}
			if !strings.HasPrefix(plain, tc.wantBarPrefix) {
				t.Errorf("contextGaugeLine() = %q, want bar prefix %q", plain, tc.wantBarPrefix)
			}
			if tc.wantBarPrefix == "" && tc.promptUsed == 0 && tc.contextBudget > 0 {
				for _, glyph := range eighthBlocks {
					if strings.ContainsRune(plain, glyph) {
						t.Errorf("contextGaugeLine() = %q, want no bar glyphs at zero usage", plain)
					}
				}
			}
		})
	}
}

func TestContextSectionCompactDotOnlyWhenActive(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)

	idle := sidebarState{styles: styles}
	if joined := strings.Join(idle.contextSection(32), "\n"); strings.Contains(joined, "compacting") {
		t.Errorf("contextSection() should not show compacting dot when idle, got %q", joined)
	}

	active := sidebarState{styles: styles, compaction: compactionState{active: true}}
	if joined := strings.Join(active.contextSection(32), "\n"); !strings.Contains(joined, "compacting…") {
		t.Errorf("contextSection() should show compacting dot when active, got %q", joined)
	}
}

func TestStaticLinesLineCount(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := sidebarState{
		model:                 "gpt-5",
		reasoning:             "medium",
		providerName:          "openai",
		promptUsed:            92_000,
		contextBudget:         1_000_000,
		sandboxStatus:         "active",
		activeSkill:           "review",
		mcpTotal:              1,
		mcpConnected:          1,
		perfDurationMs:        1200,
		perfTTFTMs:            340,
		perfOutputTPS:         42.1,
		sessionCacheHitRate:   0.95,
		sessionCacheHitRateOK: true,
		branch:                "main",
		ahead:                 7,
		workingDir:            "/home/user/project",
		styles:                styles,
	}
	const want = 31
	if got := len(s.staticLines(32)); got != want {
		t.Errorf("len(staticLines(32)) = %d, want %d", got, want)
	}
}
