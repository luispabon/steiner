package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/filesearch"
	"github.com/luispabon/steiner/internal/fuzzymatch"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// filePickerOverlay is the composer-driven @ file picker. Its query mirrors the
// composer's @token; candidates are the matches of the last search the model
// dispatched, so the overlay itself never walks or filters the tree.
type filePickerOverlay struct {
	OverlayShell
	// root is the resolved index root the shown results and paths belong to.
	root string
	// query is the query the user typed, including edits still in flight.
	query string
	// resultsQuery, resultsGen and resultsRoot describe the snapshot the shown
	// candidates were matched against.
	resultsQuery string
	resultsGen   int64
	resultsRoot  string
	// indexErr is the short index error marker shown in the status.
	indexErr string
	// typedQuery is the query to restore when a preview is cancelled.
	typedQuery string
	// previewing is set while the composer token shows the highlighted path.
	previewing bool
	// tokenStart and tokenLen locate the previewed @token in composer runes.
	tokenStart   int
	tokenLen     int
	candidates   []string
	total        int
	indexed      int
	scanning     bool
	truncated    bool
	selection    int
	scrollOffset int
	styles       *theme.Styles
}

func newFilePickerOverlay(styles *theme.Styles) filePickerOverlay {
	return filePickerOverlay{styles: styles}
}

// Open resets the picker for root. The caller seeds the index state with
// applyIndex and the matches with applyResults; nothing is walked here.
func (f filePickerOverlay) Open(root string) filePickerOverlay {
	f.OverlayShell = f.openShell()
	f.root = root
	f.query = ""
	f.resultsQuery = ""
	f.resultsGen = 0
	f.resultsRoot = ""
	f.indexErr = ""
	f.typedQuery = ""
	f.previewing = false
	f.tokenStart = 0
	f.tokenLen = 0
	f.candidates = nil
	f.total = 0
	f.indexed = 0
	f.scanning = false
	f.truncated = false
	f.selection = 0
	f.scrollOffset = 0
	return f
}

func (f filePickerOverlay) Close() filePickerOverlay {
	f.OverlayShell = f.closeShell()
	return f
}

// applyIndex records the index snapshot the picker searches. The shown rows
// stay until the matching search returns, so a growing snapshot never blanks
// the list.
func (f filePickerOverlay) applyIndex(snap filesearch.Snapshot) filePickerOverlay {
	f.indexed = len(snap.Items)
	f.scanning = snap.Scanning
	f.truncated = snap.Truncated
	f.indexErr = ""
	if snap.Err != nil {
		f.indexErr = "index error"
	}
	return f
}

// applySearchResult shows result and records the query, snapshot generation and
// root it belongs to, so a later accept can tell whether the rows are current.
func (f filePickerOverlay) applySearchResult(result filesearch.Result, root string, paths []string) filePickerOverlay {
	f.resultsGen = int64(result.Gen)
	f.resultsRoot = root
	return f.applyResults(result.Query, paths, result.Total)
}

// applyResults replaces the shown rows with the matches of query, keeping the
// previously highlighted path selected while it is still present.
func (f filePickerOverlay) applyResults(query string, paths []string, total int) filePickerOverlay {
	keep := f.highlightedPath()
	f.resultsQuery = query
	f.candidates = paths
	f.total = total
	f.selection = 0
	if idx := slices.Index(paths, keep); idx >= 0 {
		f.selection = idx
	}
	f.scrollOffset = 0
	scrollSearchPickerIntoView(&f.selection, &f.scrollOffset)
	return f
}

// highlightedPath returns the path the picker would accept.
func (f filePickerOverlay) highlightedPath() string {
	if f.selection < 0 || f.selection >= len(f.candidates) {
		return ""
	}
	return f.candidates[f.selection]
}

// displayQuery is the query shown in the header: the typed query while a
// preview holds the token, the live query otherwise.
func (f filePickerOverlay) displayQuery() string {
	if f.previewing {
		return f.typedQuery
	}
	return f.query
}

// statusText is the right-aligned header status: matches/indexed, plus the
// scanning and truncation markers.
func (f filePickerOverlay) statusText() string {
	status := fmt.Sprintf("%d/%d", f.total, f.indexed)
	if f.scanning {
		status += " indexing…"
	}
	if f.truncated {
		status += " (truncated)"
	}
	if f.indexErr != "" {
		status += " " + f.indexErr
	}
	return f.styles.FgMute.Render(status)
}

func (f filePickerOverlay) View() string {
	if !f.IsOpen() {
		return ""
	}

	innerWidth := f.filePickerInnerWidth()
	const selectionPrefix = "> "
	const idlePrefix = "  "

	prefix := f.styles.Accent.Render("@")
	queryDisplay := f.displayQuery()
	if queryDisplay == "" {
		queryDisplay = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render("search files…")
	}
	headerLine := renderRightAlignedRow(innerWidth, prefix+" "+queryDisplay, f.statusText())
	divider := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render(strings.Repeat("─", innerWidth))

	lines := []string{headerLine, divider}

	dirStyle := f.styles.Accent
	fileStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))

	for i := f.scrollOffset; i < min(f.scrollOffset+maxDisplay, len(f.candidates)); i++ {
		entry := f.candidates[i]
		// Only visible rows need match offsets, and Positions re-runs the
		// matcher for this one path.
		matched := fuzzymatch.Positions(entry, f.resultsQuery)
		var row string
		if strings.HasSuffix(entry, "/") {
			row = renderMatchedText(entry, matched, dirStyle, f.styles.AccentColor)
		} else {
			row = renderMatchedText(entry, matched, fileStyle, f.styles.AccentColor)
		}
		if i == f.selection {
			lines = append(lines, f.styles.PaletteItemActive.
				Width(innerWidth).
				MaxWidth(innerWidth).
				Render(f.styles.Accent.Render(selectionPrefix)+row))
		} else {
			lines = append(lines, lipgloss.NewStyle().
				Width(innerWidth).
				MaxWidth(innerWidth).
				Render(idlePrefix+row))
		}
	}

	if len(f.candidates) > f.scrollOffset+maxDisplay {
		lines = append(lines, renderMoreFooter(len(f.candidates)-(f.scrollOffset+maxDisplay)))
	}

	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	rendered := f.styles.PaletteOverlay.Width(innerWidth+4).Padding(1, 1).Render(body)
	// WithBg is required: nested lipgloss renders emit ANSI resets that clear
	// cell backgrounds in transparent terminals; the box Background() does not
	// re-apply after resets inside the body.
	return theme.WithBg(rendered, theme.BgElev)
}

func (f filePickerOverlay) filePickerInnerWidth() int {
	const maxOverlayInner = 90
	inner := f.InnerWidth()
	if inner > maxOverlayInner {
		inner = maxOverlayInner
	}
	if inner < 40 {
		inner = 40
	}
	return inner
}

// renderRightAlignedRow lays left and right out on one innerWidth-wide line with
// right flushed right and at least one space between them.
func renderRightAlignedRow(innerWidth int, left, right string) string {
	gap := max(innerWidth-lipgloss.Width(left)-lipgloss.Width(right), 1)
	return lipgloss.NewStyle().Width(innerWidth).Render(left + strings.Repeat(" ", gap) + right)
}

// renderMoreFooter returns the muted "and N more" line shown under a picker
// whose candidates overflow its visible window.
func renderMoreFooter(remaining int) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render(fmt.Sprintf("… and %d more", remaining))
}
