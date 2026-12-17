package delegation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type scriptFailClass struct {
	name   string
	groups [][]string
}

// TestMutateFailClassesSync pins mutateFailClasses to the FAIL_CLASSES table in
// scripts/mutate-session-stats.mjs so either side drifting fails the test.
func TestMutateFailClassesSync(t *testing.T) {
	t.Parallel()
	root := moduleRootForTest(t)
	scriptPath := filepath.Join(root, "scripts", "mutate-session-stats.mjs")
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read %s: %v", scriptPath, err)
	}
	scriptClasses, err := parseScriptFailClasses(string(data))
	if err != nil {
		t.Fatalf("parse FAIL_CLASSES from %s: %v", scriptPath, err)
	}
	if len(scriptClasses) == 0 {
		t.Fatal("parsed no FAIL_CLASSES entries")
	}
	if len(scriptClasses) != len(mutateFailClasses) {
		t.Errorf("FAIL_CLASSES entries = %d, mutateFailClasses = %d", len(scriptClasses), len(mutateFailClasses))
	}
	for i := 0; i < len(scriptClasses) && i < len(mutateFailClasses); i++ {
		sc := scriptClasses[i]
		gc := mutateFailClasses[i]
		if sc.name != gc.name {
			t.Errorf("class %d name = %q, script has %q", i, gc.name, sc.name)
		}
		if len(sc.groups) != len(gc.groups) {
			t.Errorf("class %q groups = %d, script has %d: %v", gc.name, len(gc.groups), len(sc.groups), sc.groups)
			continue
		}
		for j := range sc.groups {
			if !slices.Equal(gc.groups[j], sc.groups[j]) {
				t.Errorf("class %q group %d literals = %q, script has %q", gc.name, j, gc.groups[j], sc.groups[j])
			}
		}
	}
}

func moduleRootForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("get workdir: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("module root (go.mod) not found")
		}
		dir = parent
	}
}

// parseScriptFailClasses accepts the script's current shape: an array of
// [name, arrow] entries whose arrow body is s.includes("...") terms joined by
// && and ||. Anything else returns an error instead of guessing.
func parseScriptFailClasses(source string) ([]scriptFailClass, error) {
	const marker = "const FAIL_CLASSES = ["
	start := strings.Index(source, marker)
	if start < 0 {
		return nil, errors.New("const FAIL_CLASSES = [ not found")
	}
	body, _, err := extractBracketBlock(source, start+len(marker)-1)
	if err != nil {
		return nil, err
	}
	entries, err := parseEntryBlocks(body)
	if err != nil {
		return nil, err
	}
	classes := make([]scriptFailClass, 0, len(entries))
	for _, entry := range entries {
		class, err := parseScriptEntry(entry)
		if err != nil {
			return nil, err
		}
		classes = append(classes, class)
	}
	return classes, nil
}

func extractBracketBlock(source string, openIdx int) (string, int, error) {
	if openIdx < 0 || openIdx >= len(source) || source[openIdx] != '[' {
		return "", 0, fmt.Errorf("expected '[' at offset %d", openIdx)
	}
	depth := 0
	quote := byte(0)
	escaped := false
	for i := openIdx; i < len(source); i++ {
		c := source[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '/':
			if i+1 < len(source) {
				switch source[i+1] {
				case '/':
					for i++; i < len(source) && source[i] != '\n'; i++ {
					}
					continue
				case '*':
					end := strings.Index(source[i+2:], "*/")
					if end < 0 {
						return "", 0, errors.New("unterminated block comment")
					}
					i += end + 3
					continue
				}
			}
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return source[openIdx+1 : i], i + 1, nil
			}
		}
	}
	return "", 0, errors.New("unterminated '[' block")
}

func parseEntryBlocks(body string) ([]string, error) {
	var entries []string
	for i := 0; i < len(body); {
		for i < len(body) && strings.ContainsRune(" \t\r\n,", rune(body[i])) {
			i++
		}
		if i >= len(body) {
			break
		}
		if body[i] != '[' {
			return nil, fmt.Errorf("expected '[' at offset %d: %q", i, snippet(body, i))
		}
		inner, next, err := extractBracketBlock(body, i)
		if err != nil {
			return nil, err
		}
		entries = append(entries, inner)
		i = next
	}
	return entries, nil
}

func snippet(s string, at int) string {
	end := min(len(s), at+24)
	return s[at:end]
}

func parseScriptEntry(entry string) (scriptFailClass, error) {
	entry = strings.TrimSpace(entry)
	name, rest, err := consumeJSString(entry)
	if err != nil {
		return scriptFailClass{}, fmt.Errorf("class name: %w", err)
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, ",") {
		return scriptFailClass{}, fmt.Errorf("class %q: expected ',' after name", name)
	}
	expr := strings.TrimSpace(rest[1:])
	switch {
	case strings.HasPrefix(expr, "(s) =>"):
		expr = strings.TrimSpace(expr[len("(s) =>"):])
	case strings.HasPrefix(expr, "s =>"):
		expr = strings.TrimSpace(expr[len("s =>"):])
	default:
		return scriptFailClass{}, fmt.Errorf("class %q: unsupported match expression %q", name, expr)
	}
	groups, err := parseIncludeGroups(expr)
	if err != nil {
		return scriptFailClass{}, fmt.Errorf("class %q: %w", name, err)
	}
	return scriptFailClass{name: name, groups: groups}, nil
}

func consumeJSString(s string) (string, string, error) {
	if len(s) == 0 || (s[0] != '"' && s[0] != '\'') {
		return "", "", fmt.Errorf("expected quoted string, got %q", snippet(s, 0))
	}
	quote := s[0]
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			if i+1 >= len(s) {
				return "", "", errors.New("unterminated escape")
			}
			i++
			switch s[i] {
			case '\\', '\'', '"':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				return "", "", fmt.Errorf("unsupported escape \\%c", s[i])
			}
			continue
		}
		if c == quote {
			return b.String(), s[i+1:], nil
		}
		b.WriteByte(c)
	}
	return "", "", errors.New("unterminated string")
}

func parseIncludeGroups(expr string) ([][]string, error) {
	alternatives, err := splitTopLevel(expr, "||")
	if err != nil {
		return nil, err
	}
	groups := make([][]string, 0, len(alternatives))
	for _, alternative := range alternatives {
		terms, err := splitTopLevel(alternative, "&&")
		if err != nil {
			return nil, err
		}
		group := make([]string, 0, len(terms))
		for _, term := range terms {
			literal, err := parseIncludeTerm(term)
			if err != nil {
				return nil, err
			}
			group = append(group, literal)
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func parseIncludeTerm(term string) (string, error) {
	term = strings.TrimSpace(term)
	const prefix = "s.includes("
	if !strings.HasPrefix(term, prefix) || !strings.HasSuffix(term, ")") {
		return "", fmt.Errorf("unsupported match term %q", term)
	}
	arg := strings.TrimSpace(term[len(prefix) : len(term)-1])
	literal, rest, err := consumeJSString(arg)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(rest) != "" {
		return "", fmt.Errorf("unexpected trailing text in match term %q", term)
	}
	return literal, nil
}

func splitTopLevel(expr, op string) ([]string, error) {
	var parts []string
	start := 0
	depth := 0
	quote := byte(0)
	escaped := false
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced %q in %q", string(c), expr)
			}
		default:
			if depth == 0 && strings.HasPrefix(expr[i:], op) {
				parts = append(parts, strings.TrimSpace(expr[start:i]))
				i += len(op) - 1
				start = i + 1
			}
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated string")
	}
	if depth != 0 {
		return nil, fmt.Errorf("unbalanced parentheses in %q", expr)
	}
	parts = append(parts, strings.TrimSpace(expr[start:]))
	return parts, nil
}
