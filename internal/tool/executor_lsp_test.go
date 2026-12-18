package tool

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// TestExecutorNormalizesLSPFilePath pins that a fake lsp_* handler receives the
// file argument rooted at the executor's policy root, that an unrelated tool's
// file argument is left alone, and that a blocked LSP path is denied before the
// handler runs.
func TestExecutorNormalizesLSPFilePath(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	blockedDir := filepath.Join(workDir, "secret")
	var gotFile string
	calls := 0
	capture := func(_ context.Context, input map[string]any) (any, error) {
		calls++
		gotFile, _ = input["file"].(string)
		return "ok", nil
	}
	registry := NewRegistry(
		ToolDef{Name: "lsp_hover", Handler: capture},
		ToolDef{Name: "lsp_symbols", Handler: capture},
		ToolDef{Name: "other_tool", Handler: capture},
	)
	cfg := config.Config{Paths: config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{blockedDir},
	}}
	exec := NewExecutor(registry, cfg, nil, workDir, "", Unsandboxed{})

	tests := []struct {
		name     string
		tool     string
		input    map[string]any
		wantFile string
	}{
		{
			name:     "relative file resolves against the policy root",
			tool:     "lsp_hover",
			input:    map[string]any{"file": "pkg/main.go", "line": 3},
			wantFile: filepath.Join(workDir, "pkg", "main.go"),
		},
		{
			name:     "absolute file is kept",
			tool:     "lsp_hover",
			input:    map[string]any{"file": filepath.Join(workDir, "pkg", "main.go")},
			wantFile: filepath.Join(workDir, "pkg", "main.go"),
		},
		{
			name:     "lsp_symbols without a file reaches the handler",
			tool:     "lsp_symbols",
			input:    map[string]any{"symbol": "Main"},
			wantFile: "",
		},
		{
			name:     "unrelated tool keeps the caller's file",
			tool:     "other_tool",
			input:    map[string]any{"file": "pkg/main.go"},
			wantFile: "pkg/main.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotFile = ""
			calls = 0
			if _, err := exec.Execute(context.Background(), tt.tool, "", tt.input); err != nil {
				t.Fatalf("Execute(%q) error = %v, want nil", tt.tool, err)
			}
			if calls != 1 {
				t.Fatalf("handler calls = %d, want 1", calls)
			}
			if gotFile != tt.wantFile {
				t.Fatalf("handler file = %q, want %q", gotFile, tt.wantFile)
			}
		})
	}

	gotFile = ""
	calls = 0
	_, err := exec.Execute(context.Background(), "lsp_hover", "", map[string]any{"file": "secret/key.pem"})
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) || toolErr.Kind != "policy_denied" {
		t.Fatalf("Execute(blocked lsp file) error = %v, want policy_denied", err)
	}
	if calls != 0 {
		t.Fatalf("handler calls = %d, want 0 for a blocked path", calls)
	}
}
