//go:build unix

package tool

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestPolicy_ResolveReadPath_RejectsSpecialFiles(t *testing.T) {
	policy := NewPathPolicy(t.TempDir(), config.PathsConfig{})

	tests := []struct {
		name    string
		setup   func(tmpdir string) string
		wantErr bool
	}{
		{
			name: "rejects FIFO",
			setup: func(tmpdir string) string {
				fifoPath := filepath.Join(tmpdir, "fifo")
				if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
					t.Skip("Mkfifo unsupported on this platform")
				}
				return fifoPath
			},
			wantErr: true,
		},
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
		{
			name: "rejects symlink to FIFO",
			setup: func(tmpdir string) string {
				fifoPath := filepath.Join(tmpdir, "real_fifo")
				if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
					t.Skip("Mkfifo unsupported on this platform")
				}
				linkPath := filepath.Join(tmpdir, "link_to_fifo")
				if err := os.Symlink(fifoPath, linkPath); err != nil {
					t.Fatalf("create symlink: %v", err)
				}
				return linkPath
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.setup(policy.Root())
			_, err := policy.ResolveReadPath(path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolveReadPath(%q) = nil, want error", path)
				}
				var policyErr *PathPolicyError
				if !errors.As(err, &policyErr) {
					t.Fatalf("error type = %T, want *PathPolicyError", err)
				}
			} else if err != nil {
				t.Fatalf("ResolveReadPath(%q) error = %v, want nil", path, err)
			}
		})
	}
}

// TestPolicy_ResolveReadEntryPath_AllowsSpecialFilesButHonorsBlockedPaths
// proves listing a special file is allowed while reading it is denied, and
// that blocked paths still deny both.
func TestPolicy_ResolveReadEntryPath_AllowsSpecialFilesButHonorsBlockedPaths(t *testing.T) {
	root := t.TempDir()
	fifo := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("Mkfifo unsupported: %v", err)
	}
	blockedDir := filepath.Join(root, "secrets")
	if err := os.Mkdir(blockedDir, 0o755); err != nil {
		t.Fatalf("mkdir blocked dir: %v", err)
	}
	blockedFifo := filepath.Join(blockedDir, "pipe")
	if err := syscall.Mkfifo(blockedFifo, 0o600); err != nil {
		t.Skipf("Mkfifo unsupported: %v", err)
	}

	policy := NewPathPolicy(root, config.PathsConfig{BlockedPaths: []string{"secrets"}})

	if _, err := policy.ResolveReadPath(fifo); err == nil {
		t.Fatalf("ResolveReadPath(%q) = nil error, want special-file denial", fifo)
	}
	if _, err := policy.ResolveReadEntryPath(fifo); err != nil {
		t.Fatalf("ResolveReadEntryPath(%q) error = %v, want nil", fifo, err)
	}
	if _, err := policy.ResolveReadEntryPath(blockedFifo); err == nil {
		t.Fatalf("ResolveReadEntryPath(%q) = nil error, want blocked-path denial", blockedFifo)
	}
}

// TestPolicy_ValidateToolInput_OutsideSpecialFileFailsClosed proves a device,
// pipe, or socket outside the project root is denied without a prompt: approving
// the project-root relaxation could never make it writable.
func TestPolicy_ValidateToolInput_OutsideSpecialFileFailsClosed(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	fifo := filepath.Join(outside, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("Mkfifo unsupported: %v", err)
	}

	policy := NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	_, err := policy.ValidateToolInput("mutate", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": fifo, "content": "x"},
		},
	})
	var policyErr *PathPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("ValidateToolInput(%q) error = %v, want *PathPolicyError", fifo, err)
	}
	if policyErr.Promptable {
		t.Fatalf("Promptable = true for outside special file, want false: %v", policyErr)
	}
	if !strings.Contains(policyErr.Error(), "is not a regular file") {
		t.Fatalf("Error() = %q, want 'is not a regular file'", policyErr.Error())
	}
}
