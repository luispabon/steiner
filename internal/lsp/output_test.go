package lsp

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/luispabon/steiner/internal/config"
)

func TestFormatLocationsEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := Result{
		Locations:  []Location{},
		Incomplete: false,
		Truncated:  false,
	}

	output := formatLocations("/workspace", res, cfg)
	if output != "" {
		t.Errorf("formatLocations empty result: got %q, want empty", output)
	}
}

func TestFormatLocationsIncompleteEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100, ReadyTimeout: config.MustDuration("5s")}
	res := Result{
		Locations:  []Location{},
		Incomplete: true,
		Truncated:  false,
	}

	output := formatLocations("/workspace", res, cfg)
	if !strings.Contains(output, "indexing had not finished") {
		t.Errorf("formatLocations incomplete: message missing indexing note: %q", output)
	}
	if !strings.Contains(output, "5s") {
		t.Errorf("formatLocations incomplete: message missing timeout value: %q", output)
	}
}

func TestFormatLocationsSingle(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := Result{
		Locations: []Location{
			{File: "/workspace/src/main.go", Line: 10, Column: 5},
		},
		Incomplete: false,
		Truncated:  false,
	}

	output := formatLocations("/workspace", res, cfg)
	wantRel := filepath.Join("src", "main.go") + ":10:5"
	if !strings.Contains(output, wantRel) {
		t.Errorf("formatLocations single: expected %s in %q", wantRel, output)
	}
	if strings.Contains(output, string(filepath.Separator)+"workspace"+string(filepath.Separator)) {
		t.Errorf("formatLocations single: path should be relative, got %q", output)
	}
}

func TestFormatLocationsTruncated(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 10}
	res := Result{
		Locations: []Location{
			{File: "/workspace/a.go", Line: 1, Column: 1},
		},
		Incomplete: false,
		Truncated:  true,
		Total:      42,
	}

	output := formatLocations("/workspace", res, cfg)
	if !strings.Contains(output, "... 41 more results omitted (max_results=10)") {
		t.Errorf("formatLocations truncated: expected exact omission note in %q", output)
	}
}

func TestFormatLocationsFallbackAbsolute(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := Result{
		Locations: []Location{
			{File: "/other/path/main.go", Line: 1, Column: 1},
		},
		Incomplete: false,
		Truncated:  false,
	}

	output := formatLocations("/workspace", res, cfg)
	if !strings.Contains(output, "/other/path/main.go") {
		t.Errorf("formatLocations fallback: expected absolute path in %q", output)
	}
}

func TestFormatHoverEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100, ReadyTimeout: config.MustDuration("5s")}
	res := HoverResult{
		Content:    HoverContent{Text: ""},
		Incomplete: false,
	}

	output := formatHover(res, cfg)
	if output != "" {
		t.Errorf("formatHover empty result: got %q, want empty", output)
	}
}

func TestFormatHoverIncompleteEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100, ReadyTimeout: config.MustDuration("5s")}
	res := HoverResult{
		Content:    HoverContent{Text: ""},
		Incomplete: true,
	}

	output := formatHover(res, cfg)
	if !strings.Contains(output, "indexing had not finished") {
		t.Errorf("formatHover incomplete: message missing indexing note: %q", output)
	}
	if !strings.Contains(output, "5s") {
		t.Errorf("formatHover incomplete: message missing timeout value: %q", output)
	}
}

func TestFormatHoverWithContent(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := HoverResult{
		Content:    HoverContent{Text: "This is hover content"},
		Incomplete: false,
	}

	output := formatHover(res, cfg)
	if !strings.Contains(output, "This is hover content") {
		t.Errorf("formatHover: expected content in %q", output)
	}
}

func TestFormatHoverTruncation(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	// Create content that exceeds maxHoverChars (4000 chars).
	longContent := strings.Repeat("a", 4500)
	res := HoverResult{
		Content:    HoverContent{Text: longContent},
		Incomplete: false,
	}

	output := formatHover(res, cfg)
	if !strings.Contains(output, "... truncated (500 chars omitted)") {
		t.Errorf("formatHover: expected truncation note in %q", output)
	}
	if len([]rune(output)) > 4000+200 { // account for truncation message
		t.Errorf("formatHover: output too long after truncation: %d chars", len([]rune(output)))
	}
}

func TestFormatHoverTruncationRuneBoundary(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	// Create content with multi-byte characters near the truncation boundary.
	// Create 5000 runes total (exceeds maxHoverChars=4000).
	prefix := "x"                       // 1 rune
	middleChar := "é"                   // 1 rune (multi-byte in UTF-8)
	suffix := strings.Repeat("y", 4998) // 4998 runes

	longContent := prefix + middleChar + suffix

	res := HoverResult{
		Content:    HoverContent{Text: longContent},
		Incomplete: false,
	}

	output := formatHover(res, cfg)

	// Verify that the output is valid UTF-8 and doesn't split multi-byte runes.
	if !isValidUTF8(output) {
		t.Error("formatHover: output contains invalid UTF-8")
	}

	// Verify truncation happened.
	if !strings.Contains(output, "... truncated") {
		t.Errorf("formatHover: expected truncation note in %q", output)
	}
}

// isValidUTF8 checks if a string is valid UTF-8.
func isValidUTF8(s string) bool {
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			return false
		}
		s = s[size:]
	}
	return true
}

func TestDiagnosticsOutputClean(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := DiagResult{
		Items:         []Diagnostic{},
		Truncated:     false,
		WindowExpired: false,
	}

	output := formatDiagnostics("/workspace", res, cfg)
	if !strings.Contains(output, "No diagnostics found.") {
		t.Errorf("formatDiagnostics clean: expected 'No diagnostics found.' in %q", output)
	}
	if strings.Contains(output, "collection window") {
		t.Errorf("formatDiagnostics clean: should not mention collection window, got %q", output)
	}
}

func TestDiagnosticsOutputProvisional(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := DiagResult{
		Items:         []Diagnostic{},
		Truncated:     false,
		WindowExpired: true,
	}

	output := formatDiagnostics("/workspace", res, cfg)
	if !strings.Contains(output, "collection window") {
		t.Errorf("formatDiagnostics provisional: expected 'collection window' phrase in %q", output)
	}
	if !strings.Contains(output, "state is unknown") {
		t.Errorf("formatDiagnostics provisional: expected 'state is unknown' in %q", output)
	}
	if strings.Contains(output, "No diagnostics found.") {
		t.Errorf("formatDiagnostics provisional: should not say 'No diagnostics found.', got %q", output)
	}
}

func TestDiagnosticsOutputDistinguishesCleanFromProvisional(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}

	cleanRes := DiagResult{
		Items:         []Diagnostic{},
		Truncated:     false,
		WindowExpired: false,
	}
	cleanOutput := formatDiagnostics("/workspace", cleanRes, cfg)

	provisionalRes := DiagResult{
		Items:         []Diagnostic{},
		Truncated:     false,
		WindowExpired: true,
	}
	provisionalOutput := formatDiagnostics("/workspace", provisionalRes, cfg)

	if cleanOutput == provisionalOutput {
		t.Errorf("clean and provisional outputs are identical: %q", cleanOutput)
	}

	if !strings.Contains(cleanOutput, "No diagnostics found.") {
		t.Errorf("clean output missing 'No diagnostics found.': %q", cleanOutput)
	}

	if !strings.Contains(provisionalOutput, "collection window") {
		t.Errorf("provisional output missing 'collection window': %q", provisionalOutput)
	}

	if strings.Contains(cleanOutput, "collection window") {
		t.Errorf("clean output should not contain 'collection window': %q", cleanOutput)
	}

	if strings.Contains(provisionalOutput, "No diagnostics found.") {
		t.Errorf("provisional output should not contain 'No diagnostics found.': %q", provisionalOutput)
	}
}

func TestDiagnosticsWithItems(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := DiagResult{
		Items: []Diagnostic{
			{
				File:     "/workspace/main.go",
				Line:     5,
				Column:   10,
				Severity: "error",
				Message:  "undefined variable",
				Source:   "gopls",
				Code:     "undeclaredName",
			},
		},
		Truncated:     false,
		WindowExpired: false,
	}

	output := formatDiagnostics("/workspace", res, cfg)
	if !strings.Contains(output, "main.go:5:10") {
		t.Errorf("formatDiagnostics with items: expected main.go:5:10 in %q", output)
	}
	if !strings.Contains(output, "error") {
		t.Errorf("formatDiagnostics with items: expected 'error' severity in %q", output)
	}
	if !strings.Contains(output, "undefined variable") {
		t.Errorf("formatDiagnostics with items: expected message in %q", output)
	}
	if !strings.Contains(output, "[gopls/undeclaredName]") {
		t.Errorf("formatDiagnostics with items: expected [gopls/undeclaredName] in %q", output)
	}
}

func TestDiagnosticsOmitSourceAndCodeWhenEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := DiagResult{
		Items: []Diagnostic{
			{
				File:     "/workspace/main.go",
				Line:     5,
				Column:   10,
				Severity: "warning",
				Message:  "unused variable",
				Source:   "",
				Code:     "",
			},
		},
		Truncated:     false,
		WindowExpired: false,
	}

	output := formatDiagnostics("/workspace", res, cfg)
	if strings.Contains(output, "[]") {
		t.Errorf("formatDiagnostics: should not render empty brackets, got %q", output)
	}
	if !strings.Contains(output, "main.go:5:10 warning: unused variable") {
		t.Errorf("formatDiagnostics: expected main.go:5:10 warning: unused variable in %q", output)
	}
}

func TestDiagnosticsTruncated(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 10}
	res := DiagResult{
		Items: []Diagnostic{
			{
				File:     "/workspace/main.go",
				Line:     1,
				Column:   1,
				Severity: "error",
				Message:  "test",
			},
		},
		Truncated:     true,
		WindowExpired: false,
		Total:         13,
	}

	output := formatDiagnostics("/workspace", res, cfg)
	if !strings.Contains(output, "... 12 more diagnostics omitted (max_results=10)") {
		t.Errorf("formatDiagnostics truncated: expected exact omission note in %q", output)
	}
}

func TestFormatOmittedCounts(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 2}

	locations := Result{
		Locations: []Location{
			{File: "/workspace/a.go", Line: 1, Column: 1},
			{File: "/workspace/b.go", Line: 2, Column: 1},
		},
		Truncated: true,
		Total:     3,
	}
	if got, want := formatLocations("/workspace", locations, cfg), "... 1 more results omitted (max_results=2)"; !strings.Contains(got, want) {
		t.Errorf("formatLocations = %q, want it to contain %q", got, want)
	}

	diags := DiagResult{
		Items: []Diagnostic{
			{File: "/workspace/a.go", Line: 1, Column: 1, Severity: "error", Message: "one"},
			{File: "/workspace/a.go", Line: 2, Column: 1, Severity: "error", Message: "two"},
		},
		Truncated: true,
		Total:     3,
	}
	if got, want := formatDiagnostics("/workspace", diags, cfg), "... 1 more diagnostics omitted (max_results=2)"; !strings.Contains(got, want) {
		t.Errorf("formatDiagnostics = %q, want it to contain %q", got, want)
	}
}

func TestFormatSymbolsEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := SymbolResult{Symbols: []SymbolInfo{}}

	output := formatSymbols("/workspace", res, cfg)
	if output != "" {
		t.Errorf("formatSymbols empty result: got %q, want empty", output)
	}
}

func TestFormatSymbolsIncompleteEmpty(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100, ReadyTimeout: config.MustDuration("5s")}
	res := SymbolResult{Symbols: []SymbolInfo{}, Incomplete: true}

	output := formatSymbols("/workspace", res, cfg)
	if !strings.Contains(output, "indexing had not finished") {
		t.Errorf("formatSymbols incomplete: message missing indexing note: %q", output)
	}
	if !strings.Contains(output, "5s") {
		t.Errorf("formatSymbols incomplete: message missing timeout value: %q", output)
	}
}

func TestFormatSymbolsSingle(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := SymbolResult{
		Symbols: []SymbolInfo{
			{Location: Location{File: "/workspace/src/main.go", Line: 10, Column: 5}, Name: "Foo", Kind: "function"},
		},
	}

	output := formatSymbols("/workspace", res, cfg)
	wantRel := filepath.Join("src", "main.go") + ":10:5"
	if !strings.Contains(output, wantRel) || !strings.Contains(output, "function") || !strings.Contains(output, "Foo") {
		t.Errorf("formatSymbols single: unexpected output %q", output)
	}
	if strings.Contains(output, string(filepath.Separator)+"workspace"+string(filepath.Separator)) {
		t.Errorf("formatSymbols single: path should be relative, got %q", output)
	}
}

func TestFormatSymbolsContainer(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := SymbolResult{
		Symbols: []SymbolInfo{
			{Location: Location{File: "/workspace/main.go", Line: 5, Column: 1}, Name: "Close", Kind: "method", Container: "Manager"},
		},
	}

	output := formatSymbols("/workspace", res, cfg)
	if !strings.Contains(output, "(in Manager)") {
		t.Errorf("formatSymbols container: expected container note, got %q", output)
	}
}

func TestFormatSymbolsTruncated(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 10}
	res := SymbolResult{
		Symbols: []SymbolInfo{
			{Location: Location{File: "/workspace/a.go", Line: 1, Column: 1}, Name: "Foo", Kind: "function"},
		},
		Truncated: true,
		Total:     42,
	}

	output := formatSymbols("/workspace", res, cfg)
	if !strings.Contains(output, "... 41 more results omitted (max_results=10)") {
		t.Errorf("formatSymbols truncated: expected exact omission note in %q", output)
	}
}

func TestMakeRelative(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		root    string
		absPath string
		want    string
	}{
		{
			name:    "direct child",
			root:    "/workspace",
			absPath: "/workspace/main.go",
			want:    "main.go",
		},
		{
			name:    "nested path",
			root:    "/workspace",
			absPath: "/workspace/src/pkg/main.go",
			want:    filepath.Join("src", "pkg", "main.go"),
		},
		{
			name:    "outside root",
			root:    "/workspace",
			absPath: "/other/file.go",
			want:    "/other/file.go",
		},
		{
			name:    "empty root",
			root:    "",
			absPath: "/workspace/main.go",
			want:    "/workspace/main.go",
		},
		{
			name:    "empty path",
			root:    "/workspace",
			absPath: "",
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := makeRelative(tt.root, tt.absPath)
			if got != tt.want {
				t.Errorf("makeRelative(%q, %q) = %q, want %q", tt.root, tt.absPath, got, tt.want)
			}
		})
	}
}

func TestFormatOutputBounded(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	huge := strings.Repeat("é😀", 512*1024) // ~2.5MB, multi-byte runes
	tests := []struct {
		name   string
		out    string
		maxLen int
	}{
		{"diagnostic message", formatDiagnostics("/w", DiagResult{Items: []Diagnostic{{File: "/w/a.go", Line: 1, Column: 1, Message: huge, Source: huge, Code: huge}}}, cfg), 3*(maxItemChars*5+64) + 200},
		{"symbol name", formatSymbols("/w", SymbolResult{Symbols: []SymbolInfo{{Location: Location{File: "/w/a.go", Line: 1, Column: 1}, Name: huge, Container: huge}}}, cfg), 2*(maxItemChars*5+64) + 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if len(tt.out) > tt.maxLen {
				t.Errorf("output %d bytes, want <= %d", len(tt.out), tt.maxLen)
			}
			if !utf8.ValidString(tt.out) {
				t.Error("output is not valid UTF-8")
			}
			if !strings.Contains(tt.out, "truncated") {
				t.Error("expected truncation note")
			}
			if strings.Count(tt.out, "\n") != 0 {
				t.Errorf("field truncation broke single-line layout: %d newlines", strings.Count(tt.out, "\n"))
			}
		})
	}
}

func TestCapOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		in        string
		truncated bool
	}{
		{"under cap", strings.Repeat("a", maxOutputBytes), false},
		{"over cap ascii", strings.Repeat("a", maxOutputBytes+10), true},
		{"over cap splits rune", "a" + strings.Repeat("😀", maxOutputBytes), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := capOutput(tt.in)
			if !utf8.ValidString(got) {
				t.Error("invalid UTF-8")
			}
			if has := strings.Contains(got, "output truncated"); has != tt.truncated {
				t.Errorf("truncated note = %v, want %v", has, tt.truncated)
			}
			if len(got) > maxOutputBytes+64 {
				t.Errorf("len = %d, too large", len(got))
			}
		})
	}
}

func TestFormatLocationsBoundedTotal(t *testing.T) {
	t.Parallel()
	cfg := config.LSPConfig{MaxResults: 100}
	res := Result{Locations: []Location{{File: "/w/" + strings.Repeat("d/", 600000) + "a.go", Line: 1, Column: 1}}}
	out := formatLocations("/w", res, cfg)
	if len(out) > maxOutputBytes+64 || !utf8.ValidString(out) {
		t.Errorf("unbounded or invalid output: %d bytes", len(out))
	}
}
