package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/usagestats"
)

// tokenStatsSampleTable returns the over-wide session table from the overlay
// width report: a long provider and model with every column populated. Its
// natural width is 97: 71 cells, 18 padding and 8 separators.
func tokenStatsSampleTable() tokenStatsTable {
	return tokenStatsTable{
		columns: windowTableColumns,
		rows: []tokenStatsRow{{
			cells: []string{
				"opencode-go", "deepseek-v4.1-flash",
				"12.1k", "65.7k", "23.2k", "124", "0.1%", "65.7%", "<$0.01",
			},
		}},
	}
}

// tokenStatsHeaderLine returns the markdown header line of a report.
func tokenStatsHeaderLine(t *testing.T, report string) string {
	t.Helper()
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, "| Provider |") {
			return line
		}
	}
	t.Fatalf("report has no window table header: %q", report)
	return ""
}

func TestTokenStatsModelColumnShrinks(t *testing.T) {
	t.Parallel()
	all := "| Provider | Model | Reqs | Total | Input | Output | Reasoning | Cache | Cost |"
	oneCell := "| Provider | … | Reqs | Total | Input | Output | Reasoning | Cache | Cost |"

	tests := []struct {
		name      string
		width     int
		want      string
		wantModel int
		wantCell  string
	}{
		{name: "room for every column", width: 140, want: all},
		{name: "exactly the natural width", width: 105, want: all},
		{name: "model shortened by one", width: 104, want: all, wantModel: 18, wantCell: "deepseek-v4.1-fla…"},
		{name: "model shortened by two", width: 103, want: all, wantModel: 17, wantCell: "deepseek-v4.1-fl…"},
		{name: "model shortened to four cells", width: 90, want: "| Provider | Mod… | Reqs | Total | Input | Output | Reasoning | Cache | Cost |", wantModel: 4, wantCell: "dee…"},
		{name: "model shortened to one cell", width: 80, want: oneCell, wantModel: 1, wantCell: "…"},
		{name: "fixed columns alone overflow", width: 60, want: oneCell, wantModel: 1, wantCell: "…"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			table := tokenStatsSampleTable()
			limit := tokenStatsTableLimit(tt.width)
			plan := planTokenStatsTables([]tokenStatsTable{table}, limit)

			var sb strings.Builder
			writeTokenStatsTable(&sb, table, plan)
			if got := tokenStatsHeaderLine(t, sb.String()); got != tt.want {
				t.Fatalf("width %d header = %q, want %q", tt.width, got, tt.want)
			}
			if plan.modelWidth != tt.wantModel {
				t.Fatalf("width %d modelWidth = %d, want %d", tt.width, plan.modelWidth, tt.wantModel)
			}
			if tt.wantModel == 0 {
				if !strings.Contains(sb.String(), "| opencode-go | deepseek-v4.1-flash |") {
					t.Fatalf("width %d table = %q, want the model name whole", tt.width, sb.String())
				}
				if !strings.Contains(sb.String(), "| <$0.01 |") || !strings.Contains(sb.String(), "| 65.7k |") {
					t.Fatalf("width %d table = %q, want Cost and Total intact", tt.width, sb.String())
				}
				return
			}
			if !strings.Contains(sb.String(), "| opencode-go | "+tt.wantCell+" |") {
				t.Fatalf("width %d table = %q, want the model cell %q", tt.width, sb.String(), tt.wantCell)
			}
			// Shortening Model to the room the other columns leave fits the
			// table exactly; when those columns alone overflow, the plan cannot.
			if width, fixedWidth := tokenStatsTableFit(table, plan); fixedWidth < limit && width > limit {
				t.Fatalf("width %d table width = %d, want at most the limit %d", tt.width, width, limit)
			}
		})
	}
}

// recordTokenStatsWideFixture records one priced request from a long-named
// model, the widest row the tables have to fit.
func recordTokenStatsWideFixture(t *testing.T, rec *usagestats.Recorder, now time.Time) {
	t.Helper()
	cost := 0.005
	rec.Record(usagestats.Observation{
		ProviderAlias: "opencode-go", ProviderType: "openai", BackendModelID: "deepseek-v4.1-flash",
		PromptTokens: 23200, CompletionTokens: 124, ReasoningTokens: 35,
		CacheReadTokens: 12100, CacheCreateTokens: 300, ReportedCostUSD: &cost,
		At: now.Add(-time.Hour),
	})
}

// tokenStatsReportLines renders a report through the same glamour path the
// overlay uses and returns its lines and the report width.
func tokenStatsReportLines(t *testing.T, report string, width int) ([]string, int) {
	t.Helper()
	styles := newModel(Config{}, nil)
	rendered, err := renderMarkdownBlock(markdownBlockParams{
		block:       report,
		width:       width,
		styles:      styles.styles,
		styleSheet:  styles.content.glamourStyleSheet,
		renderer:    nil,
		renderWidth: nil,
	})
	if err != nil {
		t.Fatalf("render report: %v", err)
	}
	return strings.Split(rendered, "\n"), width
}

func TestTokenStatsTablesFitEveryReportWidth(t *testing.T) {
	tests := []struct {
		name      string
		width     int
		wantModel string
		wantRow   bool
	}{
		{name: "140 columns", width: 140, wantModel: "deepseek-v4.1-flash", wantRow: true},
		{name: "120 columns", width: 120, wantModel: "deepseek-v4.1-flash", wantRow: true},
		{name: "110 columns", width: 110, wantModel: "deepseek-v4.1-flash", wantRow: true},
		{name: "100 columns", width: 100, wantModel: "deepseek-v4.1-…", wantRow: true},
		{name: "90 columns", width: 90, wantModel: "deep…", wantRow: true},
		// Below these widths the fixed columns alone overflow, so the row is
		// wrapped and only the markdown report keeps the row shape.
		{name: "80 columns", width: 80, wantModel: "…"},
		{name: "77 columns", width: 77, wantModel: "…"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := newTokenStatsRecorder(t, tokenStatsNow)
			recordTokenStatsWideFixture(t, rec, tokenStatsNow)

			report := formatTokenStatsReport(rec, tokenStatsNow, tt.width)
			for _, column := range []string{"| Reqs |", "| Total |", "| Input |", "| Output |", "| Reasoning |", "| Cache |", "| Cost |"} {
				if !strings.Contains(report, column) {
					t.Fatalf("width %d report = %q, want column %q", tt.width, report, column)
				}
			}
			// The markdown row keeps its shape at every width, so the narrow
			// cases check the model cell and every other cell too.
			wantRow := "| opencode-go | " + tt.wantModel + " | 1 | 23.3k | 23.2k | 124 | 0.2% | 52.2% | <$0.01 |"
			var reportRow string
			for _, line := range strings.Split(report, "\n") {
				if strings.HasPrefix(line, "| opencode-go |") {
					reportRow = line
					break
				}
			}
			if reportRow != wantRow {
				t.Fatalf("width %d model row = %q, want %q", tt.width, reportRow, wantRow)
			}

			lines, width := tokenStatsReportLines(t, report, tt.width)
			for _, line := range lines {
				if lipgloss.Width(line) > width {
					t.Fatalf("width %d rendered line %q is %d cells wide", tt.width, line, lipgloss.Width(line))
				}
			}
			rendered := strings.Join(lines, "\n")
			if !strings.Contains(rendered, "<$0.01") {
				t.Fatalf("width %d render = %q, want the Cost cell kept", tt.width, rendered)
			}
			if !tt.wantRow {
				return
			}
			var row string
			for _, line := range lines {
				if strings.Contains(line, "opencode-go") {
					row = line
				}
			}
			if row == "" {
				t.Fatalf("width %d render has no model row: %q", tt.width, rendered)
			}
			if !strings.Contains(row, tt.wantModel) {
				t.Fatalf("width %d row = %q, want model %q", tt.width, row, tt.wantModel)
			}
		})
	}
}

func TestTokenStatsTableOverflowFloor(t *testing.T) {
	t.Parallel()
	table := tokenStatsSampleTable()
	limit := tokenStatsTableLimit(60)
	plan := planTokenStatsTables([]tokenStatsTable{table}, limit)

	if plan.modelWidth != 1 {
		t.Fatalf("modelWidth at width 60 = %d, want the one-cell floor", plan.modelWidth)
	}
	// The remaining columns alone are wider than the limit, so the table still
	// overflows and glamour shrinks it. Cost stays in the column list.
	if width, fixedWidth := tokenStatsTableFit(table, plan); fixedWidth <= limit {
		t.Fatalf("table width = %d with fixed part %d, want the fixed part to overflow the limit %d", width, fixedWidth, limit)
	}
}

func TestTokenStatsOverlayResizeRefitsTables(t *testing.T) {
	now := time.Now()
	rec := newTokenStatsRecorder(t, now)
	recordTokenStatsWideFixture(t, rec, now)

	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 140, Height: 120})
	m.recorder = rec
	m.executeOpenTokenStatsAction()

	// The frame is four fifths of the room left after the overlay margins.
	if got, want := m.contextOverlay.overlayWidth(), 108; got != want {
		t.Fatalf("overlay width = %d, want %d", got, want)
	}
	if got, want := m.contextOverlay.reportWidth(), 104; got != want {
		t.Fatalf("report width = %d, want %d", got, want)
	}
	wide := m.contextOverlay.content
	if !strings.Contains(wide, "| Provider | Model | Reqs | Total | Input | Output | Reasoning | Cache | Cost |") {
		t.Fatalf("wide report = %q, want every column", wide)
	}
	if !strings.Contains(wide, "| opencode-go | deepseek-v4.1-flash |") {
		t.Fatalf("wide report = %q, want the model name whole", wide)
	}

	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 120})
	narrow := m.contextOverlay.content
	if got, want := m.contextOverlay.reportWidth(), 72; got != want {
		t.Fatalf("narrow report width = %d, want %d", got, want)
	}
	for _, column := range []string{"| Reqs |", "| Total |", "| Input |", "| Output |", "| Reasoning |", "| Cache |", "| Cost |"} {
		if !strings.Contains(narrow, column) {
			t.Fatalf("narrow report = %q, want column %q", narrow, column)
		}
	}
	if strings.Contains(narrow, "deepseek-v4.1-flash") {
		t.Fatalf("narrow report = %q, want the Model column shortened", narrow)
	}
	if !strings.Contains(narrow, "| opencode-go | … |") {
		t.Fatalf("narrow report = %q, want the one-cell model placeholder", narrow)
	}

	m = updateModel(t, m, tea.WindowSizeMsg{Width: 85, Height: 120})
	if got, want := m.contextOverlay.reportWidth(), 60; got != want {
		t.Fatalf("tight report width = %d, want %d", got, want)
	}
	for _, line := range m.contextOverlay.renderedLines {
		if lipgloss.Width(line) > m.contextOverlay.reportWidth() {
			t.Fatalf("rendered line %q is wider than the report width %d", line, m.contextOverlay.reportWidth())
		}
	}

	m = updateModel(t, m, tea.WindowSizeMsg{Width: 140, Height: 120})
	if got := m.contextOverlay.content; got != wide {
		t.Fatalf("report after growing back = %q, want the wide report %q", got, wide)
	}
}

func TestTokenStatsOverlayWideTerminalKeepsEveryColumn(t *testing.T) {
	now := time.Now()
	rec := newTokenStatsRecorder(t, now)
	const longModel = "claude-sonnet-4-5-20250929-very-long-thinking"
	rec.Record(usagestats.Observation{
		ProviderAlias: "opencode-go", ProviderType: "openai", BackendModelID: longModel,
		PromptTokens: 20000, CompletionTokens: 4000, ReasoningTokens: 2500,
		CacheReadTokens: 10000, At: now.Add(-time.Hour),
	})

	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 200, Height: 60})
	m.recorder = rec
	m.executeOpenTokenStatsAction()

	content := m.contextOverlay.content
	for _, column := range []string{"| Total |", "| Input |", "| Output |", "| Reasoning |", "| Cache |", "| Cost |"} {
		if !strings.Contains(content, column) {
			t.Fatalf("wide report = %q, want %q on a long model row", content, column)
		}
	}
	if !strings.Contains(content, "| "+longModel+" |") {
		t.Fatalf("wide report = %q, want the whole model identifier", content)
	}
}
