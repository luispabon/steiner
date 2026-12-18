package tool

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// TestValidateToolInput_LSPFileReadPolicy pins that only the file argument of
// lsp_* tools is normalized with read policy: relative paths root at the policy
// root, outside paths stay allowed, and blank, missing, non-string, or unrelated
// values are left as the caller sent them.
func TestValidateToolInput_LSPFileReadPolicy(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	insideAbs := filepath.Join(root, "pkg", "main.go")
	outside := policyVolumePath(t, "outside.go")

	tests := []struct {
		name     string
		tool     string
		input    map[string]any
		wantFile any
	}{
		{
			name:     "relative path resolves against the root",
			tool:     "lsp_hover",
			input:    map[string]any{"file": "pkg/main.go", "line": 3},
			wantFile: insideAbs,
		},
		{
			name:     "absolute path inside the root is kept",
			tool:     "lsp_definitions",
			input:    map[string]any{"file": insideAbs},
			wantFile: insideAbs,
		},
		{
			name:     "absolute path outside the root stays allowed",
			tool:     "lsp_references",
			input:    map[string]any{"file": outside},
			wantFile: outside,
		},
		{
			name:     "relative path outside the root is only normalized",
			tool:     "lsp_references",
			input:    map[string]any{"file": "../sibling/main.go"},
			wantFile: filepath.Join(filepath.Dir(root), "sibling", "main.go"),
		},
		{
			name:     "blank file is untouched",
			tool:     "lsp_hover",
			input:    map[string]any{"file": "   "},
			wantFile: "   ",
		},
		{
			name:     "empty file is untouched",
			tool:     "lsp_symbols",
			input:    map[string]any{"file": "", "symbol": "Main"},
			wantFile: "",
		},
		{
			name:     "missing file stays missing on lsp_symbols",
			tool:     "lsp_symbols",
			input:    map[string]any{"symbol": "Main"},
			wantFile: nil,
		},
		{
			name:     "non-string file is untouched",
			tool:     "lsp_symbols",
			input:    map[string]any{"file": 7},
			wantFile: 7,
		},
		{
			name:     "optional file on lsp_symbols still normalizes",
			tool:     "lsp_symbols",
			input:    map[string]any{"file": "main.go"},
			wantFile: filepath.Join(root, "main.go"),
		},
		{
			name:     "unrelated tool file is untouched",
			tool:     "other_tool",
			input:    map[string]any{"file": "pkg/main.go"},
			wantFile: "pkg/main.go",
		},
		{
			name:     "tool name without the lsp_ prefix is untouched",
			tool:     "my_lsp_hover",
			input:    map[string]any{"file": "pkg/main.go"},
			wantFile: "pkg/main.go",
		},
		{
			name:     "bare lsp tool name is untouched",
			tool:     "lsp",
			input:    map[string]any{"file": "pkg/main.go"},
			wantFile: "pkg/main.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := policy.ValidateToolInput(tt.tool, tt.input)
			if err != nil {
				t.Fatalf("ValidateToolInput(%q) error = %v, want nil", tt.tool, err)
			}
			value, present := got["file"]
			if tt.wantFile == nil {
				if present {
					t.Fatalf("file = %v, want the key absent", value)
				}
			} else if !reflect.DeepEqual(value, tt.wantFile) {
				t.Fatalf("file = %v, want %v", value, tt.wantFile)
			}
			for key, want := range tt.input {
				if key == "file" {
					continue
				}
				if !reflect.DeepEqual(got[key], want) {
					t.Fatalf("unrelated field %q = %v, want %v", key, got[key], want)
				}
			}
		})
	}
}

// TestValidateToolInput_LSPFileBlocked pins that an lsp_* file under a blocked
// path is denied without a prompt, whether it is given relative or absolute.
func TestValidateToolInput_LSPFileBlocked(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "secret")
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{blocked},
	})

	for _, file := range []string{"secret/key.pem", filepath.Join(blocked, "key.pem")} {
		t.Run(file, func(t *testing.T) {
			_, err := policy.ValidateToolInput("lsp_hover", map[string]any{"file": file})
			var policyErr *PathPolicyError
			if !errors.As(err, &policyErr) {
				t.Fatalf("ValidateToolInput() error = %v, want *PathPolicyError", err)
			}
			if policyErr.Promptable {
				t.Fatal("Promptable = true, want false for a blocked path")
			}
			if !strings.Contains(policyErr.Error(), "blocked by policy") {
				t.Fatalf("Error() = %q, want it to mention a blocked path", policyErr.Error())
			}
		})
	}
}

// TestValidateToolInput_LSPFileStaysLexical pins that normalization does not
// resolve symlinks, so the language server sees the caller's path under the
// policy root.
func TestValidateToolInput_LSPFileStaysLexical(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", real, err)
	}
	mustSymlink(t, real, filepath.Join(root, "link"))
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	got, err := policy.ValidateToolInput("lsp_hover", map[string]any{"file": "link/main.go"})
	if err != nil {
		t.Fatalf("ValidateToolInput() error = %v, want nil", err)
	}
	if want := filepath.Join(root, "link", "main.go"); got["file"] != want {
		t.Fatalf("file = %v, want lexical %v", got["file"], want)
	}
}
