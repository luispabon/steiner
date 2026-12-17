package tool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func TestPolicy_NormalizePolicyPath(t *testing.T) {
	projectRoot := t.TempDir()
	tests := []struct {
		name string
		root string
		raw  string
		want string
	}{
		{
			name: "empty raw returns empty",
			root: "",
			raw:  "",
			want: "",
		},
		{
			name: "whitespace raw returns empty",
			root: "",
			raw:  "  ",
			want: "",
		},
		{
			name: "relative path with root",
			root: projectRoot,
			raw:  "subdir/file.txt",
			want: filepath.Join(projectRoot, "subdir", "file.txt"),
		},
		{
			name: "relative path without root",
			root: "",
			raw:  "subdir/../file.txt",
			want: "file.txt",
		},
		{
			name: "absolute path is cleaned",
			root: projectRoot,
			raw:  projectRoot + "/other/../dir//file.txt",
			want: filepath.Join(projectRoot, "dir", "file.txt"),
		},
		{
			name: "already clean absolute path",
			root: projectRoot,
			raw:  filepath.Join(projectRoot, "file.txt"),
			want: filepath.Join(projectRoot, "file.txt"),
		},
		{
			name: "dot prefix relative path",
			root: projectRoot,
			raw:  "./file.txt",
			want: filepath.Join(projectRoot, "file.txt"),
		},
		{
			name: "trailing dotdot resolves above root",
			root: filepath.Join(projectRoot, "subdir"),
			raw:  "../file.txt",
			want: filepath.Join(projectRoot, "file.txt"),
		},
		{
			name: "tilde expands to home directory",
			root: projectRoot,
			raw:  "~/.ssh/authorized_keys",
			want: filepath.Join(homeDir(), ".ssh", "authorized_keys"),
		},
		{
			name: "bare tilde expands to home directory",
			root: projectRoot,
			raw:  "~",
			want: homeDir(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizePolicyPath(tc.root, tc.raw)
			if got != tc.want {
				t.Fatalf("normalizePolicyPath(%q, %q) = %q, want %q", tc.root, tc.raw, got, tc.want)
			}
		})
	}
}

func TestPolicy_PathWithinRoot(t *testing.T) {
	tests := []struct {
		name string
		root string
		path string
		want bool
	}{
		{
			name: "empty root returns false",
			root: "",
			path: "/project/file.txt",
			want: false,
		},
		{
			name: "empty path returns false",
			root: "/project",
			path: "",
			want: false,
		},
		{
			name: "exact root match",
			root: "/project",
			path: "/project",
			want: true,
		},
		{
			name: "subdirectory within root",
			root: "/project",
			path: "/project/subdir/file.txt",
			want: true,
		},
		{
			name: "sibling directory outside root",
			root: "/project",
			path: "/other/file.txt",
			want: false,
		},
		{
			name: "parent directory escape",
			root: "/project/subdir",
			path: "/project",
			want: false,
		},
		{
			name: "deep parent escape",
			root: "/project/subdir/deep",
			path: "/project",
			want: false,
		},
		{
			name: "unrelated absolute path",
			root: "/project",
			path: "/tmp/file.txt",
			want: false,
		},
		{
			name: "root is prefix but not parent",
			root: "/project",
			path: "/project-other/file.txt",
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := pathWithinRoot(tc.root, tc.path)
			if got != tc.want {
				t.Fatalf("pathWithinRoot(%q, %q) = %v, want %v", tc.root, tc.path, got, tc.want)
			}
		})
	}
}

func TestPolicy_ResolvePath_BlocksOutsideRoot(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})

	tests := []struct {
		name string
		path string
	}{
		{
			name: "absolute path outside root",
			path: policyVolumePath(t, "passwd"),
		},
		{
			name: "parent directory escape",
			path: "../other",
		},
		{
			name: "double parent escape above root",
			path: "../../etc",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := policy.ResolvePath(tc.path, false)
			if err == nil {
				t.Fatalf("ResolvePath(%q) = nil, want error", tc.path)
			}
		})
	}
}

func TestPolicy_ResolvePath_AllowsWithinRoot(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	got, err := policy.ResolvePath("subdir/file.txt", false)
	if err != nil {
		t.Fatalf("ResolvePath(subdir/file.txt) error = %v", err)
	}
	if want := filepath.Join(root, "subdir", "file.txt"); got != want {
		t.Fatalf("ResolvePath() = %q, want %q", got, want)
	}
}

func TestPolicy_ResolvePath_BlockedPaths(t *testing.T) {
	policy := NewPathPolicy("/project", config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{"secrets"},
	})

	tests := []struct {
		name string
		path string
	}{
		{
			name: "path inside blocked directory",
			path: "secrets/key.txt",
		},
		{
			name: "exact blocked path",
			path: "secrets",
		},
		{
			name: "nested blocked path",
			path: "secrets/subdir/secret.txt",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := policy.ResolvePath(tc.path, false)
			if err == nil {
				t.Fatalf("ResolvePath(%q) = nil, want error", tc.path)
			}
		})
	}
}

func TestPolicy_ResolvePath_AllowsNonBlockedPaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{"secrets"},
	})

	got, err := policy.ResolvePath("src/main.go", false)
	if err != nil {
		t.Fatalf("ResolvePath(src/main.go) error = %v", err)
	}
	if want := filepath.Join(root, "src", "main.go"); got != want {
		t.Fatalf("ResolvePath() = %q, want %q", got, want)
	}
}

func TestPolicy_ResolvePath_WritablePaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		WritablePaths:   []string{"output"},
	})

	tests := []struct {
		name    string
		path    string
		want    string
		wantErr bool
	}{
		{
			name:    "path inside writable allowlist",
			path:    "output/result.json",
			want:    filepath.Join(root, "output", "result.json"),
			wantErr: false,
		},
		{
			name:    "exact writable path",
			path:    "output",
			want:    filepath.Join(root, "output"),
			wantErr: false,
		},
		{
			name:    "nested path in writable allowlist",
			path:    "output/subdir/file.txt",
			want:    filepath.Join(root, "output", "subdir", "file.txt"),
			wantErr: false,
		},
		{
			name:    "path not in writable allowlist",
			path:    "src/main.go",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := policy.ResolvePath(tc.path, true)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolvePath(%q) = nil, want error", tc.path)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolvePath(%q) error = %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("ResolvePath() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPolicy_ResolvePath_ReadIgnoredWritableCheck(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		WritablePaths:   []string{"output"},
	})

	got, err := policy.ResolvePath("src/main.go", false)
	if err != nil {
		t.Fatalf("ResolvePath(src/main.go) with writable=false error = %v", err)
	}
	if want := filepath.Join(root, "src", "main.go"); got != want {
		t.Fatalf("ResolvePath() = %q, want %q", got, want)
	}
}

func TestPolicy_EnsureAllowed_OutsideRoot(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})

	outside := policyVolumePath(t, "file.txt")
	if err := policy.ensureAllowed(outside, false); err == nil {
		t.Fatalf("ensureAllowed(%q) = nil, want error", outside)
	}
}

func TestPolicy_ResolvePath_SandboxTmpOutsideRoot(t *testing.T) {
	root := t.TempDir()
	// The sandbox tmp dir sits off /tmp so the rewrite cannot pull the outside
	// paths into it on a POSIX host.
	sandboxTmpDir := policyVolumePath(t, "sandbox-tmp")

	tests := []struct {
		name          string
		raw           string
		sandboxTmpDir string
		want          string
		wantErr       bool
		skipWindows   string
	}{
		{
			name:          "rewritten path under sandbox tmp dir is allowed",
			raw:           "/tmp/file.txt",
			sandboxTmpDir: sandboxTmpDir,
			want:          filepath.Join(sandboxTmpDir, "file.txt"),
			skipWindows:   "the /tmp sandbox rewrite is a posix path convention",
		},
		{
			name:          "sandbox tmp sibling prefix is denied",
			raw:           filepath.Join(sandboxTmpDir+"-sibling", "file.txt"),
			sandboxTmpDir: sandboxTmpDir,
			wantErr:       true,
		},
		{
			name:          "path outside root and sandbox tmp is denied",
			raw:           policyVolumePath(t, "passwd"),
			sandboxTmpDir: sandboxTmpDir,
			wantErr:       true,
		},
		{
			name:        "empty sandbox tmp dir does not exempt rewritten path",
			raw:         "/tmp/file.txt",
			wantErr:     true,
			skipWindows: "the /tmp sandbox rewrite is a posix path convention",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows != "" {
				skipOnWindows(t, tc.skipWindows)
			}
			policy := NewPathPolicyWithSandbox(root, config.PathsConfig{ProjectRootOnly: true}, tc.sandboxTmpDir)
			got, err := policy.ResolvePath(tc.raw, true)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolvePath(%q) = %q, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolvePath(%q) error = %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ResolvePath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPolicy_EnsureAllowed_EmptyPath(t *testing.T) {
	policy := NewPathPolicy("/project", config.PathsConfig{})

	err := policy.ensureAllowed("", false)
	if err == nil {
		t.Fatal("ensureAllowed(\"\") = nil, want error")
	}
}

func TestPolicy_ValidateToolInput_ReadPreview(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	normalized, err := policy.ValidateToolInput("read", map[string]any{
		"path": "subdir/file.txt",
	})
	if err != nil {
		t.Fatalf("ValidateToolInput(read) error = %v", err)
	}
	preview := buildApprovalPreview("read", normalized, policy)
	if got, want := preview.Tool, "read"; got != want {
		t.Fatalf("Tool = %q, want %q", got, want)
	}
	if len(preview.Fields) != 1 {
		t.Fatalf("Fields len = %d, want 1", len(preview.Fields))
	}
	if got, want := preview.Fields[0].Name, "path"; got != want {
		t.Fatalf("Fields[0].Name = %q, want %q", got, want)
	}
	if got, want := preview.Fields[0].Value, filepath.Join(root, "subdir", "file.txt"); got != want {
		t.Fatalf("Fields[0].Value = %q, want %q", got, want)
	}
}

func TestPolicy_ValidateToolInput_BashPreview(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	normalized, err := policy.ValidateToolInput("bash", map[string]any{
		"command": "echo hello",
		"cwd":     "subdir",
	})
	if err != nil {
		t.Fatalf("ValidateToolInput(bash) error = %v", err)
	}
	preview := buildApprovalPreview("bash", normalized, policy)
	if got, want := preview.Tool, "bash"; got != want {
		t.Fatalf("Tool = %q, want %q", got, want)
	}
	if len(preview.Fields) != 2 {
		t.Fatalf("Fields len = %d, want 2", len(preview.Fields))
	}
	if got, want := preview.Fields[0].Name, "cwd"; got != want {
		t.Fatalf("Fields[0].Name = %q, want %q", got, want)
	}
	if got, want := preview.Fields[0].Value, filepath.Join(root, "subdir"); got != want {
		t.Fatalf("Fields[0].Value = %q, want %q", got, want)
	}
	if got, want := preview.Fields[1].Name, "command"; got != want {
		t.Fatalf("Fields[1].Name = %q, want %q", got, want)
	}
	if got, want := preview.Fields[1].Value, "echo hello"; got != want {
		t.Fatalf("Fields[1].Value = %q, want %q", got, want)
	}
}

func TestPolicy_ValidateToolInput_ReadAllowsOutsideRootPreview(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})

	outside := policyVolumePath(t, "passwd")
	normalized, err := policy.ValidateToolInput("read", map[string]any{
		"path": outside,
	})
	if err != nil {
		t.Fatalf("ValidateToolInput(read, %q) error = %v, want nil", outside, err)
	}
	preview := buildApprovalPreview("read", normalized, policy)
	if preview.Tool != "read" {
		t.Fatalf("Tool = %q, want 'read'", preview.Tool)
	}
	if len(preview.Fields) != 1 {
		t.Fatalf("Fields len = %d, want 1", len(preview.Fields))
	}
	if got, want := preview.Fields[0].Value, outside; got != want {
		t.Fatalf("Fields[0].Value = %q, want %q", got, want)
	}
}

func TestPolicy_ResolveReadPath_AllowsOutsideRoot(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})

	outside := policyVolumePath(t, "passwd")
	got, err := policy.ResolveReadPath(outside)
	if err != nil {
		t.Fatalf("ResolveReadPath(%q) error = %v, want nil", outside, err)
	}
	if got != outside {
		t.Fatalf("ResolveReadPath() = %q, want %q", got, outside)
	}
}

func TestPolicy_ResolveReadPath_BlocksBlockedPaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{
		BlockedPaths: []string{"secrets"},
	})

	tests := []struct {
		name string
		path string
	}{
		{name: "exact blocked path", path: filepath.Join(root, "secrets")},
		{name: "nested blocked path", path: filepath.Join(root, "secrets", "key.txt")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := policy.ResolveReadPath(tc.path)
			if err == nil {
				t.Fatalf("ResolveReadPath(%q) = nil, want error", tc.path)
			}
		})
	}
}

func TestPolicy_ResolveReadPath_NormalizesRelativePaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{})

	got, err := policy.ResolveReadPath("subdir/file.txt")
	if err != nil {
		t.Fatalf("ResolveReadPath(subdir/file.txt) error = %v", err)
	}
	if want := filepath.Join(root, "subdir", "file.txt"); got != want {
		t.Fatalf("ResolveReadPath() = %q, want %q", got, want)
	}
}

func TestPolicy_ValidateToolInput_ReadAllowsOutsideRoot(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})

	outside := policyVolumePath(t, "hostname")
	normalized, err := policy.ValidateToolInput("read", map[string]any{
		"path": outside,
	})
	if err != nil {
		t.Fatalf("ValidateToolInput(read, %q) error = %v, want nil", outside, err)
	}
	if got := normalized["path"]; got != outside {
		t.Fatalf("path = %v, want %q", got, outside)
	}
}

func TestPolicy_ValidateToolInput_MutateBlocksOutsideRoot(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})

	outside := policyVolumePath(t, "passwd")
	_, err := policy.ValidateToolInput("mutate", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": outside, "content": "pwned"},
		},
	})
	if err == nil {
		t.Fatalf("ValidateToolInput(mutate, %q) = nil, want error", outside)
	}
}

func TestPolicy_ValidateToolInput_MutateNormalizesOperationPaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	normalized, err := policy.ValidateToolInput("mutate", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": "src/main.go", "content": "package main\n"},
			map[string]any{"type": "move", "from": "src/main.go", "to": "cmd/main.go"},
		},
	})
	if err != nil {
		t.Fatalf("ValidateToolInput(mutate) error = %v", err)
	}
	ops, ok := normalized["operations"].([]any)
	if !ok || len(ops) != 2 {
		t.Fatalf("operations = %#v, want two normalized operations", normalized["operations"])
	}
	first := ops[0].(map[string]any)
	if got, want := first["path"], filepath.Join(root, "src", "main.go"); got != want {
		t.Fatalf("first path = %v, want %q", got, want)
	}
	second := ops[1].(map[string]any)
	if got, want := second["from"], filepath.Join(root, "src", "main.go"); got != want {
		t.Fatalf("second from = %v, want %q", got, want)
	}
	if got, want := second["to"], filepath.Join(root, "cmd", "main.go"); got != want {
		t.Fatalf("second to = %v, want %q", got, want)
	}
}

func TestPathPolicyError_Promptable_OutsideRoot(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{ProjectRootOnly: true})
	outside := policyVolumePath(t, "passwd")
	_, err := policy.ResolvePath(outside, false)
	if err == nil {
		t.Fatalf("ResolvePath(%q) = nil, want error", outside)
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("error type = %T, want *PathPolicyError", err)
	}
	if !policyErr.Promptable {
		t.Fatal("Promptable = false, want true for outside-root violation")
	}
	if policyErr.Path != outside {
		t.Fatalf("Path = %q, want %q", policyErr.Path, outside)
	}
	if !strings.Contains(policyErr.Error(), "tool path policy denied") {
		t.Fatalf("Error() = %q, want 'tool path policy denied'", policyErr.Error())
	}
}

func TestPathPolicyError_NotPromptable_BlockedPath(t *testing.T) {
	policy := NewPathPolicy("/project", config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{"secrets"},
	})
	_, err := policy.ResolvePath("secrets/key.txt", false)
	if err == nil {
		t.Fatal("ResolvePath(secrets/key.txt) = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("error type = %T, want *PathPolicyError", err)
	}
	if policyErr.Promptable {
		t.Fatal("Promptable = true, want false for blocked-path violation")
	}
}

func TestPathPolicyError_NotPromptable_WritableAllowlist(t *testing.T) {
	policy := NewPathPolicy("/project", config.PathsConfig{
		ProjectRootOnly: true,
		WritablePaths:   []string{"output"},
	})
	_, err := policy.ResolvePath("src/main.go", true)
	if err == nil {
		t.Fatal("ResolvePath(src/main.go, writable) = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("error type = %T, want *PathPolicyError", err)
	}
	if policyErr.Promptable {
		t.Fatal("Promptable = true, want false for writable-allowlist violation")
	}
}

func TestPathPolicy_WithoutRootContainment(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	relaxed := policy.WithoutRootContainment()
	// The root stays set: approved calls still resolve relative paths against
	// the project root instead of the process working directory.
	if relaxed.Root() != root {
		t.Fatalf("WithoutRootContainment().Root() = %q, want %q", relaxed.Root(), root)
	}
	// Root containment is off, so an outside absolute path is allowed.
	outside := policyVolumePath(t, "passwd")
	if _, err := relaxed.ResolvePath(outside, false); err != nil {
		t.Fatalf("relaxed.ResolvePath(%q) error = %v, want nil", outside, err)
	}
	// A relative path still resolves under the retained root.
	resolved, err := relaxed.ResolvePath("sub/file.txt", false)
	if err != nil {
		t.Fatalf("relaxed.ResolvePath(sub/file.txt) error = %v, want nil", err)
	}
	if want := filepath.Join(root, "sub", "file.txt"); resolved != want {
		t.Fatalf("relaxed.ResolvePath(sub/file.txt) = %q, want %q", resolved, want)
	}
}

// assertNotPromptablePolicyDenial fails the test unless err is a
// *PathPolicyError that cannot be turned into an approval prompt.
func assertNotPromptablePolicyDenial(t *testing.T, err error, wantSubstring string) {
	t.Helper()
	if err == nil {
		t.Fatal("ResolvePath() error = nil, want denial")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("error type = %T, want *PathPolicyError", err)
	}
	if policyErr.Promptable {
		t.Fatal("Promptable = true, want false: approval must not lift this restriction")
	}
	if !strings.Contains(err.Error(), wantSubstring) {
		t.Fatalf("error = %q, want %q", err.Error(), wantSubstring)
	}
}

// TestPathPolicy_WithoutRootContainment_KeepsBlockedPaths pins that approving a
// path outside the root does not lift configured blocked paths.
func TestPathPolicy_WithoutRootContainment_KeepsBlockedPaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{"secrets"},
	})
	relaxed := policy.WithoutRootContainment()
	_, err := relaxed.ResolvePath(filepath.Join(root, "secrets", "key.txt"), false)
	assertNotPromptablePolicyDenial(t, err, "blocked by policy")
}

// TestPathPolicy_WithoutRootContainment_KeepsWritablePaths pins that approving a
// path outside the root does not lift the writable allowlist.
func TestPathPolicy_WithoutRootContainment_KeepsWritablePaths(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		WritablePaths:   []string{"output"},
	})
	relaxed := policy.WithoutRootContainment()
	_, err := relaxed.ResolvePath(filepath.Join(root, "src", "main.go"), true)
	assertNotPromptablePolicyDenial(t, err, "writable allowlist")
	if _, err := relaxed.ResolvePath(filepath.Join(root, "output", "report.txt"), true); err != nil {
		t.Fatalf("ResolvePath(output/report.txt) error = %v, want nil inside the allowlist", err)
	}
}

// TestPathPolicy_WithoutRootContainment_KeepsPlanWriteLimits pins that approving
// a path outside the root does not lift plan-mode write limits.
func TestPathPolicy_WithoutRootContainment_KeepsPlanWriteLimits(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).
		RestrictWritesTo(filepath.Join(root, ".steiner"))
	relaxed := policy.WithoutRootContainment()
	_, err := relaxed.ResolvePath(filepath.Join(root, "src", "main.go"), true)
	assertNotPromptablePolicyDenial(t, err, "plan mode")
	if _, err := relaxed.ResolvePath(filepath.Join(root, ".steiner", "plans", "plan.yaml"), true); err != nil {
		t.Fatalf("ResolvePath(.steiner/plans/plan.yaml) error = %v, want nil inside the plan allowlist", err)
	}
}

func TestPolicy_ResolvePath_RewritesTompPath(t *testing.T) {
	sandboxTmpDir := "/var/tmp/steiner-session-123"
	// Create policy with no root constraint so sandboxTmpDir can be written to
	policy := NewPathPolicyWithSandbox("", config.PathsConfig{}, sandboxTmpDir)
	unaffected := policyVolumePath(t, "file.txt")

	tests := []struct {
		name        string
		raw         string
		want        string
		skipWindows string
	}{
		{
			name:        "bare /tmp rewrites to sandboxTmpDir",
			raw:         "/tmp",
			want:        sandboxTmpDir,
			skipWindows: "the /tmp sandbox rewrite needs an absolute /tmp",
		},
		{
			name:        "/tmp/file.txt rewrites to sandboxTmpDir/file.txt",
			raw:         "/tmp/file.txt",
			want:        filepath.Join(sandboxTmpDir, "file.txt"),
			skipWindows: "the /tmp sandbox rewrite needs an absolute /tmp",
		},
		{
			name:        "/tmp/subdir/file.txt rewrites to sandboxTmpDir/subdir/file.txt",
			raw:         "/tmp/subdir/file.txt",
			want:        filepath.Join(sandboxTmpDir, "subdir/file.txt"),
			skipWindows: "the /tmp sandbox rewrite needs an absolute /tmp",
		},
		{
			name: "non-/tmp paths are unaffected",
			raw:  unaffected,
			want: unaffected,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows != "" {
				skipOnWindows(t, tc.skipWindows)
			}
			got, err := policy.ResolvePath(tc.raw, false)
			if err != nil {
				t.Fatalf("ResolvePath(%q) error = %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ResolvePath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestResolvePathTmpIdempotent(t *testing.T) {
	tests := []struct {
		name          string
		sandboxTmpDir string
		skipWindows   string
	}{
		{
			name:          "sandboxTmpDir under /tmp",
			sandboxTmpDir: t.TempDir(),
			skipWindows:   "the /tmp sandbox rewrite needs an absolute /tmp",
		},
		{
			name:          "sandboxTmpDir outside /tmp",
			sandboxTmpDir: "/var/tmp/sandbox",
			skipWindows:   "the /tmp sandbox rewrite needs an absolute /tmp",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows != "" {
				skipOnWindows(t, tc.skipWindows)
			}
			policy := NewPathPolicyWithSandbox("", config.PathsConfig{}, tc.sandboxTmpDir)

			first, err := policy.ResolvePath("/tmp/x", false)
			if err != nil {
				t.Fatalf("ResolvePath(/tmp/x) error = %v", err)
			}
			second, err := policy.ResolvePath(first, false)
			if err != nil {
				t.Fatalf("ResolvePath(%q) error = %v", first, err)
			}
			want, err := policy.ResolvePath("/tmp/x", false)
			if err != nil {
				t.Fatalf("ResolvePath(/tmp/x) error = %v", err)
			}
			if second != want {
				t.Fatalf("ResolvePath(ResolvePath(/tmp/x)) = %q, want %q", second, want)
			}
		})
	}
}
func TestPolicy_ResolveReadPath_RewritesTompPath(t *testing.T) {
	sandboxTmpDir := "/var/tmp/steiner-session-456"
	policy := NewPathPolicyWithSandbox("/project", config.PathsConfig{}, sandboxTmpDir)
	unaffected := policyVolumePath(t, "hostname")

	tests := []struct {
		name        string
		raw         string
		want        string
		skipWindows string
	}{
		{
			name:        "bare /tmp rewrites to sandboxTmpDir",
			raw:         "/tmp",
			want:        sandboxTmpDir,
			skipWindows: "the /tmp sandbox rewrite needs an absolute /tmp",
		},
		{
			name:        "/tmp/file.txt rewrites to sandboxTmpDir/file.txt",
			raw:         "/tmp/file.txt",
			want:        filepath.Join(sandboxTmpDir, "file.txt"),
			skipWindows: "the /tmp sandbox rewrite needs an absolute /tmp",
		},
		{
			name: "non-/tmp paths are unaffected",
			raw:  unaffected,
			want: unaffected,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows != "" {
				skipOnWindows(t, tc.skipWindows)
			}
			got, err := policy.ResolveReadPath(tc.raw)
			if err != nil {
				t.Fatalf("ResolveReadPath(%q) error = %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ResolveReadPath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPolicy_TmpPath_NoRewriteWhenSandboxTmpDirEmpty(t *testing.T) {
	skipOnWindows(t, "an empty root only cleans /tmp, which changes its separators")
	// Create policy with no root constraint to test /tmp paths when sandboxTmpDir is empty
	policy := NewPathPolicy("", config.PathsConfig{})

	tests := []struct {
		name string
		raw  string
	}{
		{name: "bare /tmp unchanged", raw: "/tmp"},
		{name: "/tmp/file.txt unchanged", raw: "/tmp/file.txt"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := policy.ResolvePath(tc.raw, false)
			if err != nil {
				t.Fatalf("ResolvePath(%q) error = %v", tc.raw, err)
			}
			if got != tc.raw {
				t.Fatalf("ResolvePath(%q) = %q, want %q (unchanged)", tc.raw, got, tc.raw)
			}
		})
	}
}

// TestPathPolicy_WithVirtualTmpRequest proves the sandbox /tmp provenance
// survives the storage rewrite: a request for /tmp is recorded as virtual,
// while a request naming the storage directory stays physical.
func TestPathPolicy_WithVirtualTmpRequest(t *testing.T) {
	// A temp-dir root would put every workspace path under /tmp on a POSIX host,
	// where the rewrite prefix would match it, so the root sits off /tmp.
	root := policyVolumePath(t, "root")
	sandboxTmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", "s1")
	policy := NewPathPolicyWithSandbox(root, config.PathsConfig{}, sandboxTmpDir)

	tests := []struct {
		name        string
		raw         string
		want        bool
		skipWindows string
	}{
		{name: "bare /tmp is virtual", raw: "/tmp", want: true, skipWindows: "the virtual /tmp tree needs an absolute /tmp"},
		{name: "/tmp subpath is virtual", raw: "/tmp/sub/f.txt", want: true, skipWindows: "the virtual /tmp tree needs an absolute /tmp"},
		{name: "relative path into /tmp is virtual", raw: "../../tmp/f.txt", want: true, skipWindows: "the virtual /tmp tree needs an absolute /tmp"},
		{name: "relative storage path is physical", raw: filepath.Join(".steiner", "tmp", "sandbox-tmp", "s1", "f.txt")},
		{name: "absolute storage path is physical", raw: filepath.Join(sandboxTmpDir, "f.txt")},
		{name: "workspace path is physical", raw: "src/main.go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows != "" {
				skipOnWindows(t, tc.skipWindows)
			}
			if got := policy.WithVirtualTmpRequest(tc.raw).VirtualTmpRequest(); got != tc.want {
				t.Fatalf("WithVirtualTmpRequest(%q).VirtualTmpRequest() = %t, want %t", tc.raw, got, tc.want)
			}
		})
	}

	t.Run("policy without a sandbox tmp dir is never virtual", func(t *testing.T) {
		plain := NewPathPolicy(root, config.PathsConfig{})
		if plain.WithVirtualTmpRequest("/tmp").VirtualTmpRequest() {
			t.Fatal("policy without a sandbox tmp dir reported a virtual /tmp request")
		}
	})
}

func TestPolicy_ResolveReadPath_AllowsRegularFilesDirectoriesAndMissingPaths(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{})

	tests := []struct {
		name  string
		setup func(tmpdir string) string
	}{
		{
			name: "allows regular file",
			setup: func(tmpdir string) string {
				regPath := filepath.Join(tmpdir, "regular.txt")
				if err := os.WriteFile(regPath, []byte("data"), 0o644); err != nil {
					t.Fatalf("create regular file: %v", err)
				}
				return regPath
			},
		},
		{
			name:  "allows directory",
			setup: func(tmpdir string) string { return tmpdir },
		},
		{
			name:  "allows non-existent path",
			setup: func(tmpdir string) string { return filepath.Join(tmpdir, "nonexistent", "path.txt") },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.setup(policy.Root())
			if _, err := policy.ResolveReadPath(path); err != nil {
				t.Fatalf("ResolveReadPath(%q) error = %v, want nil", path, err)
			}
		})
	}
}

func TestPolicy_RestrictWritesTo_AllowsWritesInAllowlist(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(policy.Root(), ".steiner/plans"))

	tests := []struct {
		name string
		path string
		want string
	}{
		{
			name: "write under .steiner/plans succeeds",
			path: ".steiner/plans/step1.md",
			want: filepath.Join(root, ".steiner", "plans", "step1.md"),
		},
		{
			name: "nested write under .steiner/plans succeeds",
			path: ".steiner/plans/subdir/step2.md",
			want: filepath.Join(root, ".steiner", "plans", "subdir", "step2.md"),
		},
		{
			name: "write at .steiner/plans root succeeds",
			path: ".steiner/plans",
			want: filepath.Join(root, ".steiner", "plans"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := restricted.ResolvePath(tc.path, true)
			if err != nil {
				t.Fatalf("ResolvePath(%q, writable) error = %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("ResolvePath(%q, writable) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestPolicy_RestrictWritesTo_DeniesSrcWrites(t *testing.T) {
	policy := NewPathPolicy("/project", config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(policy.Root(), ".steiner"))

	tests := []struct {
		name string
		path string
	}{
		{
			name: "write outside allowlist denied",
			path: "src/main.go",
		},
		{
			name: "write to project root denied",
			path: "README.md",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := restricted.ResolvePath(tc.path, true)
			if err == nil {
				t.Fatalf("ResolvePath(%q, writable) = nil, want error", tc.path)
			}
			var policyErr *PathPolicyError
			if !errors.As(err, &policyErr) {
				t.Fatalf("error type = %T, want *PathPolicyError", err)
			}
			if !strings.Contains(policyErr.Reason, "plan mode") {
				t.Fatalf("Reason = %q, want to contain 'plan mode'", policyErr.Reason)
			}
		})
	}
}

func TestPolicy_RestrictWritesTo_DenialReasonListsConfigDirs(t *testing.T) {
	policy := NewPathPolicy("/project", config.PathsConfig{})
	dirs := config.PlanModeWritableDirs()
	prefixes := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		prefixes = append(prefixes, filepath.Join(policy.Root(), dir))
	}
	restricted := policy.RestrictWritesTo(prefixes...)

	_, err := restricted.ResolvePath("src/main.go", true)
	if err == nil {
		t.Fatal("ResolvePath(src/main.go, writable) = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("error type = %T, want *PathPolicyError", err)
	}
	for _, dir := range dirs {
		if !strings.Contains(policyErr.Reason, "`"+dir+"/`") {
			t.Fatalf("Reason = %q, want to contain %q", policyErr.Reason, "`"+dir+"/`")
		}
	}
}

func TestPolicy_RestrictWritesTo_AllowsRootSubtree(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(policy.Root(), ".steiner"))

	tests := []struct {
		name string
		path string
		want string
	}{
		{
			name: "write at .steiner root succeeds",
			path: ".steiner",
			want: filepath.Join(root, ".steiner"),
		},
		{
			name: "write to .steiner/home succeeds",
			path: ".steiner/home/note.txt",
			want: filepath.Join(root, ".steiner", "home", "note.txt"),
		},
		{
			name: "write to .steiner/plans succeeds",
			path: ".steiner/plans/plan.md",
			want: filepath.Join(root, ".steiner", "plans", "plan.md"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := restricted.ResolvePath(tc.path, true)
			if err != nil {
				t.Fatalf("ResolvePath(%q, writable) error = %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("ResolvePath(%q, writable) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestPolicy_RestrictWritesTo_ReadUnaffected(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(policy.Root(), ".steiner/plans"))

	tests := []struct {
		name string
		path string
		want string
	}{
		{
			name: "read from src/main.go succeeds",
			path: "src/main.go",
			want: filepath.Join(root, "src", "main.go"),
		},
		{
			name: "read from README succeeds",
			path: "README.md",
			want: filepath.Join(root, "README.md"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := restricted.ResolvePath(tc.path, false)
			if err != nil {
				t.Fatalf("ResolvePath(%q, read-only) error = %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("ResolvePath(%q, read-only) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestPolicy_RestrictWritesTo_BuildModeUnaffected(t *testing.T) {
	root := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(policy.Root(), ".steiner/plans"))

	// Clear the write allowlist to simulate build mode behavior (no restriction)
	unrestricted := PathPolicy{
		root:            restricted.root,
		sandboxTmpDir:   restricted.sandboxTmpDir,
		projectRootOnly: restricted.projectRootOnly,
		blockedPaths:    restricted.blockedPaths,
		writablePaths:   restricted.writablePaths,
		writeAllowlist:  nil, // Empty allowlist = no restriction
	}

	got, err := unrestricted.ResolvePath("src/main.go", true)
	if err != nil {
		t.Fatalf("ResolvePath with no writeAllowlist error = %v", err)
	}
	if want := filepath.Join(root, "src", "main.go"); got != want {
		t.Fatalf("ResolvePath() = %q, want %q", got, want)
	}
}

func TestPolicy_ResolvePath_ProjectRootOnlyDisabled(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")

	tests := []struct {
		name            string
		projectRootOnly bool
		wantErr         bool
	}{
		{name: "enforced", projectRootOnly: true, wantErr: true},
		{name: "disabled", projectRootOnly: false, wantErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: tc.projectRootOnly})
			got, err := policy.ResolvePath(outside, false)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolvePath(%q) = %q, want error", outside, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolvePath(%q) error = %v", outside, err)
			}
			if got != outside {
				t.Fatalf("ResolvePath() = %q, want %q", got, outside)
			}
		})
	}
}

func TestPolicy_ResolvePath_RejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	link := filepath.Join(root, "escape")
	mustSymlink(t, outsideDir, link)

	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})

	tests := []struct {
		name     string
		path     string
		writable bool
	}{
		{name: "read through symlink", path: filepath.Join(link, "secret.txt"), writable: false},
		{name: "write through symlink", path: filepath.Join(link, "new.txt"), writable: true},
		{name: "write to symlinked dir", path: link, writable: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := policy.ResolvePath(tc.path, tc.writable)
			if err == nil {
				t.Fatalf("ResolvePath(%q) = %q, want error", tc.path, got)
			}
			var policyErr *PathPolicyError
			if !errors.As(err, &policyErr) {
				t.Fatalf("ResolvePath(%q) error = %v, want *PathPolicyError", tc.path, err)
			}
			if !policyErr.Promptable {
				t.Fatalf("ResolvePath(%q) Promptable = false, want true", tc.path)
			}
		})
	}
}

func TestPolicy_ResolveReadPath_RejectsResolvedBlockedPaths(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "secrets")
	outside := t.TempDir()
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatalf("mkdir blocked directory: %v", err)
	}
	mustSymlink(t, blocked, filepath.Join(outside, "into-blocked"))
	policy := NewPathPolicy(root, config.PathsConfig{BlockedPaths: []string{"secrets"}})
	path := filepath.Join(outside, "into-blocked", "secret.txt")
	if _, err := policy.ResolveReadPath(path); err == nil {
		t.Fatalf("ResolveReadPath(%q) = nil, want blocked-path error", path)
	}
}

func TestPolicy_ResolvePath_RejectsWritableSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writable := filepath.Join(root, "output")
	if err := os.Mkdir(writable, 0o755); err != nil {
		t.Fatalf("mkdir writable directory: %v", err)
	}
	mustSymlink(t, outside, filepath.Join(writable, "escape"))
	mustSymlink(t, writable, filepath.Join(root, "other"))

	policy := NewPathPolicy(root, config.PathsConfig{WritablePaths: []string{"output"}})
	for _, path := range []string{
		filepath.Join(writable, "escape", "new.txt"),
		filepath.Join(root, "other", "new.txt"),
	} {
		if _, err := policy.ResolvePath(path, true); err == nil {
			t.Fatalf("ResolvePath(%q, writable) = nil, want writable-path error", path)
		}
	}
}

func TestPolicy_ResolvePath_AllowsSymlinkWithinRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "real", "file.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	mustSymlink(t, filepath.Join(root, "real"), filepath.Join(root, "link"))

	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	path := filepath.Join(root, "link", "file.txt")
	if _, err := policy.ResolvePath(path, true); err != nil {
		t.Fatalf("ResolvePath(%q) error = %v", path, err)
	}
}

func TestPolicy_RestrictWritesTo_DeniesSymlinkedAllowlistParent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real", "plans"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	mustSymlink(t, filepath.Join(root, "real"), filepath.Join(root, ".steiner"))

	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(root, ".steiner", "plans"))
	_, err := restricted.ResolvePath(filepath.Join(root, ".steiner", "plans", "plan.md"), true)
	if err == nil {
		t.Fatal("write through symlinked allowlist parent = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) || policyErr.Promptable {
		t.Fatalf("error = %v, want non-promptable *PathPolicyError", err)
	}
}

func TestPolicy_RestrictWritesTo_DeniesSymlinkedAllowlistLeaf(t *testing.T) {
	root := t.TempDir()
	plans := filepath.Join(root, ".steiner", "plans")
	if err := os.MkdirAll(plans, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "source"), 0o755); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	mustSymlink(t, filepath.Join(root, "source"), filepath.Join(plans, "link"))

	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(plans)
	_, err := restricted.ResolvePath(filepath.Join(plans, "link", "plan.md"), true)
	if err == nil {
		t.Fatal("write through symlinked allowlist leaf = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) || policyErr.Promptable {
		t.Fatalf("error = %v, want non-promptable *PathPolicyError", err)
	}
}

func TestPolicy_RestrictWritesTo_DeniesDanglingSymlinkLeaf(t *testing.T) {
	root := t.TempDir()
	plans := filepath.Join(root, ".steiner", "plans")
	if err := os.MkdirAll(plans, 0o755); err != nil {
		t.Fatalf("mkdir plans: %v", err)
	}
	link := filepath.Join(plans, "dangling")
	mustSymlink(t, filepath.Join(root, "missing"), link)

	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(plans)
	_, err := restricted.ResolvePath(filepath.Join(plans, "dangling"), true)
	if err == nil {
		t.Fatal("write through dangling leaf symlink = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) || policyErr.Promptable {
		t.Fatalf("error = %v, want non-promptable *PathPolicyError", err)
	}
}

func TestPolicy_RestrictWritesTo_DeniesDanglingNestedSymlink(t *testing.T) {
	root := t.TempDir()
	plans := filepath.Join(root, ".steiner", "plans")
	if err := os.MkdirAll(plans, 0o755); err != nil {
		t.Fatalf("mkdir plans: %v", err)
	}
	link := filepath.Join(plans, "nested")
	mustSymlink(t, filepath.Join(root, "missing"), link)

	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(plans)
	_, err := restricted.ResolvePath(filepath.Join(plans, "nested", "plan.md"), true)
	if err == nil {
		t.Fatal("write through dangling nested symlink = nil, want error")
	}
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) || policyErr.Promptable {
		t.Fatalf("error = %v, want non-promptable *PathPolicyError", err)
	}
}

func TestPolicy_RestrictWritesTo_DeniesExternalSymlinkRegardlessOfProjectRootOnly(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	plans := filepath.Join(root, ".steiner", "plans")
	if err := os.MkdirAll(plans, 0o755); err != nil {
		t.Fatalf("mkdir plans: %v", err)
	}
	mustSymlink(t, outside, filepath.Join(plans, "escape"))

	for _, projectRootOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("project_root_only=%t", projectRootOnly), func(t *testing.T) {
			policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: projectRootOnly})
			restricted := policy.RestrictWritesTo(plans)
			_, err := restricted.ResolvePath(filepath.Join(plans, "escape", "file.txt"), true)
			if err == nil {
				t.Fatal("write through external symlink = nil, want error")
			}
			var policyErr *PathPolicyError
			if !errors.As(err, &policyErr) || policyErr.Promptable {
				t.Fatalf("error = %v, want non-promptable *PathPolicyError", err)
			}
		})
	}
}

func TestPolicy_RestrictWritesTo_AllowsMissingRootAndDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing-root")
	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(root, ".steiner", "plans"))
	path := filepath.Join(root, ".steiner", "plans", "new", "plan.md")
	if _, err := restricted.ResolvePath(path, true); err != nil {
		t.Fatalf("ResolvePath(%q) error = %v", path, err)
	}
}

func TestPolicy_RestrictWritesTo_AllowsSymlinkedRoot(t *testing.T) {
	realRoot := t.TempDir()
	root := filepath.Join(t.TempDir(), "project")
	mustSymlink(t, realRoot, root)

	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(filepath.Join(root, ".steiner", "plans"))
	path := filepath.Join(root, ".steiner", "plans", "plan.md")
	if _, err := restricted.ResolvePath(path, true); err != nil {
		t.Fatalf("ResolvePath(%q) error = %v", path, err)
	}
}

func TestPolicy_RestrictWritesTo_ReadsIgnoreSymlinkGate(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "file.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	plans := filepath.Join(root, ".steiner", "plans")
	if err := os.MkdirAll(plans, 0o755); err != nil {
		t.Fatalf("mkdir plans: %v", err)
	}
	link := filepath.Join(plans, "link")
	mustSymlink(t, outside, link)

	policy := NewPathPolicy(root, config.PathsConfig{})
	restricted := policy.RestrictWritesTo(plans)
	if _, err := restricted.ResolvePath(filepath.Join(link, "file.txt"), false); err != nil {
		t.Fatalf("ResolvePath(read %q) error = %v, want nil", link, err)
	}
}

func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("eval symlinks %q: %v", path, err)
	}
	return resolved
}

func TestPathPolicy_ExtraRootsCanonicalization(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	extraResolved := mustEvalSymlinks(t, extra)
	alias := filepath.Join(t.TempDir(), "extra-link")
	mustSymlink(t, extra, alias)
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	regularFile := filepath.Join(t.TempDir(), "regular.txt")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}
	fileLink := filepath.Join(t.TempDir(), "file-link")
	mustSymlink(t, regularFile, fileLink)

	// A relative path that would exist if anchored to the process cwd must
	// still be rejected. Use a directory distinct from every accepted root.
	relativeDir := t.TempDir()
	relativeResolved := mustEvalSymlinks(t, relativeDir)
	t.Chdir(filepath.Dir(relativeDir))
	relative := filepath.Base(relativeDir)
	relativeTarget := filepath.Join(relativeResolved, "file.txt")

	roots := []string{
		extra,
		alias,
		extraResolved + string(filepath.Separator),
		"   ",
		filepath.Join(t.TempDir(), "missing"),
		root,
		nested,
		filepath.Dir(root),
		relative,
		regularFile,
		fileLink,
	}
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).WithExtraRoots(roots)

	roots[0] = alias
	got := policy.ExtraRoots()
	if len(got) != 1 || got[0] != extraResolved {
		t.Fatalf("ExtraRoots() = %q, want [%q]", got, extraResolved)
	}
	for _, root := range got {
		if root == relativeResolved {
			t.Fatalf("ExtraRoots() = %q, relative root %q must be rejected", got, relativeResolved)
		}
	}
	if got := NewPathPolicy(root, config.PathsConfig{}).ExtraRoots(); got != nil {
		t.Fatalf("ExtraRoots() on base policy = %q, want nil", got)
	}
	if got := policy.WithExtraRoots(nil).ExtraRoots(); got != nil {
		t.Fatalf("ExtraRoots() after WithExtraRoots(nil) = %q, want nil", got)
	}
	// Mutating the returned slice must not change the policy.
	got[0] = alias
	if next := policy.ExtraRoots(); len(next) != 1 || next[0] != extraResolved {
		t.Fatalf("ExtraRoots() after caller mutation = %q, want [%q]", next, extraResolved)
	}
	// A skipped ancestor root must not widen access to the project root's parent.
	sibling := filepath.Join(filepath.Dir(root), "sibling.txt")
	_, err := policy.ResolvePath(sibling, false)
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) || !policyErr.Promptable {
		t.Fatalf("ResolvePath(%q) error = %v, want promptable outside-root error", sibling, err)
	}
	for _, dropped := range []string{regularFile, fileLink, relativeTarget} {
		_, err := policy.ResolvePath(dropped, true)
		var policyErr *PathPolicyError
		if !errors.As(err, &policyErr) || !policyErr.Promptable {
			t.Fatalf("ResolvePath(%q) error = %v, want promptable outside-root error", dropped, err)
		}
	}
}

func TestPolicy_ResolvePath_AllowsExtraRoot(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	file := filepath.Join(extra, "sub", "file.txt")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(file, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).WithExtraRoots([]string{extra})

	for _, writable := range []bool{false, true} {
		got, err := policy.ResolvePath(file, writable)
		if err != nil {
			t.Fatalf("ResolvePath(%q, %t) error = %v, want nil", file, writable, err)
		}
		if got != file {
			t.Fatalf("ResolvePath(%q, %t) = %q, want %q", file, writable, got, file)
		}
	}
	allowed, err := policy.allowed(file, false)
	if err != nil || !allowed {
		t.Fatalf("allowed(%q, false) = (%t, %v), want (true, nil)", file, allowed, err)
	}
	if err := policy.ensureAllowed(file, false); err != nil {
		t.Fatalf("ensureAllowed(%q, false) error = %v, want nil", file, err)
	}
}

func TestPolicy_ResolvePath_ExtraRootOutsideRemainsPromptable(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	other := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).WithExtraRoots([]string{extra})
	path := filepath.Join(other, "file.txt")
	_, err := policy.ResolvePath(path, false)
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) || !policyErr.Promptable {
		t.Fatalf("ResolvePath(%q) error = %v, want promptable outside-root error", path, err)
	}
	if !strings.Contains(err.Error(), "outside project root") {
		t.Fatalf("ResolvePath(%q) error = %q, want outside project root", path, err)
	}
}

func TestPolicy_ResolvePath_ExtraRootRelativeAnchorsPrimary(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).WithExtraRoots([]string{extra})
	got, err := policy.ResolvePath("sub/file.txt", false)
	if err != nil {
		t.Fatalf("ResolvePath(sub/file.txt) error = %v", err)
	}
	want := filepath.Join(root, "sub", "file.txt")
	if got != want {
		t.Fatalf("ResolvePath(sub/file.txt) = %q, want %q", got, want)
	}
}

func TestPolicy_RestrictWritesTo_DeniesExtraRootWrites(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).
		WithExtraRoots([]string{extra}).
		RestrictWritesTo(root)
	extraPath := filepath.Join(extra, "plan.txt")
	_, err := policy.ResolvePath(extraPath, true)
	assertNotPromptablePolicyDenial(t, err, "plan mode")
	if _, err := policy.ResolvePath(filepath.Join(root, "plan.txt"), true); err != nil {
		t.Fatalf("ResolvePath(root plan.txt) error = %v, want nil", err)
	}
	if _, err := policy.ResolvePath(extraPath, false); err != nil {
		t.Fatalf("ResolvePath(extra read) error = %v, want nil", err)
	}
}

func TestPolicy_ResolvePath_ExtraRootRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	link := filepath.Join(extra, "escape")
	mustSymlink(t, outside, link)
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).WithExtraRoots([]string{extra})

	path := filepath.Join(link, "secret.txt")
	for _, writable := range []bool{false, true} {
		_, err := policy.ResolvePath(path, writable)
		var policyErr *PathPolicyError
		if !errors.As(err, &policyErr) || !policyErr.Promptable {
			t.Fatalf("ResolvePath(%q, %t) error = %v, want promptable outside-root error", path, writable, err)
		}
	}
}

func TestPolicy_ResolvePath_ExtraRootSymlinkAliasResolvesCanonically(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	extraResolved := mustEvalSymlinks(t, extra)
	alias := filepath.Join(t.TempDir(), "extra-link")
	mustSymlink(t, extra, alias)
	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true}).WithExtraRoots([]string{alias})
	if got := policy.ExtraRoots(); len(got) != 1 || got[0] != extraResolved {
		t.Fatalf("ExtraRoots() = %q, want [%q]", got, extraResolved)
	}
	for _, path := range []string{
		filepath.Join(alias, "file.txt"),
		filepath.Join(extra, "file.txt"),
	} {
		if _, err := policy.ResolvePath(path, false); err != nil {
			t.Fatalf("ResolvePath(%q) error = %v, want nil", path, err)
		}
	}
}

func TestPolicy_ExtraRoots_KeepBlockedAndWritablePaths(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	blocked := filepath.Join(extra, "secrets")
	out := filepath.Join(extra, "out")
	for _, dir := range []string{blocked, out} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %q: %v", dir, err)
		}
	}
	policy := NewPathPolicy(root, config.PathsConfig{
		ProjectRootOnly: true,
		BlockedPaths:    []string{blocked},
		WritablePaths:   []string{out},
	}).WithExtraRoots([]string{extra})

	_, err := policy.ResolvePath(filepath.Join(blocked, "key.txt"), false)
	assertNotPromptablePolicyDenial(t, err, "blocked by policy")

	other := filepath.Join(extra, "other.txt")
	_, err = policy.ResolvePath(other, true)
	assertNotPromptablePolicyDenial(t, err, "writable allowlist")
	if _, err := policy.ResolvePath(filepath.Join(out, "report.txt"), true); err != nil {
		t.Fatalf("ResolvePath(out/report.txt) error = %v, want nil", err)
	}
	if _, err := policy.ResolvePath(other, false); err != nil {
		t.Fatalf("ResolvePath(other.txt read) error = %v, want nil", err)
	}
}
