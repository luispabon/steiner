package tui

import (
	"strings"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui/theme"
)

const (
	profilePreviewWideMinWidth  = 72
	profilePreviewPaneGap       = 2
	profilePreviewLeftLabelMax  = 20
	profilePreviewRightLabelMax = 12
	profilePreviewLabelGap      = 1
	profilePreviewMinReference  = 8
)

// profilePreviewMarker flags a role row that inherits the profile default.
const profilePreviewMarker = "*"

// renderProfilePreview returns the detail rows for one profile: the assignment
// groups with one blank row between them. selectedName only gates the
// empty-selection case; the picker highlight already identifies the profile, so
// its name is not repeated here. It excludes the scroll hint and
// inherited-marker legend, which the picker integration renders around the
// scrolling rows. width is the inner content cell budget; every returned row
// fits it.
func renderProfilePreview(preview interactive.ProfilePreview, selectedName string, width int, styles *theme.Styles) []string {
	if width <= 0 || selectedName == "" {
		return nil
	}

	if width >= profilePreviewWideMinWidth {
		leftWidth := (width - profilePreviewPaneGap) / 2
		rightWidth := width - profilePreviewPaneGap - leftWidth
		left := renderProfilePreviewSections([]profilePreviewSection{
			profilePreviewCoreSection(preview),
			profilePreviewRoleSection("Oneshot", preview.OneShot),
			profilePreviewRoleSection("Handoff defaults", preview.WorkflowHandoff),
		}, leftWidth, profilePreviewLeftLabelMax, styles)
		right := renderProfilePreviewSections([]profilePreviewSection{
			profilePreviewSubAgentSection(preview),
		}, rightWidth, profilePreviewRightLabelMax, styles)

		blankLeft := strings.Repeat(" ", leftWidth)
		gap := strings.Repeat(" ", profilePreviewPaneGap)
		rows := make([]string, 0, max(len(left), len(right)))
		for i := range max(len(left), len(right)) {
			leftRow := blankLeft
			if i < len(left) {
				leftRow = padCells(left[i], leftWidth)
			}
			rightRow := ""
			if i < len(right) {
				rightRow = right[i]
			}
			rows = append(rows, leftRow+gap+rightRow)
		}
		return rows
	}

	// Stacked order follows the wide layout's reading order: the left column
	// first, then the right column, so collapsing never interleaves panes.
	return renderProfilePreviewSections([]profilePreviewSection{
		profilePreviewCoreSection(preview),
		profilePreviewRoleSection("Oneshot", preview.OneShot),
		profilePreviewRoleSection("Handoff defaults", preview.WorkflowHandoff),
		profilePreviewSubAgentSection(preview),
	}, width, profilePreviewLeftLabelMax, styles)
}

type profilePreviewSection struct {
	title string
	rows  []profilePreviewRole
}

type profilePreviewRole struct {
	label      string
	styleKey   string
	assignment interactive.ProfileAssignment
}

func profilePreviewCoreSection(preview interactive.ProfilePreview) profilePreviewSection {
	return profilePreviewSection{
		title: "Core",
		rows: []profilePreviewRole{
			{label: "Profile default", assignment: preview.DefaultModel},
			{label: "Advisor", styleKey: "advisor", assignment: preview.Advisor},
			{label: "Compaction fallback", assignment: preview.CompactionFallback},
		},
	}
}

func profilePreviewSubAgentSection(preview interactive.ProfilePreview) profilePreviewSection {
	rows := make([]profilePreviewRole, 0, len(preview.SubAgents))
	for _, role := range preview.SubAgents {
		rows = append(rows, profilePreviewRole{
			label:      role.Key,
			styleKey:   role.Key,
			assignment: role.Assignment,
		})
	}
	return profilePreviewSection{title: "Sub-agents", rows: rows}
}

func profilePreviewRoleSection(title string, roles []interactive.ProfileRoleAssignment) profilePreviewSection {
	rows := make([]profilePreviewRole, 0, len(roles))
	for _, role := range roles {
		rows = append(rows, profilePreviewRole{label: role.Key, assignment: role.Assignment})
	}
	return profilePreviewSection{title: title, rows: rows}
}

// renderProfilePreviewSections puts one blank row between sections and none
// after the last, so a column never adds a trailing margin that could double
// the picker's own legend separator.
func renderProfilePreviewSections(sections []profilePreviewSection, width, maxLabel int, styles *theme.Styles) []string {
	var rows []string
	for i, section := range sections {
		if i > 0 {
			rows = append(rows, "")
		}
		rows = append(rows, profilePreviewGroupHeading(section.title, width, styles))
		for _, role := range section.rows {
			rows = append(rows, profilePreviewRoleRow(role, width, maxLabel, styles))
		}
	}
	return rows
}

func profilePreviewGroupHeading(title string, width int, styles *theme.Styles) string {
	title = truncateOverlayText(title, width)
	if title == "" {
		return ""
	}
	return styles.Accent.Bold(true).Render(title)
}

func profilePreviewRoleRow(role profilePreviewRole, width, maxLabel int, styles *theme.Styles) string {
	markerWidth, labelWidth, gapWidth, referenceWidth := profilePreviewColumns(width, maxLabel)

	// The leading cell stays blank so label and reference columns do not move
	// between inherited and explicit rows. An inherited row spends one
	// reference cell on the trailing marker before truncation, so the ellipsis
	// cannot clip it. With no reference column it borrows a label cell, and in
	// a single-cell pane the marker is all that fits.
	leading := strings.Repeat(" ", markerWidth)
	marker := ""
	referenceCells := referenceWidth
	if role.assignment.Inherited {
		marker = styles.FgDim.Render(profilePreviewMarker)
		switch {
		case referenceCells > 0:
			referenceCells--
		case labelWidth > 0:
			labelWidth--
		case markerWidth > 0:
			leading = ""
		}
	}

	labelStyle := styles.PaletteItem
	if role.styleKey != "" {
		if style, ok := styles.DelegateTagStyles[role.styleKey]; ok {
			labelStyle = style
		}
	}
	label := padCells(labelStyle.Render(truncateOverlayText(role.label, labelWidth)), labelWidth)

	reference := role.assignment.Reference
	if reference == "" {
		reference = "Not configured"
	}
	reference = truncateOverlayText(reference, referenceCells)

	return leading + label + strings.Repeat(" ", gapWidth) + styles.FgDim.Render(reference) + marker
}

// profilePreviewColumns always reserves a blank leading cell so the label and
// reference columns stay fixed, then caps the label column and gives the
// remaining cells to the reference. The columns depend only on width and the
// pane's label cap, never on row content.
func profilePreviewColumns(width, maxLabel int) (markerWidth, labelWidth, gapWidth, referenceWidth int) {
	if width <= 0 {
		return 0, 0, 0, 0
	}
	markerWidth = 1

	available := width - markerWidth
	if available <= 0 {
		return markerWidth, 0, 0, 0
	}
	labelWidth = min(maxLabel, available)
	if available < 3 {
		return markerWidth, labelWidth, 0, 0
	}

	labelWidth = min(labelWidth, available-profilePreviewLabelGap-1)
	if preferred := available - profilePreviewLabelGap - profilePreviewMinReference; preferred >= 1 {
		labelWidth = min(labelWidth, preferred)
	}
	gapWidth = profilePreviewLabelGap
	referenceWidth = available - labelWidth - gapWidth
	return markerWidth, labelWidth, gapWidth, referenceWidth
}
