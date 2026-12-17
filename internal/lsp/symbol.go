package lsp

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf16"
)

// resolveSymbolPosition finds a symbol within a file and returns its absolute path and 1-based position.
// - If line >= 1, searches only that line; line beyond the file's line count is an error.
// - If line < 1, scans the entire file; multiple matches are an error (unless all on one line, then leftmost wins).
// - Identifier-boundary matching ensures "Foo" won't match inside "FooBar" but will match after ".".
// - Returns the resolved absolute file path, the 1-based line and column, or an error if resolution fails.
func resolveSymbolPosition(workspace, file, symbol string, line int) (resolvedFile string, resolvedLine, resolvedCol int, err error) {
	if symbol == "" {
		return "", 0, 0, errors.New("symbol is required")
	}

	absPath, err := absWorkspacePath(workspace, file)
	if err != nil {
		return "", 0, 0, err
	}

	content, err := os.ReadFile(absPath)
	if err != nil {
		return "", 0, 0, fmt.Errorf("read file: %w", err)
	}

	// Split on \n, trimming trailing \r per line to handle CRLF line endings.
	lines := strings.Split(string(content), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}

	if line >= 1 {
		// Search only the specified line.
		if line > len(lines) {
			return "", 0, 0, fmt.Errorf("line %d is out of range (file has %d lines)", line, len(lines))
		}

		lineIdx := line - 1 // Convert to 0-based
		col := findLeftmostMatch(lines[lineIdx], symbol)
		if col < 0 {
			return "", 0, 0, fmt.Errorf("symbol %q not found on line %d; line reads: %s", symbol, line, lines[lineIdx])
		}
		return absPath, line, col + 1, nil // +1 for 1-based column
	}

	// Scan the entire file for matches.
	matches := findSymbolMatches(lines, symbol)

	if len(matches) == 0 {
		return "", 0, 0, fmt.Errorf("symbol %q not found in %s", symbol, makeRelative(workspace, absPath))
	}

	if len(matches) == 1 {
		mt := matches[0]
		return absPath, mt.line + 1, mt.col + 1, nil // +1 for 1-based
	}

	return "", 0, 0, ambiguousSymbolError(symbol, matches)
}

// symbolMatch records one identifier-boundary match as a 0-based line index and
// a 0-based UTF-16 column.
type symbolMatch struct {
	line int
	col  int
}

// findSymbolMatches returns every line of lines holding symbol, in line order.
func findSymbolMatches(lines []string, symbol string) []symbolMatch {
	var matches []symbolMatch
	for lineIdx, lineText := range lines {
		if col := findLeftmostMatch(lineText, symbol); col >= 0 {
			matches = append(matches, symbolMatch{line: lineIdx, col: col})
		}
	}
	return matches
}

// ambiguousSymbolError builds the multiple-match error, listing at most 20 lines.
func ambiguousSymbolError(symbol string, matches []symbolMatch) error {
	const maxListedLines = 20
	lineNums := make([]string, 0, len(matches))
	for i, mt := range matches {
		if i >= maxListedLines {
			remaining := len(matches) - maxListedLines
			lineNums = append(lineNums, fmt.Sprintf("... and %d more", remaining))
			break
		}
		lineNums = append(lineNums, fmt.Sprintf("%d", mt.line+1))
	}
	return fmt.Errorf("symbol %q found on lines %s — narrow with the line parameter", symbol, strings.Join(lineNums, ", "))
}

// findLeftmostMatch searches line for symbol at identifier boundaries, returning
// the 0-based column (in UTF-16 code units, the LSP default position encoding) of the leftmost match, or -1 if not found or no match is at a boundary.
// A match at column i is valid if the character before index i (if any) and the character
// after the match (if any) are not identifier characters.
func findLeftmostMatch(line, symbol string) int {
	if symbol == "" {
		return -1
	}

	runes := []rune(line)
	symbolRunes := []rune(symbol)
	symbolLen := len(symbolRunes)

	for i := 0; i <= len(runes)-symbolLen; i++ {
		// Check if the substring starting at i matches the symbol.
		match := true
		for j := 0; j < symbolLen; j++ {
			if runes[i+j] != symbolRunes[j] {
				match = false
				break
			}
		}

		if !match {
			continue
		}

		// Check boundary before.
		if i > 0 && isIdentifierChar(runes[i-1]) {
			continue
		}

		// Check boundary after.
		afterIdx := i + symbolLen
		if afterIdx < len(runes) && isIdentifierChar(runes[afterIdx]) {
			continue
		}

		return len(utf16.Encode(runes[:i]))
	}

	return -1
}

// isIdentifierChar reports whether r is a valid identifier character: [A-Za-z0-9_].
func isIdentifierChar(r rune) bool {
	return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_'
}
