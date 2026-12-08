package builtin

import (
	"path/filepath"
	"testing"
)

// These tests resolve real absolute paths under a temp directory so that
// filepath.IsAbs and filepath.Clean agree across platforms.

func TestAbsWorkspacePath(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "project")

	t.Run("relative path resolves against workDir", func(t *testing.T) {
		got, err := absWorkspacePath(workDir, "subdir/file.txt")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(workDir, "subdir", "file.txt")
		if got != want {
			t.Errorf("absWorkspacePath = %q, want %q", got, want)
		}
	})

	t.Run("absolute path stays absolute", func(t *testing.T) {
		p := filepath.Join(root, "other", "file.txt")
		got, err := absWorkspacePath(workDir, p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := p
		if got != want {
			t.Errorf("absWorkspacePath = %q, want %q", got, want)
		}
	})

	t.Run("absolute path with dots is cleaned", func(t *testing.T) {
		p := filepath.ToSlash(filepath.Join(root, "other")) + "/../dir/./file.txt"
		got, err := absWorkspacePath(workDir, p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(root, "dir", "file.txt")
		if got != want {
			t.Errorf("absWorkspacePath = %q, want %q", got, want)
		}
	})

	t.Run("empty path defaults to workDir", func(t *testing.T) {
		got, err := absWorkspacePath(workDir, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Clean(workDir)
		if got != want {
			t.Errorf("absWorkspacePath = %q, want %q", got, want)
		}
	})

	t.Run("whitespace path defaults to workDir", func(t *testing.T) {
		got, err := absWorkspacePath(workDir, "  ")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Clean(workDir)
		if got != want {
			t.Errorf("absWorkspacePath = %q, want %q", got, want)
		}
	})

	t.Run("empty path with empty workDir returns error", func(t *testing.T) {
		_, err := absWorkspacePath("", "")
		if err == nil {
			t.Fatal("expected error for empty path and empty workDir")
		}
	})

	t.Run("relative path with empty workDir returns error", func(t *testing.T) {
		_, err := absWorkspacePath("", "some/file.txt")
		if err == nil {
			t.Fatal("expected error for relative path without workDir")
		}
	})

	t.Run("dot relative path resolves against workDir", func(t *testing.T) {
		got, err := absWorkspacePath(workDir, "./file.txt")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(workDir, "file.txt")
		if got != want {
			t.Errorf("absWorkspacePath = %q, want %q", got, want)
		}
	})
}

func TestRelDisplayPath(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "project")

	t.Run("returns relative path when under workDir", func(t *testing.T) {
		got := relDisplayPath(workDir, filepath.Join(workDir, "subdir", "file.txt"))
		want := filepath.Join("subdir", "file.txt")
		if got != want {
			t.Errorf("relDisplayPath = %q, want %q", got, want)
		}
	})

	t.Run("returns path as-is when not under workDir", func(t *testing.T) {
		got := relDisplayPath(workDir, filepath.Join(root, "other", "file.txt"))
		want := filepath.Join("..", "other", "file.txt")
		if got != want {
			t.Errorf("relDisplayPath = %q, want %q", got, want)
		}
	})

	t.Run("returns empty when path is empty", func(t *testing.T) {
		got := relDisplayPath(workDir, "")
		if got != "" {
			t.Errorf("relDisplayPath = %q, want empty", got)
		}
	})

	t.Run("returns path as-is when workDir is empty", func(t *testing.T) {
		p := filepath.Join(workDir, "file.txt")
		got := relDisplayPath("", p)
		want := p
		if got != want {
			t.Errorf("relDisplayPath = %q, want %q", got, want)
		}
	})

	t.Run("returns dot for exact match", func(t *testing.T) {
		got := relDisplayPath(workDir, workDir)
		want := "."
		if got != want {
			t.Errorf("relDisplayPath = %q, want %q", got, want)
		}
	})

	t.Run("platform-specific path separator", func(t *testing.T) {
		sep := string(filepath.Separator)
		got := relDisplayPath(workDir+sep+"src", workDir+sep+"src"+sep+"main.go")
		want := "main.go"
		if got != want {
			t.Errorf("relDisplayPath = %q, want %q", got, want)
		}
	})
}
