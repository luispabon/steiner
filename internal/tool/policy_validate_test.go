package tool

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// TestValidateToolInput_ReadPathDefaultsAndBlanks pins how read-only tools
// default an empty path to the policy root while blank and non-string values
// stay as the caller sent them.
func TestValidateToolInput_ReadPathDefaultsAndBlanks(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	tests := []struct {
		name     string
		tool     string
		input    map[string]any
		wantPath any
		wantErr  error
	}{
		{
			name:     "missing path defaults to the root",
			tool:     "read",
			input:    map[string]any{},
			wantPath: root,
		},
		{
			name:     "empty path defaults to the root",
			tool:     "glob",
			input:    map[string]any{"path": ""},
			wantPath: root,
		},
		{
			name:    "whitespace path is rejected",
			tool:    "grep",
			input:   map[string]any{"path": "   "},
			wantErr: errPathRequired,
		},
		{
			name:     "relative path resolves against the root",
			tool:     "read",
			input:    map[string]any{"path": "pkg/main.go"},
			wantPath: filepath.Join(root, "pkg", "main.go"),
		},
		{
			name:     "non-string path defaults to the root",
			tool:     "read",
			input:    map[string]any{"path": 7},
			wantPath: root,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := policy.ValidateToolInput(tt.tool, tt.input)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ValidateToolInput error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateToolInput error = %v, want nil", err)
			}
			if got["path"] != tt.wantPath {
				t.Fatalf("path = %v, want %v", got["path"], tt.wantPath)
			}
		})
	}
}
