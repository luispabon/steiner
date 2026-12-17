package toolpreview

import (
	"reflect"
	"testing"
)

func TestStripReadLineNumberPrefixForLine(t *testing.T) {
	tests := []struct {
		name       string
		line       string
		lineNumber int
		want       string
	}{
		{
			name:       "line number with tab separator and indented content",
			line:       "     8\t\tNewReadTool(env),",
			lineNumber: 8,
			want:       "\tNewReadTool(env),",
		},
		{
			name:       "line number with space separator and no indentation",
			line:       "1 hello",
			lineNumber: 1,
			want:       "hello",
		},
		{
			name:       "leading spaces before line number",
			line:       "  12\tcontent",
			lineNumber: 12,
			want:       "content",
		},
		{
			name:       "no line number prefix returns as-is",
			line:       "just content",
			lineNumber: 1,
			want:       "just content",
		},
		{
			name:       "empty line",
			line:       "",
			lineNumber: 1,
			want:       "",
		},
		{
			name:       "line number no content after",
			line:       "     5",
			lineNumber: 5,
			want:       "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripReadLineNumberPrefixForLine(tt.line, tt.lineNumber)
			if got != tt.want {
				t.Fatalf("stripReadLineNumberPrefixForLine(%q, %d) = %q, want %q", tt.line, tt.lineNumber, got, tt.want)
			}
		})
	}
}

func TestStripReadPreviewContents(t *testing.T) {
	input := []string{
		"     1\tpackage main",
		"     2\t",
		"     3\tfunc main() {",
		"     4\t\tfmt.Println(\"hi\")",
		"     5\t}",
	}
	want := "package main\n\nfunc main() {\n\tfmt.Println(\"hi\")\n}"
	got := stripReadPreviewContents(input, 1)
	if got != want {
		t.Fatalf("stripReadPreviewContents() = %q, want %q", got, want)
	}
}

func TestNormalizeReadPreviewContents(t *testing.T) {
	tests := []struct {
		name      string
		contents  string
		startLine int
		want      string
	}{
		{
			name:      "Dive-style numbered content with indentation",
			contents:  "     1\tpackage main\n     2\t\n     3\tfunc main() {\n     4\t\tfmt.Println(\"hi\")\n     5\t}\n",
			startLine: 1,
			want:      "package main\n\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n",
		},
		{
			name:      "new box separator line prefix",
			contents:  "     2│alpha\n     3│beta\n",
			startLine: 2,
			want:      "alpha\nbeta\n",
		},
		{
			name:      "box separator with unknown starting line",
			contents:  "     1│alpha\n     2│beta\n",
			startLine: 0,
			want:      "alpha\nbeta\n",
		},
		{
			name:      "empty content",
			contents:  "",
			startLine: 1,
			want:      "",
		},
		{
			name:      "content without line number prefixes",
			contents:  "hello\nworld\n",
			startLine: 0,
			want:      "hello\nworld\n",
		},
		{
			name:      "startLine zero with non-numbered content",
			contents:  "hello\nworld\n",
			startLine: 0,
			want:      "hello\nworld\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeReadContents(tt.contents, tt.startLine)
			if got != tt.want {
				t.Fatalf("normalizeReadPreviewContents(%q, %d) = %q, want %q", tt.contents, tt.startLine, got, tt.want)
			}
		})
	}
}

func TestBuildToolPreview(t *testing.T) {
	tests := []struct {
		name   string
		tool   string
		args   map[string]any
		result string
		want   Preview
	}{
		{
			name: "read file",
			tool: "read",
			args: map[string]any{
				"path": "README.md",
			},
			result: `{"path":"README.md","output":"hello\nworld\n"}`,
			want: Preview{
				Kind:     KindReadFile,
				Path:     "README.md",
				Language: "markdown",
				Contents: "hello\nworld\n",
			},
		},
		{
			name: "read file strips numbered preview lines",
			tool: "read",
			args: map[string]any{
				"path": "README.md",
			},
			result: `{"path":"README.md","start_line":1,"output":"1 # Heading\n2\n3 Body line\n"}`,
			want: Preview{
				Kind:      KindReadFile,
				Path:      "README.md",
				Language:  "markdown",
				Contents:  "# Heading\n\nBody line\n",
				StartLine: 1,
			},
		},
		{
			name: "read file preserves content indentation",
			tool: "read",
			args: map[string]any{
				"path": "main.go",
			},
			result: `{"path":"main.go","start_line":1,"output":"1 package main\n2\n3 func main() {\n4 \t\tfmt.Println(\"hi\")\n5 }\n"}`,
			want: Preview{
				Kind:      KindReadFile,
				Path:      "main.go",
				Language:  "go",
				StartLine: 1,
				Contents:  "package main\n\nfunc main() {\n\t\tfmt.Println(\"hi\")\n}\n",
			},
		},
		{
			name: "glob list",
			tool: "glob",
			args: map[string]any{
				"path":    "src",
				"pattern": "**/*.go",
			},
			result: `{"output":"cmd/\nmain.go\npkg/tool.go\n","next_offset":3}`,
			want: Preview{
				Kind:       KindGlobList,
				Path:       "src",
				Returned:   3,
				NextOffset: 3,
				Entries: []ListEntry{
					{Path: "cmd", IsDir: true},
					{Path: "main.go"},
					{Path: "pkg/tool.go"},
				},
			},
		},
		{
			name: "glob list without path defaults to the working directory",
			tool: "glob",
			args: map[string]any{
				"pattern": "**/*.go",
			},
			result: `{"output":"main.go\npkg/tool.go\n"}`,
			want: Preview{
				Kind:     KindGlobList,
				Path:     ".",
				Returned: 2,
				Entries: []ListEntry{
					{Path: "main.go"},
					{Path: "pkg/tool.go"},
				},
			},
		},
		{
			name: "grep content",
			tool: "grep",
			args: map[string]any{
				"path":        "src",
				"output_mode": "content",
			},
			result: `{"output":"## src/main.go\n12: hello\n13: world\n"}`,
			want: Preview{
				Kind:       KindGrep,
				Path:       "src",
				Returned:   1,
				OutputMode: "content",
				Output:     "## src/main.go\n12: hello\n13: world\n",
				GrepFiles: []GrepFile{
					{
						Path: "src/main.go",
						Matches: []GrepMatch{
							{LineNumber: 12, Text: "hello"},
							{LineNumber: 13, Text: "world"},
						},
					},
				},
			},
		},
		{
			name: "grep files",
			tool: "grep",
			args: map[string]any{
				"output_mode": "files_with_matches",
			},
			result: `{"output":"a.txt\nb.txt\n"}`,
			want: Preview{
				Kind:       KindGrep,
				Path:       ".",
				Returned:   2,
				OutputMode: "files_with_matches",
				Output:     "a.txt\nb.txt\n",
				GrepFiles: []GrepFile{
					{Path: "a.txt"},
					{Path: "b.txt"},
				},
			},
		},
		{
			name: "grep count",
			tool: "grep",
			args: map[string]any{
				"output_mode": "count",
			},
			result: `{"output":"a.txt:2\nb.txt:1\n"}`,
			want: Preview{
				Kind:       KindGrep,
				Path:       ".",
				Returned:   2,
				Matches:    3,
				OutputMode: "count",
				Output:     "a.txt:2\nb.txt:1\n",
				GrepFiles: []GrepFile{
					{Path: "a.txt", Count: 2},
					{Path: "b.txt", Count: 1},
				},
			},
		},
		{
			name: "grep content paged",
			tool: "grep",
			args: map[string]any{
				"path":        "src",
				"output_mode": "content",
			},
			result: `{"matches":5,"next_offset":1,"output":"## src/main.go\n12: hello\n"}`,
			want: Preview{
				Kind:         KindGrep,
				Path:         "src",
				Returned:     1,
				TotalMatches: 5,
				NextOffset:   1,
				OutputMode:   "content",
				Output:       "## src/main.go\n12: hello\n",
				GrepFiles: []GrepFile{
					{
						Path: "src/main.go",
						Matches: []GrepMatch{
							{LineNumber: 12, Text: "hello"},
						},
					},
				},
			},
		},
		{
			name: "grep content with multiple files and blank separators",
			tool: "grep",
			args: map[string]any{
				"path":        "src",
				"output_mode": "content",
			},
			result: `{"output":"## src/main.go\n10: alpha\n11: beta\n\n## src/helper.go\n2: helper\n"}`,
			want: Preview{
				Kind:       KindGrep,
				Path:       "src",
				Returned:   2,
				OutputMode: "content",
				Output:     "## src/main.go\n10: alpha\n11: beta\n\n## src/helper.go\n2: helper\n",
				GrepFiles: []GrepFile{
					{
						Path: "src/main.go",
						Matches: []GrepMatch{
							{LineNumber: 10, Text: "alpha"},
							{LineNumber: 11, Text: "beta"},
						},
					},
					{
						Path: "src/helper.go",
						Matches: []GrepMatch{
							{LineNumber: 2, Text: "helper"},
						},
					},
				},
			},
		},
		{
			name: "bash result",
			tool: "bash",
			args: map[string]any{
				"command": "go test ./...",
			},
			result: `{"exit_code":1,"truncated":true,"output":"FAIL\n<truncated output shown=5 total=12>"}`,
			want: Preview{
				Kind:      KindBash,
				Command:   "go test ./...",
				ExitCode:  1,
				Truncated: true,
				Output:    "FAIL\n<truncated output shown=5 total=12>",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Build(tt.tool, tt.args, tt.result)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("BuildToolPreview() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestBuildMutatePreview(t *testing.T) {
	tests := []struct {
		name   string
		args   map[string]any
		result string
		want   Preview
	}{
		{
			name: "created modified deleted and moved",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "create", "path": "new.go", "content": "package main\n"},
					map[string]any{"type": "replace", "path": "existing.go", "old_string": "old", "new_string": "new"},
					map[string]any{"type": "delete", "path": "old.go"},
					map[string]any{"type": "move", "from": "a.go", "to": "b.go"},
				},
			},
			result: `{"created":["new.go"],"modified":["existing.go"],"deleted":["old.go"],"moved":[{"from":"a.go","to":"b.go"}],"operations_applied":4,"operations_failed":0,"output":"Success."}`,
			want: Preview{
				Kind:          KindMutate,
				PatchAdded:    []string{"new.go"},
				PatchModified: []string{"existing.go"},
				PatchDeleted:  []string{"old.go"},
				PatchMoved:    []PatchMove{{From: "a.go", To: "b.go"}},
				HunksApplied:  4,
				HunksFailed:   0,
				MutateOperations: []MutateOperation{
					{Type: "create", Path: "new.go", Content: "package main\n"},
					{Type: "replace", Path: "existing.go", OldString: "old", NewString: "new"},
					{Type: "delete", Path: "old.go"},
					{Type: "move", From: "a.go", To: "b.go"},
				},
			},
		},
		{
			name:   "failed operation",
			result: `{"operations_applied":1,"operations_failed":1,"output":"mutate: no match"}`,
			want: Preview{
				Kind:         KindMutate,
				PatchMoved:   []PatchMove{},
				HunksApplied: 1,
				HunksFailed:  1,
			},
		},
		{
			name:   "invalid json still returns mutate kind",
			result: `not json`,
			want:   Preview{Kind: KindMutate},
		},
		{
			name: "start lines align with raw operations",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "create", "path": "new.go", "content": "package main\n"},
					map[string]any{"type": "replace", "path": "existing.go", "old_string": "old", "new_string": "new"},
				},
			},
			result: `{"modified":["existing.go"],"start_lines":[0,12],"operations_applied":2}`,
			want: Preview{
				Kind:          KindMutate,
				PatchModified: []string{"existing.go"},
				PatchMoved:    []PatchMove{},
				HunksApplied:  2,
				MutateOperations: []MutateOperation{
					{Type: "create", Path: "new.go", Content: "package main\n"},
					{Type: "replace", Path: "existing.go", OldString: "old", NewString: "new", StartLine: 12},
				},
			},
		},
		{
			name: "non-map operation keeps raw index alignment",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "a.go", "old_string": "x", "new_string": "y"},
					"not a map",
					map[string]any{"type": "replace", "path": "b.go", "old_string": "p", "new_string": "q"},
				},
			},
			result: `{"start_lines":[3,0,9],"operation_results":[{"index":3,"match_count":4}],"operations_applied":2}`,
			want: Preview{
				Kind:         KindMutate,
				PatchMoved:   []PatchMove{},
				HunksApplied: 2,
				MutateOperations: []MutateOperation{
					{Type: "replace", Path: "a.go", OldString: "x", NewString: "y", StartLine: 3},
					{Type: "replace", Path: "b.go", OldString: "p", NewString: "q", StartLine: 9, MatchCount: 4},
				},
			},
		},
		{
			name: "missing start lines remain zero",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "a.go", "old_string": "x", "new_string": "y"},
				},
			},
			result: `{"operations_applied":1}`,
			want: Preview{
				Kind:         KindMutate,
				PatchMoved:   []PatchMove{},
				HunksApplied: 1,
				MutateOperations: []MutateOperation{
					{Type: "replace", Path: "a.go", OldString: "x", NewString: "y"},
				},
			},
		},
		{
			name: "mismatched start lines length remain zero",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "create", "path": "a.go", "content": "x"},
					map[string]any{"type": "replace", "path": "b.go", "old_string": "x", "new_string": "y"},
				},
			},
			result: `{"start_lines":[5],"operations_applied":2}`,
			want: Preview{
				Kind:         KindMutate,
				PatchMoved:   []PatchMove{},
				HunksApplied: 2,
				MutateOperations: []MutateOperation{
					{Type: "create", Path: "a.go", Content: "x"},
					{Type: "replace", Path: "b.go", OldString: "x", NewString: "y"},
				},
			},
		},
		{
			name: "failed operations suppress start lines",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "a.go", "old_string": "x", "new_string": "y"},
				},
			},
			result: `{"start_lines":[7],"operations_applied":0,"operations_failed":1}`,
			want: Preview{
				Kind:        KindMutate,
				PatchMoved:  []PatchMove{},
				HunksFailed: 1,
				MutateOperations: []MutateOperation{
					{Type: "replace", Path: "a.go", OldString: "x", NewString: "y"},
				},
			},
		},
		{
			name: "match count aligns with 1-based index",
			args: map[string]any{
				"operations": []any{
					map[string]any{"type": "create", "path": "a.go", "content": "x"},
					map[string]any{"type": "replace", "path": "b.go", "old_string": "x", "new_string": "y", "replace_all": true},
				},
			},
			result: `{"operation_results":[{"index":2,"match_count":3}],"operations_applied":2}`,
			want: Preview{
				Kind:         KindMutate,
				PatchMoved:   []PatchMove{},
				HunksApplied: 2,
				MutateOperations: []MutateOperation{
					{Type: "create", Path: "a.go", Content: "x"},
					{Type: "replace", Path: "b.go", OldString: "x", NewString: "y", MatchCount: 3},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildMutatePreview(tt.args, tt.result)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("buildMutatePreview() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
