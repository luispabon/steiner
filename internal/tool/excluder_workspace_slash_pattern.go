package tool

import (
	"strings"

	"github.com/gobwas/glob"
)

// workspacePattern is a compiled slash pattern. It compiles into path segments
// and matches with a bounded segment walk that accepts a match of the entry or
// any ancestor prefix, so zero-directory "**/" handling neither expands
// combinations nor rescans prefixes.
type workspacePattern struct {
	segments []workspacePatternSegment
}

// workspacePatternSegment is one path segment of a compiled slash pattern. A
// globstar segment matches zero or more path segments. Any other segment matches
// one path segment, or several when it contains a separator or a "**" super
// wildcard that can span separators (a brace alternative or character class
// containing a separator also qualifies). prefix is the literal text every
// match must start with, used to skip candidate spans cheaply.
type workspacePatternSegment struct {
	globstar bool
	multi    bool
	prefix   string
	matcher  glob.Glob
}

// matchesPrefix reports whether the pattern matches relSlash or any ancestor
// directory prefix of it. Spans are matched in place with substring offsets, so
// multi-segment tokens never join or allocate path fragments.
func (p workspacePattern) matchesPrefix(relSlash string) bool {
	if len(p.segments) == 0 || relSlash == "" {
		return false
	}
	offsets := componentOffsets(relSlash)
	count := len(offsets) - 1
	current := make([]bool, count+1)
	next := make([]bool, count+1)
	current[0] = true
	for _, segment := range p.segments {
		clear(next)
		if segment.globstar {
			propagateGlobstar(current, next)
		} else {
			advanceSegment(current, next, segment, relSlash, offsets)
		}
		current, next = next, current
	}
	// Any reachable component boundary is a directory prefix the pattern
	// matched, which excludes the entry beneath it.
	for _, reachable := range current {
		if reachable {
			return true
		}
	}
	return false
}

// propagateGlobstar marks every boundary reachable from a reachable one.
func propagateGlobstar(current, next []bool) {
	reachable := false
	for i := range next {
		reachable = reachable || current[i]
		next[i] = reachable
	}
}

// advanceSegment moves reachable boundaries across one non-globstar segment.
// Single-segment tokens test one component. Multi-segment tokens test every
// candidate end from each reachable start, so their worst case is O(depth²)
// matcher calls over the path; the scan itself does not allocate.
func advanceSegment(current, next []bool, segment workspacePatternSegment, relSlash string, offsets []int) {
	count := len(offsets) - 1
	for start := 0; start < count; start++ {
		if !current[start] {
			continue
		}
		from := offsets[start]
		if !strings.HasPrefix(relSlash[from:], segment.prefix) {
			continue
		}
		if segment.multi {
			for end := start + 1; end <= count; end++ {
				if segment.matcher.Match(relSlash[from : offsets[end]-1]) {
					next[end] = true
				}
			}
			continue
		}
		if segment.matcher.Match(relSlash[from : offsets[start+1]-1]) {
			next[start+1] = true
		}
	}
}

// componentOffsets returns the byte offsets of component starts in relSlash plus
// a sentinel one past the end. Component i spans
// relSlash[offsets[i]:offsets[i+1]-1], which excludes its separator.
func componentOffsets(relSlash string) []int {
	offsets := make([]int, 1, strings.Count(relSlash, "/")+2)
	for i := 0; i < len(relSlash); i++ {
		if relSlash[i] == '/' {
			offsets = append(offsets, i+1)
		}
	}
	return append(offsets, len(relSlash)+1)
}

// compileWorkspaceSlashPattern compiles one slash pattern, reporting false when
// the pattern is invalid. Only a segment that is exactly "**" is a globstar; a
// segment such as "a**" keeps its gobwas meaning and matches within one path
// segment.
func compileWorkspaceSlashPattern(pattern string) (workspacePattern, bool) {
	segments, ok := splitWorkspacePatternSegments(pattern)
	if !ok {
		return workspacePattern{}, false
	}
	compiled := make([]workspacePatternSegment, 0, len(segments))
	for _, segment := range segments {
		// A literal "." component names the current directory, so it can never
		// match a walked path component. Dropping it keeps patterns such as
		// "a/./b" usable; bracket, brace, and escaped forms are left alone.
		if segment == "." {
			continue
		}
		if segment == "**" {
			compiled = append(compiled, workspacePatternSegment{globstar: true})
			continue
		}
		// gobwas matches a negated character class against the separator too;
		// excluding it keeps classes from crossing path segment boundaries.
		matcher, err := glob.Compile(excludeSeparatorFromNegatedClasses(segment), '/')
		if err != nil {
			return workspacePattern{}, false
		}
		compiled = append(compiled, workspacePatternSegment{
			multi:   strings.Contains(segment, "/") || hasUnescapedDoubleStar(segment),
			prefix:  literalPatternPrefix(segment),
			matcher: matcher,
		})
	}
	if len(compiled) == 0 {
		return workspacePattern{}, false
	}
	return workspacePattern{segments: compiled}, true
}

// literalPatternPrefix returns the literal text a glob pattern starts with,
// stopping at the first wildcard or bracket/brace expression. Escapes are
// resolved because they match their literal character.
func literalPatternPrefix(pattern string) string {
	var prefix strings.Builder
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '\\':
			if i+1 < len(pattern) {
				i++
				prefix.WriteByte(pattern[i])
			}
		case '*', '?', '[', '{':
			return prefix.String()
		default:
			prefix.WriteByte(c)
		}
	}
	return prefix.String()
}

// hasUnescapedDoubleStar reports whether pattern contains a "**" super wildcard
// outside a bracket expression and not escaped by a backslash. Such a segment
// can match across path separators under gobwas semantics.
func hasUnescapedDoubleStar(pattern string) bool {
	escaped, inClass := false, false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case inClass:
			if c == ']' {
				inClass = false
			}
		case c == '[':
			inClass = true
		case c == '*' && i+1 < len(pattern) && pattern[i+1] == '*':
			return true
		}
	}
	return false
}

// excludeSeparatorFromNegatedClasses adds the separator to every negated
// character class, so a class such as "[!x]" cannot match a path separator
// although gobwas compiles classes without separator awareness.
func excludeSeparatorFromNegatedClasses(pattern string) string {
	var out strings.Builder
	out.Grow(len(pattern) + 4)
	escaped, inClass := false, false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case escaped:
			out.WriteByte(c)
			escaped = false
		case c == '\\':
			out.WriteByte(c)
			escaped = true
		case inClass:
			if c == ']' {
				inClass = false
			}
			out.WriteByte(c)
			if c == '!' && i > 0 && pattern[i-1] == '[' {
				out.WriteByte('/')
			}
		case c == '[':
			inClass = true
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

// splitWorkspacePatternSegments splits a slash pattern on separators outside
// bracket expressions and brace groups and not escaped by a backslash. It
// reports false when the split leaves an empty segment, which marks the pattern
// as malformed.
func splitWorkspacePatternSegments(pattern string) ([]string, bool) {
	var segments []string
	start := 0
	escaped, inClass := false, false
	braceDepth := 0
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case inClass:
			if c == ']' {
				inClass = false
			}
		case c == '[':
			inClass = true
		case c == '{':
			braceDepth++
		case c == '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case c == '/' && braceDepth == 0:
			segments = append(segments, pattern[start:i])
			start = i + 1
		}
	}
	segments = append(segments, pattern[start:])
	for _, segment := range segments {
		if segment == "" {
			return segments, false
		}
	}
	return segments, true
}

// normalizeWorkspacePattern normalises a configured pattern for workspace-
// relative matching: Windows separators and case are folded, leading "./" and
// "/" prefixes (which mark the workspace root) are dropped, and trailing
// separators are trimmed.
func normalizeWorkspacePattern(pattern string, windows bool) string {
	if windows {
		pattern = strings.ToLower(strings.ReplaceAll(pattern, "\\", "/"))
	}
	// Prefixes repeat: "/./docs" and "././docs" both mean "docs". Interior
	// "./" components are left untouched.
	for {
		switch {
		case strings.HasPrefix(pattern, "./"):
			pattern = pattern[2:]
		case strings.HasPrefix(pattern, "/"):
			pattern = pattern[1:]
		default:
			return trimTrailingPatternSeparators(pattern)
		}
	}
}

// trimTrailingPatternSeparators removes trailing separators that are not
// escaped, so "build/" and "docs/private/" match the same entries as their
// unadorned forms.
func trimTrailingPatternSeparators(pattern string) string {
	for len(pattern) > 0 && pattern[len(pattern)-1] == '/' {
		escaped := false
		for i := len(pattern) - 2; i >= 0 && pattern[i] == '\\'; i-- {
			escaped = !escaped
		}
		if escaped {
			break
		}
		pattern = pattern[:len(pattern)-1]
	}
	return pattern
}
