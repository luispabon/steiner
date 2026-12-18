package tui

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/toolpreview"
)

// renderBulletList renders items as a bullet list with the given style.
func (b *contentBuffer) renderBulletList(items []string, width int, style lipgloss.Style) []string {
	rows := make([]string, 0, len(items))
	for _, item := range items {
		line := "• " + strings.TrimSpace(toolpreview.SanitizeDisplayText(item))
		rows = append(rows, style.Render(truncateRunes(line, max(1, width))))
	}
	return rows
}

// renderFollowUpPromptBody renders the expanded follow_up prompt using the
// structured brief's heading and body styles: the message under Message and,
// when the call named valid context_from IDs, those IDs under Context From. It
// never shows the target agent ID or group.
func (b *contentBuffer) renderFollowUpPromptBody(dd *delegationDisplayState, width int) []string {
	message := strings.TrimSpace(dd.promptText)
	if message == "" && len(dd.followUpFrom) == 0 {
		return nil
	}

	h2 := b.styles.AccentLine.Bold(true)
	var rows []string
	if message != "" {
		rows = append(rows, h2.Render("Message"))
		rows = append(rows, b.wrapStyledDelegationLines(message, width, b.styles.FgMute.Italic(true))...)
	}
	if len(dd.followUpFrom) > 0 {
		rows = append(rows, h2.Render("Context From"))
		rows = append(rows, b.wrapStyledDelegationLines(strings.Join(dd.followUpFrom, ", "), width, b.styles.FgMute.Italic(true))...)
	}

	// Apply viewport height cap if set (maxDelegationBodyLines > 0).
	if b.maxDelegationBodyLines > 0 && len(rows) > b.maxDelegationBodyLines {
		rows = rows[:b.maxDelegationBodyLines]
	}
	return rows
}

// renderDelegationBriefBody renders the expanded body of a structured delegation brief.
func (b *contentBuffer) renderDelegationBriefBody(dd *delegationDisplayState, width int) []string {
	if dd.briefObjective == "" {
		return nil
	}

	var rows []string
	h2 := b.styles.AccentLine.Bold(true)

	// Objective (always present if we got here)
	if dd.briefObjective != "" {
		rows = append(rows, h2.Render("Objective"))
		objLines := b.wrapStyledDelegationLines(dd.briefObjective, width, b.styles.FgMute.Italic(true))
		rows = append(rows, objLines...)
	}

	// Context From
	if len(dd.briefContextFrom) > 0 {
		rows = append(rows, h2.Render("Context From"))
		fromLines := b.wrapStyledDelegationLines(strings.Join(dd.briefContextFrom, ", "), width, b.styles.FgMute.Italic(true))
		rows = append(rows, fromLines...)
	}

	// Worktree From
	if dd.briefWorktreeFrom != "" {
		rows = append(rows, h2.Render("Worktree From"))
		rows = append(rows, b.wrapStyledDelegationLines(dd.briefWorktreeFrom, width, b.styles.FgMute.Italic(true))...)
	}

	// Context
	if dd.briefContext != "" {
		rows = append(rows, h2.Render("Context"))
		ctxLines := b.wrapStyledDelegationLines(dd.briefContext, width, b.styles.FgMute.Italic(true))
		rows = append(rows, ctxLines...)
	}

	// Deliverable
	if dd.briefDeliverable != "" {
		rows = append(rows, h2.Render("Deliverable"))
		delLines := b.wrapStyledDelegationLines(dd.briefDeliverable, width, b.styles.FgMute.Italic(true))
		rows = append(rows, delLines...)
	}

	// Constraints
	if len(dd.briefConstraints) > 0 {
		rows = append(rows, h2.Render("Constraints"))
		rows = append(rows, b.renderBulletList(dd.briefConstraints, width, b.styles.FgMute)...)
	}

	// Success criteria
	if len(dd.briefSuccessCriteria) > 0 {
		rows = append(rows, h2.Render("Success criteria"))
		rows = append(rows, b.renderBulletList(dd.briefSuccessCriteria, width, b.styles.FgMute)...)
	}

	// Checks
	if len(dd.briefChecks) > 0 {
		rows = append(rows, h2.Render("Checks"))
		rows = append(rows, b.renderBulletList(dd.briefChecks, width, b.styles.FgMute)...)
	}

	if len(rows) == 0 {
		return nil
	}

	// Apply viewport height cap if set (maxDelegationBodyLines > 0).
	if b.maxDelegationBodyLines > 0 && len(rows) > b.maxDelegationBodyLines {
		rows = rows[:b.maxDelegationBodyLines]
	}
	return rows
}
