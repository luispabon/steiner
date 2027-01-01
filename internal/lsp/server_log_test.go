package lsp

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/luispabon/steiner/internal/logrotate"
)

func TestLSPServerLogPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty input", input: "", want: ""},
		{name: "whitespace only", input: "   ", want: ""},
		{name: "with .log extension", input: "foo.log", want: "foo-lsp.log"},
		{name: "absolute path with .log extension", input: "/tmp/test.log", want: "/tmp/test-lsp.log"},
		{name: "path with directory", input: "/var/log/session.log", want: "/var/log/session-lsp.log"},
		{name: "no extension", input: "myfile", want: "myfile-lsp.log"},
		{name: "other extension", input: "session.jsonl", want: "session-lsp.jsonl"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ServerLogPath(tt.input)
			if got != tt.want {
				t.Errorf("ServerLogPath(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestNewLSPServerLogWriter(t *testing.T) {
	t.Parallel()
	t.Run("no-op for empty path", func(t *testing.T) {
		w, err := NewServerLogWriter("")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if _, ok := w.(*noOpWriteCloser); !ok {
			t.Errorf("expected *noOpWriteCloser, got %T", w)
		}
	})

	t.Run("file created on disk for valid path", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "server.log")
		w, err := NewServerLogWriter(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		defer w.Close() //nolint:errcheck

		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("expected log file to exist on disk: %v", statErr)
		}
	})

	t.Run("creates parent directories", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "nested", "deep", "server.log")
		w, err := NewServerLogWriter(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		defer w.Close() //nolint:errcheck

		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("expected log file to exist in nested directory: %v", statErr)
		}
	})

	t.Run("unconditionally secures existing directory", func(t *testing.T) {
		dir := t.TempDir()
		logDir := filepath.Join(dir, "logs")
		path := filepath.Join(logDir, "server.log")
		if err := os.Mkdir(logDir, 0o755); err != nil {
			t.Fatalf("mkdir logs: %v", err)
		}

		w, err := NewServerLogWriter(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		defer w.Close() //nolint:errcheck

		info, err := os.Stat(logDir)
		if err != nil {
			t.Fatalf("stat logs dir: %v", err)
		}
		// Windows synthesizes mode bits; privacy comes from the directory's ACLs.
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Errorf("logs dir mode = 0o%o, want 0o700", info.Mode().Perm())
		}

		info, err = os.Stat(path)
		if err != nil {
			t.Fatalf("stat file: %v", err)
		}
		// Windows synthesizes mode bits; privacy comes from the file's ACLs.
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("file mode = 0o%o, want 0o600", info.Mode().Perm())
		}
	})

	t.Run("exact permissions", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "nested", "server.log")
		w, err := NewServerLogWriter(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		defer w.Close() //nolint:errcheck

		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat file: %v", err)
		}
		// Windows synthesizes mode bits; privacy comes from the file's ACLs.
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("file mode = 0o%o, want 0o600", info.Mode().Perm())
		}

		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatalf("stat dir: %v", err)
		}
		// Windows synthesizes mode bits; privacy comes from the directory's ACLs.
		if runtime.GOOS != "windows" && dirInfo.Mode().Perm() != 0o700 {
			t.Errorf("dir mode = 0o%o, want 0o700", dirInfo.Mode().Perm())
		}
	})
}

// TestNewServerLogWriterRotatesOversizedLog pins rotate-on-open: a server log
// already at the rotation cap becomes path.1 and the writer starts fresh.
func TestNewServerLogWriterRotatesOversizedLog(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "server.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed log file: %v", err)
	}
	if err := os.Truncate(path, logrotate.DefaultMaxBytes); err != nil {
		t.Fatalf("grow log file: %v", err)
	}

	w, err := NewServerLogWriter(path)
	if err != nil {
		t.Fatalf("NewServerLogWriter() error = %v", err)
	}
	defer w.Close() //nolint:errcheck

	rotated, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("stat rotated log: %v", err)
	}
	if rotated.Size() != logrotate.DefaultMaxBytes {
		t.Errorf("rotated log size = %d, want %d", rotated.Size(), logrotate.DefaultMaxBytes)
	}
	fresh, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat fresh log: %v", err)
	}
	if fresh.Size() != 0 {
		t.Errorf("fresh log size = %d, want 0", fresh.Size())
	}
}
