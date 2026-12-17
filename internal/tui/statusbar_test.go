package tui

import (
	"fmt"
	"image/color"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// TestRenderStatusCachesOnIdenticalInput proves the memoized wrapper returns
// the exact same cached string object, rather than a freshly recomputed one,
// when statusState and width are unchanged between calls. Comparing the
// backing data pointer (not just content equality, which a fresh render
// would also satisfy since view() is deterministic) is what distinguishes an
// actual cache hit from a coincidentally-identical recomputation.
func TestRenderStatusCachesOnIdenticalInput(t *testing.T) {
	t.Parallel()
	m := &Model{status: statusState{model: "gpt", styles: testStyles(theme.AccentAmber)}}

	first := m.renderStatus(80)
	second := m.renderStatus(80)
	if unsafe.StringData(first) != unsafe.StringData(second) {
		t.Fatalf("renderStatus recomputed instead of returning the cached string\nfirst:  %q\nsecond: %q", first, second)
	}
	if !m.statusViewCacheSet {
		t.Fatal("statusViewCacheSet should be true after a render")
	}
}

func TestStatusBarRendersModelReasoningEffort(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	for _, tc := range []struct {
		name      string
		model     string
		reasoning string
		want      string
	}{
		{name: "reasoning effort", model: "gpt", reasoning: "medium", want: "gpt/medium"},
		{name: "no reasoning effort", model: "gpt", want: "gpt"},
		{name: "trimmed model", model: "  gpt  ", reasoning: "high", want: "gpt/high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := statusState{model: tc.model, reasoning: tc.reasoning, styles: styles}
			got := stripANSI(s.view(120))
			if !strings.Contains(got, tc.want) {
				t.Fatalf("status bar = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "model ") {
				t.Fatalf("status bar = %q, must not include model prefix", got)
			}
		})
	}
	t.Run("whitespace-only model omitted", func(t *testing.T) {
		s := statusState{model: " \t ", styles: styles}
		if got := stripANSI(s.view(120)); strings.Contains(got, "\t") {
			t.Fatalf("status bar = %q, whitespace-only model must be omitted", got)
		}
	})
}

func TestStatusBarContextCounts(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	cases := []struct {
		name   string
		used   int
		budget int
		want   string
	}{
		{name: "compact boundaries", used: 2425, budget: 1050000, want: "2.4k / 1.1m · 0%"},
		{name: "large counts and percentage", used: 92000, budget: 1000000, want: "92k / 1.0m · 9%"},
		{name: "small counts", used: 42, budget: 999, want: "42 / 999 · 4%"},
		{name: "zero used", budget: 1000, want: "0 / 1.0k · 0%"},
		{name: "unknown budget", used: 12, want: "12 / 0 · 0%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := statusState{promptUsed: tc.used, contextBudget: tc.budget, contextMeasured: true, styles: styles}
			got := stripANSI(s.view(120))
			if !strings.Contains(got, "ctx "+tc.want) {
				t.Fatalf("status bar = %q, want context %q", got, tc.want)
			}
		})
	}
	if got := stripANSI((statusState{styles: styles}).view(120)); !strings.Contains(got, "ctx --") {
		t.Fatalf("status bar = %q, want ctx -- placeholder when no usage was measured", got)
	}
}

// TestStatusBarContextPlaceholderHonest proves a configured budget without
// reported usage renders as a placeholder rather than a measured zero.
func TestStatusBarContextPlaceholderHonest(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{model: "gpt", contextBudget: 1000, styles: styles}
	got := stripANSI(s.view(120))
	if !strings.Contains(got, "ctx --") {
		t.Fatalf("status bar = %q, want ctx -- placeholder", got)
	}
	if strings.Contains(got, "0 / 1.0k") {
		t.Fatalf("status bar = %q, must not claim measured zero usage", got)
	}
}

// TestStatusBarContextRendersBetweenModeAndSandbox pins the footer order.
func TestStatusBarContextRendersBetweenModeAndSandbox(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{model: "gpt", contextMeasured: true, promptUsed: 100, contextBudget: 1000, execMode: "plan", sandboxStatus: "active", styles: styles}
	got := stripANSI(s.view(0))
	modelAt := strings.Index(got, "gpt")
	modeAt := strings.Index(got, "plan")
	ctxAt := strings.Index(got, "ctx ")
	sandboxAt := strings.Index(got, "sbx")
	if modelAt < 0 || modeAt < 0 || ctxAt < 0 || sandboxAt < 0 {
		t.Fatalf("status bar = %q, want model, mode, ctx and sandbox segments", got)
	}
	if modelAt >= modeAt || modeAt >= ctxAt || ctxAt >= sandboxAt {
		t.Fatalf("status bar = %q, want model before mode before ctx before sandbox", got)
	}
}

// TestStatusBarNarrowWidthKeepsModeOverContext proves the mode badge outlives
// the context segment even though context renders to its right.
func TestStatusBarNarrowWidthKeepsModeOverContext(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{model: "gpt", contextMeasured: true, promptUsed: 100, contextBudget: 1000, execMode: "plan", styles: styles}
	full := lipgloss.Width(s.view(0))
	sawModeWithoutCtx := false
	for w := full; w > 5; w-- {
		out := stripANSI(s.view(w))
		hasCtx := strings.Contains(out, "ctx")
		hasMode := strings.Contains(out, "plan")
		if hasCtx && !hasMode {
			t.Fatalf("width %d kept ctx but dropped mode: %q", w, out)
		}
		if hasMode && !hasCtx {
			sawModeWithoutCtx = true
		}
	}
	if !sawModeWithoutCtx {
		t.Error("mode never survived after ctx was dropped")
	}
}

// TestStatusBarNarrowWidthDropsContextBeforeDevLog keeps the previous drop
// order between context and the dev-log badge: context is shed first.
func TestStatusBarNarrowWidthDropsContextBeforeDevLog(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{model: "gpt", contextMeasured: true, promptUsed: 100, contextBudget: 1000, devLogUnseen: 1, styles: styles}
	full := lipgloss.Width(s.view(0))
	sawDevLogWithoutCtx := false
	for w := full; w > 5; w-- {
		out := stripANSI(s.view(w))
		hasCtx := strings.Contains(out, "ctx")
		hasDevLog := strings.Contains(out, "⚠")
		if hasCtx && !hasDevLog {
			t.Fatalf("width %d kept ctx but dropped dev-log badge: %q", w, out)
		}
		if hasDevLog && !hasCtx {
			sawDevLogWithoutCtx = true
		}
	}
	if !sawDevLogWithoutCtx {
		t.Error("dev-log badge never survived after ctx was dropped")
	}
}

// TestStatusContextPlaceholderUntilMeasured walks the model lifecycle: a fresh
// conversation with a configured budget shows the placeholder, and the first
// context budget event switches the footer to measured usage.
func TestStatusContextPlaceholderUntilMeasured(t *testing.T) {
	t.Parallel()
	m := newModel(Config{
		Model:         "gpt-test",
		ModelContexts: map[string]int{"gpt-test": 4096},
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 24})
	m = updateModel(t, m, tickMsg{})
	if m.sidebar.contextBudget != 4096 {
		t.Fatalf("sidebar.contextBudget = %d, want configured 4096", m.sidebar.contextBudget)
	}
	if got := stripANSI(m.renderStatus(120)); !strings.Contains(got, "ctx --") {
		t.Fatalf("status = %q, want ctx -- before usage is measured", got)
	}

	m = updateModel(t, m, runtimeEventMsg{Event: output.NewContextTokenBudgetEvent("conversation", 1, 100, 100, 4096, 2, 70, 32, 164, "ok", false)})
	if got := stripANSI(m.renderStatus(120)); !strings.Contains(got, "ctx 100 / 4.1k · 2%") {
		t.Fatalf("status = %q, want measured context usage", got)
	}
}

// TestStatusContextMeasuredResetOnClearAndModelSwitch proves the footer goes
// back to the placeholder once the measured conversation is gone.
func TestStatusContextMeasuredResetOnClearAndModelSwitch(t *testing.T) {
	t.Parallel()
	m := newModel(Config{
		Model:         "gpt-test",
		ModelContexts: map[string]int{"gpt-test": 4096, "other": 8192},
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 24})
	measure := func() {
		m = updateModel(t, m, runtimeEventMsg{Event: output.NewContextTokenBudgetEvent("conversation", 1, 100, 100, 4096, 2, 70, 32, 164, "ok", false)})
		if got := stripANSI(m.renderStatus(120)); !strings.Contains(got, "ctx 100 / 4.1k · 2%") {
			t.Fatalf("status = %q, want measured context usage", got)
		}
	}

	measure()
	m.resetConversationUI()
	if got := stripANSI(m.renderStatus(120)); !strings.Contains(got, "ctx --") {
		t.Fatalf("status after clear = %q, want ctx -- placeholder", got)
	}

	measure()
	m.applyModelSelection("other", "")
	if got := stripANSI(m.renderStatus(120)); !strings.Contains(got, "ctx --") {
		t.Fatalf("status after model switch = %q, want ctx -- placeholder", got)
	}
}

func TestStatusBarContextColourThresholds(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	cases := []struct {
		name   string
		used   int
		budget int
		color  color.Color
	}{
		{name: "seventy stays accent", used: 70, budget: 100, color: styles.AccentColor},
		{name: "over seventy warns", used: 71, budget: 100, color: lipgloss.Color(theme.Warn)},
		{name: "ninety stays warning", used: 90, budget: 100, color: lipgloss.Color(theme.Warn)},
		{name: "over ninety errors", used: 91, budget: 100, color: lipgloss.Color(theme.Removed)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := statusState{promptUsed: tc.used, contextBudget: tc.budget, contextMeasured: true, styles: styles}
			got := s.view(120)
			want := lipgloss.NewStyle().Foreground(tc.color).Render(fmt.Sprintf("%s / %s · %d%%", formatCompactCount(tc.used), formatCompactCount(tc.budget), tc.used))
			if !strings.Contains(got, want) {
				t.Fatalf("status bar does not contain expected colored context %q: %q", want, got)
			}
		})
	}
}

// TestRenderStatusNeverServesStale walks every field of statusState,
// mutates it in turn, and asserts the memoized wrapper's output matches a
// fresh direct call to statusState.view. This is a differential check
// rather than a "must differ" check: some fields (e.g. streaming, mode,
// context) are not read by view() at all, so asserting the output changes
// for every field would be false. What must hold for every field, used or
// not, is that the memo never serves a render that doesn't match what a
// fresh call would produce.
func TestRenderStatusNeverServesStale(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	base := statusState{
		model:          "gpt",
		context:        "ctx 10/100",
		mode:           "running",
		execMode:       "build",
		styles:         styles,
		streaming:      false,
		approvalActive: false,
		promptUsed:     10,
		contextBudget:  100,
		oneshotPhase:   "plan",
		sandboxStatus:  "active",
	}

	typ := reflect.TypeOf(base)
	fieldsWalked := 0
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Name == "styles" {
			// styles is a shared pointer, not an independently variable input
			// here; changing it is exercised by the accent-change path
			// elsewhere. Mutating it to a different pointer is still safe to
			// skip: the cache key comparison would catch a stale pointer too.
			continue
		}
		fieldsWalked++

		t.Run(field.Name, func(t *testing.T) {
			m := &Model{status: base}
			m.renderStatus(80) // warm the cache with the base value

			mutated := mutateStatusField(t, base, field)
			m.status = mutated

			got := m.renderStatus(80)
			want := mutated.view(80)
			if got != want {
				t.Errorf("renderStatus served a stale render after mutating field %q\ngot:  %q\nwant: %q", field.Name, got, want)
			}
		})
	}

	// Positive control: this test is only meaningful if it actually walked
	// fields. If a future refactor makes statusState's fields inaccessible to
	// reflection (or the type changes shape), this catches the walk silently
	// covering zero fields.
	if fieldsWalked == 0 {
		t.Fatal("field walk covered zero fields; test is vacuous")
	}
}

// mutateStatusField returns a copy of base with the named field changed to a
// value distinct from base's, so the copy is guaranteed to produce a
// different cache key.
func mutateStatusField(t *testing.T, base statusState, field reflect.StructField) statusState {
	t.Helper()
	mutated := base
	raw := reflect.ValueOf(&mutated).Elem().FieldByName(field.Name)
	// FieldByName on an unexported field returns a read-only Value even from
	// within the declaring package; reflect.NewAt over its address bypasses
	// that so the walk can mutate every field generically.
	v := reflect.NewAt(raw.Type(), unsafe.Pointer(raw.UnsafeAddr())).Elem()
	switch v.Kind() {
	case reflect.String:
		v.SetString(v.String() + "-mutated")
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int:
		v.SetInt(v.Int() + 1)
	default:
		t.Fatalf("mutateStatusField: unhandled kind %s for field %q; extend this test", v.Kind(), field.Name)
	}
	return mutated
}

func TestStatusBarRendersPhaseSegment(t *testing.T) {
	t.Parallel()
	s := statusState{oneshotPhase: "plan", styles: testStyles(theme.AccentAmber)}
	result := s.view(80)
	if !strings.Contains(result, "phase") || !strings.Contains(result, "plan") {
		t.Errorf("status bar should contain 'phase' and 'plan', got: %s", result)
	}
}

func TestStatusBarOmitsPhaseWhenEmpty(t *testing.T) {
	t.Parallel()
	s := statusState{oneshotPhase: "", styles: testStyles(theme.AccentAmber)}
	result := s.view(80)
	if strings.Contains(result, "phase ·") {
		t.Errorf("status bar should not contain 'phase ·', got: %s", result)
	}
}

func TestRenderModeBadge(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		mode  string
		want  string
		empty bool
	}{
		{name: "plan", mode: "plan", want: "plan "},
		{name: "build", mode: "build", want: "build"},
		{name: "unset", mode: "", empty: true},
		{name: "unrecognized", mode: "bogus", empty: true},
	}
	styles := testStyles(theme.AccentAmber)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := renderModeBadge(styles, tc.mode)
			if tc.empty {
				if got != "" {
					t.Errorf("renderModeBadge(%q) = %q, want empty", tc.mode, got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("renderModeBadge(%q) = %q, want to contain %q", tc.mode, got, tc.want)
			}
		})
	}
}

func TestStatusBarRendersModeBadge(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{execMode: "plan", styles: styles}
	result := s.view(120)
	if !strings.Contains(result, "plan") {
		t.Errorf("status bar should contain mode badge 'plan', got: %s", result)
	}
}

func TestStatusBarOmitsModeBadgeWhenUnset(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{execMode: "", styles: styles}
	result := s.view(120)
	// When execMode is unset, renderModeBadge returns "" so no styled mode
	// label appears. "plan " (with trailing space) guards against the badge;
	// the bare word "plan" may legitimately appear in the oneshot phase segment.
	if strings.Contains(result, "plan ") || strings.Contains(result, "build") {
		t.Errorf("status bar should not contain mode badge when unset, got: %s", result)
	}
}

func TestStatusBarTruncatesSingleLongSegment(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	s := statusState{
		model:  "this_is_an_extremely_long_model_name_that_exceeds_the_available_width_by_a_lot",
		styles: styles,
	}
	result := stripANSI(s.view(40))
	for _, line := range strings.Split(result, "\n") {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("rendered status bar line width = %d, want <= 40; line = %q", w, line)
		}
	}
	if lines := strings.Split(result, "\n"); len(lines) > 1 {
		t.Errorf("rendered status bar wrapped into %d lines, want 1; content = %q", len(lines), result)
	}
}

// TestTruncateStatusSegmentsDoesNotMutateCallerSlice pins the copy in
// truncateStatusSegments: dropping a segment must not rewrite the slice its
// caller passed in.
func TestTruncateStatusSegmentsDoesNotMutateCallerSlice(t *testing.T) {
	t.Parallel()
	parts := []statusSegment{
		{text: "alpha", dropRank: dropModel},
		{text: "beta", dropRank: dropContext},
		{text: "gamma", dropRank: dropMode},
	}
	original := slices.Clone(parts)
	got := truncateStatusSegments(parts, 15, " | ")
	if want := "alpha | gamma"; got != want {
		t.Errorf("truncateStatusSegments = %q, want %q", got, want)
	}
	if !slices.Equal(parts, original) {
		t.Errorf("caller slice = %v, want unchanged %v", parts, original)
	}
}
