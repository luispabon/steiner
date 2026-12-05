package config

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// cliSetPathErrorCategory names a CLI assignment syntax failure. It is a fixed
// label so callers can report the failure without echoing the raw argument,
// whose right-hand side may be a credential.
type cliSetPathErrorCategory string

const (
	cliSetErrEmptySegment      cliSetPathErrorCategory = "empty path segment"
	cliSetErrMissingEquals     cliSetPathErrorCategory = "missing '='"
	cliSetErrInvalidSegment    cliSetPathErrorCategory = "invalid character in path segment"
	cliSetErrUnterminatedQuote cliSetPathErrorCategory = "unterminated quoted path segment"
	cliSetErrInvalidQuote      cliSetPathErrorCategory = "invalid quoted path segment"
	cliSetErrTrailingText      cliSetPathErrorCategory = "text after quoted path segment"
)

// cliSetPathError reports a CLI assignment syntax failure. It carries only the
// failure category: a malformed argument may be a secret pasted without its
// '=', which the parser cannot tell apart from a path, so no parsed segment is
// echoed either.
type cliSetPathError struct {
	category cliSetPathErrorCategory
}

func (e *cliSetPathError) Error() string {
	return "invalid assignment: " + string(e.category)
}

func newCLISetPathError(category cliSetPathErrorCategory) *cliSetPathError {
	return &cliSetPathError{category: category}
}

// parseCLISetPath splits a CLI assignment of the form
// path.to.key=value into its dotted key segments and the verbatim right-hand
// side. A segment is either unquoted or a complete double-quoted Go string
// literal (per strconv.Unquote); a quoted segment must be followed directly by
// '.' or '='. Unquoted segments cannot be empty or contain quotes, brackets,
// whitespace, or non-graphic runes. Dots separate segments, the first unquoted
// '=' ends the path, and everything after it is returned unchanged, so no
// indexing, comma splitting, or expansion is applied to either side. A syntax
// error reports only its category, never the parsed segments.
func parseCLISetPath(raw string) ([]string, string, error) {
	segs := make([]string, 0, 4)
	i := 0
	for {
		if i < len(raw) && raw[i] == '"' {
			seg, next, err := scanCLISetQuoted(raw, i)
			if err != nil {
				return nil, "", err
			}
			segs = append(segs, seg)
			i = next
			if i < len(raw) && raw[i] != '=' && raw[i] != '.' {
				return nil, "", newCLISetPathError(cliSetErrTrailingText)
			}
		} else {
			start := i
			for i < len(raw) && raw[i] != '.' && raw[i] != '=' {
				r, size := utf8.DecodeRuneInString(raw[i:])
				if !cliSetBareRuneAllowed(r, size) {
					return nil, "", newCLISetPathError(cliSetErrInvalidSegment)
				}
				i += size
			}
			if i == start {
				return nil, "", newCLISetPathError(cliSetErrEmptySegment)
			}
			segs = append(segs, raw[start:i])
		}

		if i == len(raw) {
			return nil, "", newCLISetPathError(cliSetErrMissingEquals)
		}
		if raw[i] == '=' {
			return segs, raw[i+1:], nil
		}
		i++ // skip the segment separator
	}
}

// scanCLISetQuoted unquotes the double-quoted segment starting at raw[start]
// and returns it with the index just past the closing quote. The literal must
// be valid UTF-8: strconv.Unquote rewrites invalid bytes as U+FFFD, which would
// merge distinct raw keys.
func scanCLISetQuoted(raw string, start int) (string, int, error) {
	i := start + 1
	for i < len(raw) {
		switch raw[i] {
		case '\\':
			i += 2
			continue
		case '"':
			literal := raw[start : i+1]
			if !utf8.ValidString(literal) {
				return "", 0, newCLISetPathError(cliSetErrInvalidQuote)
			}
			seg, err := strconv.Unquote(literal)
			if err != nil {
				return "", 0, newCLISetPathError(cliSetErrInvalidQuote)
			}
			return seg, i + 1, nil
		}
		i++
	}
	return "", 0, newCLISetPathError(cliSetErrUnterminatedQuote)
}

func cliSetBareRuneAllowed(r rune, size int) bool {
	if r == utf8.RuneError && size == 1 {
		return false
	}
	if r == '"' || r == '\'' || r == '[' || r == ']' {
		return false
	}
	return unicode.IsGraphic(r) && !unicode.IsSpace(r)
}

// renderCLISetPath joins segs into a dotted path. A segment is quoted with
// strconv.Quote when it is empty or contains '.', '=', brackets, quotes,
// whitespace, or a non-graphic rune, so the result parses back to segs and a
// hostile key cannot be mistaken for a separator.
func renderCLISetPath(segs []string) string {
	parts := make([]string, len(segs))
	for i, seg := range segs {
		if cliSetSegNeedsQuote(seg) {
			parts[i] = strconv.Quote(seg)
			continue
		}
		parts[i] = seg
	}
	return strings.Join(parts, ".")
}

func cliSetSegNeedsQuote(seg string) bool {
	if seg == "" || !utf8.ValidString(seg) {
		return true
	}
	if strings.ContainsAny(seg, ".=[]\"'") {
		return true
	}
	for _, r := range seg {
		if unicode.IsSpace(r) || !unicode.IsGraphic(r) {
			return true
		}
	}
	return false
}
