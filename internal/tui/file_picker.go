package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

type filePickerOverlay struct {
	OverlayShell
	root         string
	query        string
	allEntries   []string
	candidates   []string
	matchIndexes [][]int
	selection    int
	scrollOffset int
	styles       *theme.Styles
}

func newFilePickerOverlay(styles *theme.Styles) filePickerOverlay {
	return filePickerOverlay{styles: styles}
}

func (f filePickerOverlay) Open(root string) filePickerOverlay {
	f.OverlayShell = f.openShell()
	f.root = root
	f.query = ""
	f.selection = 0
	f.scrollOffset = 0
	f.allEntries = nil
	f.candidates = nil
	f.matchIndexes = nil

	entries, err := walkDirEntries(root)
	if err != nil {
		f.allEntries = nil
	} else {
		f.allEntries = entries
	}

	f.candidates = append([]string(nil), f.allEntries...)
	f.matchIndexes = make([][]int, len(f.candidates))
	return f
}

func (f filePickerOverlay) Close() filePickerOverlay {
	f.OverlayShell = f.closeShell()
	return f
}

func (f *filePickerOverlay) syncQuery(query string) {
	f.query = query
	f.filter()
}

// Update handles the keys the model routes here (esc and navigation) for the
// composer-driven file picker. Its query mirrors the composer's @token, so
// typing and backspace go to the composer and arrive through syncQuery.
func (f filePickerOverlay) Update(msg tea.Msg) (filePickerOverlay, tea.Cmd) {
	if !f.IsOpen() {
		return f, nil
	}
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return f, nil
	}
	switch keyMsg.Code {
	case tea.KeyEsc:
		return f.Close(), nil
	case tea.KeyUp:
		moveSearchPickerSelection(&f.selection, &f.scrollOffset, len(f.candidates), -1)
	case tea.KeyDown:
		moveSearchPickerSelection(&f.selection, &f.scrollOffset, len(f.candidates), 1)
	case tea.KeyBackspace:
		if runes := []rune(f.query); len(runes) > 0 {
			f.query = string(runes[:len(runes)-1])
			f.filter()
		}
	default:
		if keyMsg.Text != "" {
			f.query += keyMsg.Text
			f.filter()
		}
	}
	return f, nil
}

func (f *filePickerOverlay) filter() {
	f.scrollOffset = 0
	f.selection = 0
	f.candidates, f.matchIndexes = fuzzyMatchStrings(f.allEntries, f.query)
}

func (f filePickerOverlay) View() string {
	if !f.IsOpen() {
		return ""
	}

	innerWidth := f.filePickerInnerWidth()
	const selectionPrefix = "> "
	const idlePrefix = "  "

	prefix := f.styles.Accent.Render("@")
	queryDisplay := f.query
	if queryDisplay == "" {
		if len(f.candidates) > 0 {
			queryDisplay = f.styles.Accent.Render(f.candidates[f.selection])
		} else {
			queryDisplay = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render("search files…")
		}
	}
	headerLine := lipgloss.NewStyle().Width(innerWidth).Render(prefix + " " + queryDisplay)
	divider := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render(strings.Repeat("─", innerWidth))

	lines := []string{headerLine, divider}

	dirStyle := f.styles.Accent
	fileStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))

	for i := f.scrollOffset; i < min(f.scrollOffset+maxDisplay, len(f.candidates)); i++ {
		entry := f.candidates[i]
		matchedIndexes := []int(nil)
		if i < len(f.matchIndexes) {
			matchedIndexes = f.matchIndexes[i]
		}
		var row string
		if strings.HasSuffix(entry, "/") {
			row = renderMatchedText(entry, matchedIndexes, dirStyle, f.styles.AccentColor)
		} else {
			row = renderMatchedText(entry, matchedIndexes, fileStyle, f.styles.AccentColor)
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

// renderMoreFooter returns the muted "and N more" line shown under a picker
// whose candidates overflow its visible window.
func renderMoreFooter(remaining int) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render(fmt.Sprintf("… and %d more", remaining))
}
