package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/usagestats"
)

func TestTokenStatsWindowTable(t *testing.T) {
	rec := newTokenStatsRecorder(t, tokenStatsNow)
	recordTokenStatsFixture(t, rec, tokenStatsNow)

	got := formatTokenStatsReport(rec, tokenStatsNow, 120)
	section := tokenStatsSection(t, got, "### Last 24 hours")

	if !strings.Contains(section, "1 models · 1 providers") {
		t.Fatalf("section = %q, want the model and provider counts", section)
	}
	if !strings.Contains(section, "1 requests · 50.0% of input from cache · 200 output/request") {
		t.Fatalf("section = %q, want the summary line", section)
	}
	for _, want := range []string{
		"| Provider | Model | Reqs | Uncached | Read | Write | Output | Reason | Total | Hit | Cost |",
		"|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
		"| alpha | m1 | 1 | 400 | 500 | 100 | 200 | - | 1.2k | 50.0% | - |",
		"| **Total** |  | 1 | 400 | 500 | 100 | 200 | - | 1.2k | 50.0% | - |",
	} {
		if !strings.Contains(section, want) {
			t.Fatalf("section = %q, want %q", section, want)
		}
	}
}

func TestTokenStatsNestedSourceRowsOnlyWhenMultiple(t *testing.T) {
	rec := newTokenStatsRecorder(t, tokenStatsNow)
	at := tokenStatsNow.Add(-2 * time.Hour)
	for _, observation := range []usagestats.Observation{
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "split", PromptTokens: 100, At: at},
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "split", PromptTokens: 200, At: at, Source: usagestats.SourceAdvisor},
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "solo", PromptTokens: 300, At: at},
	} {
		rec.Record(observation)
	}

	got := formatTokenStatsReport(rec, tokenStatsNow, 120)
	section := tokenStatsSection(t, got, "### Last 24 hours")

	if count := strings.Count(section, "└ parent"); count != 1 {
		t.Fatalf("section = %q, want one parent row, got %d", section, count)
	}
	if !strings.Contains(section, "|  | └ advisor |") {
		t.Fatalf("section = %q, want a blank provider cell and an advisor row", section)
	}
	if count := strings.Count(section, "└ "); count != 2 {
		t.Fatalf("section = %q, want nested rows only for the split model, got %d", section, count)
	}
}

func TestTokenStatsBySourceShares(t *testing.T) {
	rec := newTokenStatsRecorder(t, tokenStatsNow)
	at := tokenStatsNow.Add(-2 * time.Hour)
	for _, observation := range []usagestats.Observation{
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "m1", PromptTokens: 1000, CompletionTokens: 200, At: at},
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "m1", PromptTokens: 300, At: at, Source: usagestats.SourceAdvisor},
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "m1", At: at, Source: usagestats.SourceSubAgent},
	} {
		rec.Record(observation)
	}

	got := formatTokenStatsReport(rec, tokenStatsNow, 120)
	section := tokenStatsSection(t, got, "### By source (last calendar month)")

	for _, want := range []string{
		"| Source | Reqs | Uncached in | Cache read | Output | Reason | Cost | Share of total |",
		"| parent | 1 | 1.0k | - | 200 | - | - | 80% |",
		"| advisor | 1 | 300 | - | - | - | - | 20% |",
		"| sub_agent | 1 | - | - | - | - | - | - |",
	} {
		if !strings.Contains(section, want) {
			t.Fatalf("section = %q, want %q", section, want)
		}
	}
}

func TestFormatReasonShare(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		totals usagestats.Totals
		want   string
	}{
		{name: "no reasoning recorded", totals: usagestats.Totals{InputTokens: 900, CompletionTokens: 100}, want: "-"},
		{name: "zero total", totals: usagestats.Totals{ReasoningTokens: 5}, want: "-"},
		{name: "share of the row total", totals: usagestats.Totals{InputTokens: 900, CompletionTokens: 100, ReasoningTokens: 100}, want: "10.0%"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := formatReasonShare(tt.totals); got != tt.want {
				t.Fatalf("formatReasonShare(%+v) = %q, want %q", tt.totals, got, tt.want)
			}
		})
	}
}

func TestTokenStatsReasonShareIsRowLocal(t *testing.T) {
	rec := newTokenStatsRecorder(t, tokenStatsNow)
	at := tokenStatsNow.Add(-2 * time.Hour)
	for _, observation := range []usagestats.Observation{
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "m1", PromptTokens: 1000, CompletionTokens: 1000, ReasoningTokens: 100, At: at},
		{ProviderAlias: "alpha", ProviderType: "openai", BackendModelID: "m1", PromptTokens: 9000, CompletionTokens: 1000, ReasoningTokens: 10, At: at, Source: usagestats.SourceAdvisor},
	} {
		rec.Record(observation)
	}

	got := formatTokenStatsReport(rec, tokenStatsNow, 120)
	window := tokenStatsSection(t, got, "### This session")
	for _, want := range []string{
		"| alpha | m1 | 2 | 10.0k | - | - | 2.0k | 0.9% | 12.0k | - | - |",
		"|  | └ parent | 1 | 1.0k | - | - | 1.0k | 5.0% | 2.0k | - | - |",
		"|  | └ advisor | 1 | 9.0k | - | - | 1.0k | 0.1% | 10.0k | - | - |",
		"| **Total** |  | 2 | 10.0k | - | - | 2.0k | 0.9% | 12.0k | - | - |",
	} {
		if !strings.Contains(window, want) {
			t.Fatalf("session section = %q, want %q", window, want)
		}
	}

	source := tokenStatsSection(t, got, "### By source (last calendar month)")
	for _, want := range []string{
		"| parent | 1 | 1.0k | - | 1.0k | 5.0% | - | 17% |",
		"| advisor | 1 | 9.0k | - | 1.0k | 0.1% | - | 83% |",
	} {
		if !strings.Contains(source, want) {
			t.Fatalf("source section = %q, want %q", source, want)
		}
	}

	// The by-source table follows the same optional Uncached rule as the
	// window tables and keeps its row-local Reason share.
	narrow := formatTokenStatsReport(rec, tokenStatsNow, 101)
	narrowSource := tokenStatsSection(t, narrow, "### By source (last calendar month)")
	if !strings.Contains(narrowSource, "| Source | Reqs | Cache read | Output | Reason | Cost | Share of total |") {
		t.Fatalf("narrow source section = %q, want Uncached in dropped and Reason kept", narrowSource)
	}
	for _, want := range []string{"| 5.0% |", "| 0.1% |"} {
		if !strings.Contains(narrowSource, want) {
			t.Fatalf("narrow source section = %q, want the row-local share %q", narrowSource, want)
		}
	}
}

func TestTokenStatsEmptyWindowMessage(t *testing.T) {
	rec := newTokenStatsRecorder(t, tokenStatsNow)
	recordTokenStatsFixture(t, rec, tokenStatsNow)

	got := formatTokenStatsReport(rec, tokenStatsNow, 120)
	want := "### Last hour\n\n" + tokenStatsEmptyWindow
	if !strings.Contains(got, want) {
		t.Fatalf("report = %q, want the empty last-hour window %q", got, want)
	}
}

func TestTokenStatsWindowOrder(t *testing.T) {
	rec := newTokenStatsRecorder(t, tokenStatsNow)
	recordTokenStatsFixture(t, rec, tokenStatsNow)

	got := formatTokenStatsReport(rec, tokenStatsNow, 120)
	order := []string{"### This session", "### Last hour", "### Last 24 hours", "### Last 7 days", "### Last calendar month", "### By source"}
	position := -1
	for _, heading := range order {
		next := strings.Index(got, heading)
		if next < 0 {
			t.Fatalf("report = %q, want section %q", got, heading)
		}
		if next < position {
			t.Fatalf("report = %q, want %q after the previous section", got, heading)
		}
		position = next
	}
}
