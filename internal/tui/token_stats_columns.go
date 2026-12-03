package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// tokenStatsDocumentMargin is the horizontal margin glamour's dark style
	// sheet puts around a report body: one indent column plus a matching right
	// gutter.
	tokenStatsDocumentMargin = 2
	// tokenStatsCellPadding is the horizontal padding glamour puts around every
	// table cell: one column on each side.
	tokenStatsCellPadding = 2
)

// tokenStatsTableLimit returns the width glamour allots a markdown table in a
// report rendered at reportWidth: the wrap width renderMarkdownBlock asks for,
// less the document margin on both sides. A table whose contents fit the limit
// renders whole; a wider one is shrunk cell by cell.
func tokenStatsTableLimit(reportWidth int) int {
	return max(0, reportWidth-markdownRenderPadding-2*tokenStatsDocumentMargin)
}

// tokenStatsColumn describes one table column.
type tokenStatsColumn struct {
	header string
	right  bool
	// flex marks the Model column: its cells are shortened with an ellipsis
	// when the columns need more room than the report has.
	flex bool
}

// tokenStatsRow is one table row: plain-text cells in column order. bold
// renders the first cell as markdown strong text, which the Total row uses.
type tokenStatsRow struct {
	cells []string
	bold  bool
}

// tokenStatsTable is one table: its column list and its rows.
type tokenStatsTable struct {
	columns []tokenStatsColumn
	rows    []tokenStatsRow
}

// tokenStatsPlan is the Model cell width one report renders all of its tables
// with. A zero modelWidth leaves Model cells whole.
type tokenStatsPlan struct {
	modelWidth int
}

// cell returns one cell's rendered text, shortened when a Model cell needs more
// room than the plan gives it.
func (p tokenStatsPlan) cell(column tokenStatsColumn, value string) string {
	if p.modelWidth <= 0 || !column.flex {
		return value
	}
	return ansi.Truncate(value, p.modelWidth, "…")
}

// planTokenStatsTables returns the plan that fits every table into limit, the
// printed width of the cell contents plus one padding column on each side and
// one separator between columns. When the columns overflow, Model cells are
// shortened to the room the other columns leave so Cost keeps its place; below
// the width those other columns need, the tables still overflow and glamour
// shrinks them.
func planTokenStatsTables(tables []tokenStatsTable, limit int) tokenStatsPlan {
	width, fixedWidth := tokenStatsTablesFit(tables, tokenStatsPlan{})
	if width <= limit {
		return tokenStatsPlan{}
	}
	return tokenStatsPlan{modelWidth: max(1, limit-fixedWidth)}
}

// tokenStatsTablesFit returns the printed width of the widest table for the
// plan's columns, and, over the tables that have a Model column, the widest of
// them with that column's content left out. Tables without a Model column (the
// by-source one) do not bound the Model cell width: shortening it cannot make
// them fit.
func tokenStatsTablesFit(tables []tokenStatsTable, plan tokenStatsPlan) (width, fixedWidth int) {
	for _, table := range tables {
		tableWidth, tableFixedWidth := tokenStatsTableFit(table, plan)
		width = max(width, tableWidth)
		if table.flexible() {
			fixedWidth = max(fixedWidth, tableFixedWidth)
		}
	}
	return width, fixedWidth
}

// flexible reports whether the table has the Model column the plan can
// shorten.
func (t tokenStatsTable) flexible() bool {
	for _, column := range t.columns {
		if column.flex {
			return true
		}
	}
	return false
}

// tokenStatsTableFit returns one table's printed width and the width it takes
// without its Model column's content.
func tokenStatsTableFit(table tokenStatsTable, plan tokenStatsPlan) (width, fixedWidth int) {
	if len(table.columns) == 0 {
		return 0, 0
	}
	chrome := tokenStatsCellPadding*len(table.columns) + len(table.columns) - 1
	width, fixedWidth = chrome, chrome
	for j, column := range table.columns {
		content := lipgloss.Width(column.header)
		for _, row := range table.rows {
			content = max(content, lipgloss.Width(row.cells[j]))
		}
		if plan.modelWidth > 0 && column.flex {
			content = min(content, plan.modelWidth)
		}
		width += content
		if !column.flex {
			fixedWidth += content
		}
	}
	return width, fixedWidth
}

// writeTokenStatsTable writes one markdown table with the plan's Model width.
func writeTokenStatsTable(sb *strings.Builder, table tokenStatsTable, plan tokenStatsPlan) {
	headers := make([]string, len(table.columns))
	alignments := make([]string, len(table.columns))
	for i, column := range table.columns {
		headers[i] = plan.cell(column, column.header)
		alignments[i] = "---"
		if column.right {
			alignments[i] = "---:"
		}
	}
	writeTokenStatsCells(sb, headers, false)
	// The alignment line carries no cell padding, matching the compact
	// separator row glamour expects.
	sb.WriteString("|" + strings.Join(alignments, "|") + "|\n")
	for _, row := range table.rows {
		cells := make([]string, len(table.columns))
		for i, column := range table.columns {
			cells[i] = plan.cell(column, row.cells[i])
		}
		writeTokenStatsCells(sb, cells, row.bold)
	}
}

// writeTokenStatsCells writes one markdown table line.
func writeTokenStatsCells(sb *strings.Builder, cells []string, boldFirst bool) {
	sb.WriteString("|")
	for i, cell := range cells {
		sb.WriteString(" ")
		if i == 0 && boldFirst {
			sb.WriteString("**")
			sb.WriteString(cell)
			sb.WriteString("**")
		} else {
			sb.WriteString(cell)
		}
		sb.WriteString(" |")
	}
	sb.WriteString("\n")
}
