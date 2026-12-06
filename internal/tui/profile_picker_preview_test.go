package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func profilePreviewFixture() interactive.ProfilePreview {
	profiles := map[string]config.ModelProfile{
		"default": {
			DefaultModel:       "example/default",
			Advisor:            "example/advisor",
			CompactionFallback: "example/compaction",
			SubAgents: map[string]string{
				"code":         "example/code",
				"documentor":   "example/documentor",
				"evaluate":     "example/evaluate",
				"explore":      "example/explore",
				"research":     "example/research",
				"review":       "example/subagent-review",
				"sanity_check": "example/sanity-check",
				"vision":       "example/vision",
			},
			OneShot: map[string]string{
				"plan":      "example/oneshot-plan",
				"implement": "example/oneshot-implement",
				"review":    "example/oneshot-review",
			},
			WorkflowHandoff: map[string]string{
				"implement": "example/handoff-implement",
				"review":    "example/handoff-review",
				"build":     "example/handoff-build",
			},
		},
	}
	return interactive.BuildProfilePreviews(profiles)["default"]
}

func previewCellWidth(text string) int {
	return ansi.StringWidth(ansi.Strip(text))
}

func assertPreviewLabelColumn(t *testing.T, row string, column int, label string) {
	t.Helper()
	if got := previewColumn(t, row, label); got != column {
		t.Errorf("label %q at column %d, want %d in %q", label, got, column, ansi.Strip(row))
	}
}

func previewColumn(t *testing.T, line, text string) int {
	t.Helper()
	plain := ansi.Strip(line)
	index := strings.Index(plain, text)
	if index < 0 {
		t.Fatalf("%q not found in %q", text, plain)
	}
	return ansi.StringWidth(plain[:index])
}

func previewTitlePosition(t *testing.T, rows []string, title string) (row, column int) {
	t.Helper()
	for i, raw := range rows {
		if strings.Contains(ansi.Strip(raw), title) {
			return i, previewColumn(t, raw, title)
		}
	}
	t.Fatalf("title %q not found in %d rows", title, len(rows))
	return -1, -1
}

func TestProfilePreviewRowsFitWidth(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	preview := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"wide 名前": {
			DefaultModel:       "プロバイダー/とても長いモデル名-default",
			Advisor:            "プロバイダー/とても長いモデル名-advisor",
			CompactionFallback: "プロバイダー/とても長いモデル名-compaction",
			SubAgents: map[string]string{
				"code":         "プロバイダー/code-モデル",
				"documentor":   "プロバイダー/documentor-モデル",
				"evaluate":     "プロバイダー/evaluate-モデル",
				"explore":      "プロバイダー/explore-モデル",
				"research":     "プロバイダー/research-モデル",
				"review":       "プロバイダー/subagent-review-モデル",
				"sanity_check": "プロバイダー/sanity-check-モデル",
				"vision":       "プロバイダー/vision-モデル",
			},
			OneShot: map[string]string{
				"plan":      "プロバイダー/oneshot-plan-モデル",
				"implement": "プロバイダー/oneshot-implement-モデル",
				"review":    "プロバイダー/oneshot-review-モデル",
			},
			WorkflowHandoff: map[string]string{
				"implement": "プロバイダー/handoff-implement-モデル",
				"review":    "プロバイダー/handoff-review-モデル",
				"build":     "プロバイダー/handoff-build-モデル",
			},
		},
	})["wide 名前"]

	for _, width := range []int{1, 2, 3, 4, 5, 8, 11, 12, 13, 19, 20, 39, 40, 71, 72, 73, 90, 120} {
		for _, row := range renderProfilePreview(preview, "非常に長いプロファイル-名前", width, styles) {
			if got := previewCellWidth(row); got > width {
				t.Errorf("width %d: row %q is %d cells", width, ansi.Strip(row), got)
			}
		}
	}
}

func TestProfilePreviewWideLayout(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	rows := renderProfilePreview(profilePreviewFixture(), "default", 80, styles)

	if len(rows) != 13 {
		t.Fatalf("rows = %d, want 13", len(rows))
	}
	plain := make([]string, len(rows))
	for i, row := range rows {
		plain[i] = ansi.Strip(row)
	}

	if !strings.Contains(plain[0], "default") {
		t.Errorf("heading row = %q, want selected name", plain[0])
	}
	if !strings.Contains(plain[1], "Core") || !strings.Contains(plain[1], "Sub-agents") {
		t.Errorf("wide first group row = %q, want Core and Sub-agents", plain[1])
	}
	if got := previewColumn(t, rows[1], "Sub-agents"); got != 41 {
		t.Errorf("right pane starts at column %d, want 41", got)
	}
	if !strings.Contains(plain[5], "Oneshot") {
		t.Errorf("row 5 = %q, want Oneshot heading", plain[5])
	}
	if !strings.Contains(plain[9], "Handoff defaults") {
		t.Errorf("row 9 = %q, want Handoff defaults heading", plain[9])
	}

	for _, want := range []struct {
		label string
		row   int
	}{
		{label: "Profile default", row: 2},
		{label: "Advisor", row: 3},
		{label: "Compaction fallback", row: 4},
	} {
		assertPreviewLabelColumn(t, rows[want.row], 1, want.label)
		if got := previewColumn(t, rows[want.row], "example/"); got != 22 {
			t.Errorf("%s reference column = %d, want 22", want.label, got)
		}
	}

	for i, label := range []string{"code", "documentor", "evaluate", "explore", "research", "review", "sanity_check", "vision"} {
		assertPreviewLabelColumn(t, rows[2+i], 42, label)
	}
	if got := previewColumn(t, rows[2], "example/code"); got != 55 {
		t.Errorf("right pane reference column = %d, want 55", got)
	}
	if got := previewColumn(t, rows[8], "example/sanity-check"); got != 55 {
		t.Errorf("sanity_check reference column = %d, want 55", got)
	}
}

func TestProfilePreviewWideThresholdAndSpareColumn(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	preview := profilePreviewFixture()

	narrow := renderProfilePreview(preview, "default", 71, styles)
	if strings.Contains(ansi.Strip(narrow[1]), "Sub-agents") {
		t.Fatalf("width 71 row 1 = %q, want stacked layout", ansi.Strip(narrow[1]))
	}

	wide := renderProfilePreview(preview, "default", 73, styles)
	row := ansi.Strip(wide[1])
	if !strings.Contains(row, "Core") || !strings.Contains(row, "Sub-agents") {
		t.Fatalf("width 73 row 1 = %q, want wide layout", row)
	}
	if got := previewColumn(t, wide[1], "Sub-agents"); got != 37 {
		t.Errorf("spare column: right pane starts at %d, want 37", got)
	}
}

func TestProfilePreviewNarrowLayout(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	rows := renderProfilePreview(profilePreviewFixture(), "default", 60, styles)

	if len(rows) != 22 {
		t.Fatalf("rows = %d, want 22", len(rows))
	}
	for _, want := range []struct {
		title string
		row   int
	}{
		{title: "Core", row: 1},
		{title: "Oneshot", row: 5},
		{title: "Handoff defaults", row: 9},
		{title: "Sub-agents", row: 13},
	} {
		got, _ := previewTitlePosition(t, rows, want.title)
		if got != want.row {
			t.Errorf("%s heading row = %d, want %d", want.title, got, want.row)
		}
	}
	for _, want := range []struct {
		row   int
		label string
	}{
		{row: 2, label: "Profile default"},
		{row: 3, label: "Advisor"},
		{row: 4, label: "Compaction fallback"},
		{row: 6, label: "plan"},
		{row: 7, label: "implement"},
		{row: 8, label: "review"},
		{row: 10, label: "implement"},
		{row: 11, label: "review"},
		{row: 12, label: "build"},
		{row: 14, label: "code"},
		{row: 15, label: "documentor"},
		{row: 16, label: "evaluate"},
		{row: 17, label: "explore"},
		{row: 18, label: "research"},
		{row: 19, label: "review"},
		{row: 20, label: "sanity_check"},
		{row: 21, label: "vision"},
	} {
		assertPreviewLabelColumn(t, rows[want.row], 1, want.label)
	}
}

func TestProfilePreviewAllRoleGroupsAndContent(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	rows := renderProfilePreview(profilePreviewFixture(), "default", 100, styles)
	joined := ansi.Strip(strings.Join(rows, "\n"))

	for _, want := range []string{
		"Core", "Sub-agents", "Oneshot", "Handoff defaults", "Profile default",
		"example/default", "example/advisor", "example/compaction",
		"example/code", "example/documentor", "example/evaluate", "example/explore",
		"example/research", "example/subagent-review", "example/sanity-check", "example/vision",
		"example/oneshot-plan", "example/oneshot-implement", "example/oneshot-review",
		"example/handoff-implement", "example/handoff-review", "example/handoff-build",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if strings.Contains(joined, "Not configured") {
		t.Error("output contains Not configured for a fully assigned preview")
	}
}

func TestProfilePreviewHeadingEllipsis(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	rows := renderProfilePreview(profilePreviewFixture(), "very-long-profile-name", 9, styles)
	if len(rows) == 0 {
		t.Fatal("expected rows")
	}
	heading := ansi.Strip(rows[0])
	if got := previewCellWidth(heading); got > 9 {
		t.Errorf("heading width = %d, want <= 9", got)
	}
	if !strings.HasPrefix(heading, "very") || !strings.HasSuffix(heading, "…") {
		t.Errorf("heading = %q, want prefix and ellipsis", heading)
	}

	if rows := renderProfilePreview(profilePreviewFixture(), "", 40, styles); rows != nil {
		t.Errorf("empty selected name rows = %v, want nil", rows)
	}
	if rows := renderProfilePreview(profilePreviewFixture(), "default", 0, styles); rows != nil {
		t.Errorf("zero width rows = %v, want nil", rows)
	}
}

func TestProfilePreviewInheritedMarkerAndNotConfigured(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	preview := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"profile": {
			DefaultModel: "example/default",
			Advisor:      "example/advisor",
			SubAgents:    map[string]string{"code": "example/code"},
		},
	})["profile"]
	rows := renderProfilePreview(preview, "profile", 60, styles)
	if len(rows) != 22 {
		t.Fatalf("rows = %d, want 22", len(rows))
	}

	// Inherited rows keep the reference column that starts at cell 22 and put
	// the marker after the inherited reference.
	for _, row := range []int{4, 6, 7, 8, 10, 11, 12, 15, 16, 17, 18, 19, 20, 21} {
		line := ansi.Strip(rows[row])
		if !strings.HasSuffix(line, "example/default"+profilePreviewMarker) {
			t.Errorf("row %d = %q, want the reference followed by the inherited marker", row, line)
		}
		if got := previewColumn(t, rows[row], "example/default"); got != 22 {
			t.Errorf("row %d reference column = %d, want 22", row, got)
		}
		if got := previewColumn(t, rows[row], profilePreviewMarker); got != 37 {
			t.Errorf("row %d marker column = %d, want 37", row, got)
		}
	}

	// Explicit assignments keep the plain reference column and carry no marker.
	for _, row := range []int{2, 3, 14} {
		line := ansi.Strip(rows[row])
		if strings.Contains(line, profilePreviewMarker) {
			t.Errorf("row %d = %q, want no inherited marker", row, line)
		}
		if got := previewColumn(t, rows[row], "example/"); got != 22 {
			t.Errorf("row %d reference column = %d, want 22", row, got)
		}
	}

	// Narrow panes keep the marker visible by taking a reference cell, then a
	// label cell, then the single pane cell, and never overflow.
	for _, width := range []int{1, 2, 3, 4, 8, 11, 60} {
		narrow := renderProfilePreview(preview, "profile", width, styles)
		if len(narrow) != len(rows) {
			t.Fatalf("width %d: rows = %d, want %d", width, len(narrow), len(rows))
		}
		for _, row := range []int{4, 21} {
			if got := ansi.Strip(narrow[row]); !strings.HasSuffix(got, profilePreviewMarker) {
				t.Errorf("width %d: inherited row %d = %q, want trailing marker", width, row, got)
			}
		}
		for _, row := range []int{2, 3, 14} {
			if got := ansi.Strip(narrow[row]); strings.Contains(got, profilePreviewMarker) {
				t.Errorf("width %d: explicit row %d = %q, want no marker", width, row, got)
			}
		}
		for i, row := range narrow {
			if got := previewCellWidth(row); got > width {
				t.Errorf("width %d: row %d is %d cells", width, i, got)
			}
		}
	}
}

func TestProfilePreviewInheritedMarkerSurvivesReferenceTruncation(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	preview := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"unicode": {DefaultModel: strings.Repeat("モデル", 12)},
	})["unicode"]

	const width = 20
	line := renderProfilePreview(preview, "unicode", width, styles)[4]
	plain := ansi.Strip(line)
	if got := previewCellWidth(line); got != width {
		t.Fatalf("row is %d cells, want %d: %q", got, width, plain)
	}
	if !strings.HasSuffix(plain, profilePreviewMarker) {
		t.Fatalf("row = %q, want the marker kept after the truncated reference", plain)
	}
	if got := previewColumn(t, line, profilePreviewMarker); got != width-1 {
		t.Errorf("marker column = %d, want %d", got, width-1)
	}
}

func TestProfilePreviewFixedRowsIndependentOfContent(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	short := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"short": {DefaultModel: "m"},
	})["short"]
	long := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"long": {
			DefaultModel:       "プロバイダー/とても長いモデル-default",
			Advisor:            "プロバイダー/とても長いモデル-advisor",
			CompactionFallback: "プロバイダー/とても長いモデル-compaction",
			SubAgents: map[string]string{
				"code":         "プロバイダー/とても長いモデル-code",
				"documentor":   "プロバイダー/とても長いモデル-documentor",
				"evaluate":     "プロバイダー/とても長いモデル-evaluate",
				"explore":      "プロバイダー/とても長いモデル-explore",
				"research":     "プロバイダー/とても長いモデル-research",
				"review":       "プロバイダー/とても長いモデル-review",
				"sanity_check": "プロバイダー/とても長いモデル-sanity-check",
				"vision":       "プロバイダー/とても長いモデル-vision",
			},
			OneShot: map[string]string{
				"plan":      "プロバイダー/とても長いモデル-plan",
				"implement": "プロバイダー/とても長いモデル-implement",
				"review":    "プロバイダー/とても長いモデル-oneshot-review",
			},
			WorkflowHandoff: map[string]string{
				"implement": "プロバイダー/とても長いモデル-handoff-implement",
				"review":    "プロバイダー/とても長いモデル-handoff-review",
				"build":     "プロバイダー/とても長いモデル-build",
			},
		},
	})["long"]

	for _, width := range []int{40, 80} {
		shortRows := renderProfilePreview(short, "short", width, styles)
		longRows := renderProfilePreview(long, "long", width, styles)
		if len(shortRows) != len(longRows) {
			t.Fatalf("width %d: short rows = %d, long rows = %d", width, len(shortRows), len(longRows))
		}
		for _, title := range []string{"Core", "Sub-agents", "Oneshot", "Handoff defaults"} {
			shortRow, shortColumn := previewTitlePosition(t, shortRows, title)
			longRow, longColumn := previewTitlePosition(t, longRows, title)
			if shortRow != longRow || shortColumn != longColumn {
				t.Errorf("width %d: %s at (%d,%d), want (%d,%d)", width, title, longRow, longColumn, shortRow, shortColumn)
			}
		}
	}
}

func TestProfilePreviewRoleStyles(t *testing.T) {
	useTrueColor(t)
	styles := testStyles(theme.AccentAmber)
	preview := profilePreviewFixture()
	rows := renderProfilePreview(preview, "styled", 120, styles)
	joined := strings.Join(rows, "\n")

	unassigned := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"empty": {},
	})["empty"]
	unassignedRows := renderProfilePreview(unassigned, "empty", 120, styles)
	joined += "\n" + strings.Join(unassignedRows, "\n")

	for _, want := range []struct {
		name string
		text string
	}{
		{name: "heading", text: styles.Accent.Bold(true).Render("styled")},
		{name: "group heading", text: styles.FgDim.Bold(true).Render("Core")},
		{name: "advisor label", text: styles.DelegateTagStyles["advisor"].Render("Advisor")},
		{name: "sub-agent label", text: styles.DelegateTagStyles["code"].Render("code")},
		{name: "standard label", text: styles.PaletteItem.Render("plan")},
		{name: "reference", text: styles.FgDim.Render("example/code")},
		{name: "not configured", text: styles.FgDim.Render("Not configured")},
	} {
		if !strings.Contains(joined, want.text) {
			t.Errorf("%s style not found in rendered preview", want.name)
		}
	}

	inherited := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"inherited": {DefaultModel: "example/default"},
	})["inherited"]
	inheritedRows := renderProfilePreview(inherited, "inherited", 80, styles)
	inheritedJoined := strings.Join(inheritedRows, "\n")
	if marker := styles.FgDim.Render(profilePreviewMarker); !strings.Contains(inheritedJoined, marker) {
		t.Error("inherited marker is not rendered in the FgDim reference style")
	}
	if marker := styles.FgMute.Render(profilePreviewMarker); strings.Contains(inheritedJoined, marker) {
		t.Error("inherited marker still uses the FgMute chrome style")
	}

	line := inheritedRows[4]
	referenceColumn := previewColumn(t, line, "example/default")
	markerColumn := previewColumn(t, line, profilePreviewMarker)
	if want := referenceColumn + previewCellWidth("example/default"); markerColumn != want {
		t.Fatalf("marker column = %d, want %d immediately after the reference", markerColumn, want)
	}
	marker := styles.FgDim.Render(profilePreviewMarker)
	markerPrefix := marker[:strings.Index(marker, profilePreviewMarker)+len(profilePreviewMarker)]
	cell := ansi.Cut(line, markerColumn, markerColumn+1)
	if got := ansi.Strip(cell); got != profilePreviewMarker {
		t.Errorf("marker cell = %q, want the marker glyph", got)
	}
	if !strings.Contains(cell, markerPrefix) {
		t.Errorf("marker cell = %q, want the FgDim marker style %q", cell, markerPrefix)
	}
}
