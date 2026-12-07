//go:build windows

package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOpenStreamFileFollowsSymlink covers the pre-os.Root contract: a stream
// path that is a symlink still opens its target, including an absolute link that
// os.Root alone refuses as escaping its root, and a dangling link whose target
// the open creates.
func TestOpenStreamFileFollowsSymlink(t *testing.T) {
	tests := []struct {
		name string
		seed bool
	}{
		{name: "existing target", seed: true},
		{name: "dangling link"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(t.TempDir(), "cache.jsonl")
			if tt.seed {
				if err := os.WriteFile(target, []byte("seed\n"), 0o600); err != nil {
					t.Fatalf("seed target: %v", err)
				}
			}
			link := filepath.Join(dir, "cache.jsonl")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("create symlink: %v", err)
			}

			file, err := openStreamFile(link)
			if err != nil {
				t.Fatalf("openStreamFile(symlink) error = %v", err)
			}
			if _, err := file.Write([]byte("probe\n")); err != nil {
				t.Fatalf("write through symlinked stream: %v", err)
			}
			if err := file.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}

			data, err := os.ReadFile(target)
			if err != nil {
				t.Fatalf("read symlink target: %v", err)
			}
			if !strings.HasSuffix(string(data), "probe\n") {
				t.Errorf("target contents = %q, want the probe record appended through the link", data)
			}
		})
	}
}
