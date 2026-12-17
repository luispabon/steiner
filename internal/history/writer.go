// Package history persists local prompt history.
package history

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/fsatomic"
)

// maxEntries is the number of most recent prompts retained on disk.
const maxEntries = 50

// Writer persists prompt history to a local file shared by concurrent
// steiner processes.
type Writer struct {
	mu              sync.Mutex // serialises calls within this process
	path            string
	warnUnsupported sync.Once // reports a degraded lock once per writer
}

// NewWriter opens or creates a history file at the given path.
func NewWriter(path string) (*Writer, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create history dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open history file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close history file: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		slog.Warn("history: cannot tighten file permissions", "file", path, "error", err)
	}
	return &Writer{path: path}, nil
}

// lockPath returns the path of the stable sibling file used for locking.
// The lock binds to the file opened at acquisition time, and the data file is
// replaced on every rename (see trim), so the lock must live on a stable
// sibling file rather than the data file itself.
func (w *Writer) lockPath() string {
	return w.path + ".lock"
}

// withLock serialises fn against this process (via mu) and against other
// processes (via a cross-process lock on the stable sibling lock file).
func (w *Writer) withLock(fn func() error) error {
	return w.withLockContext(context.Background(), fn)
}

// withLockContext is withLock with a caller-supplied context that bounds how
// long it waits for another process's lock.
func (w *Writer) withLockContext(ctx context.Context, fn func() error) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	lock, err := acquireHistoryLock(ctx, w.lockPath())
	if err != nil {
		return fmt.Errorf("lock history: %w", err)
	}
	w.warnUnsupportedLock(lock)

	fnErr := fn()

	var releaseErr error
	if err := lock.Release(); err != nil {
		releaseErr = fmt.Errorf("release history lock: %w", err)
	}

	return errors.Join(fnErr, releaseErr)
}

// Record appends a prompt to the history file and trims the file to the
// recent limit.
func (w *Writer) Record(prompt string) error {
	if prompt == "" {
		return nil
	}
	escaped := strings.ReplaceAll(prompt, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\t", "\\t")
	escaped = strings.ReplaceAll(escaped, "\n", "\\n")
	line := time.Now().Format(time.RFC3339) + "\t" + escaped + "\n"

	return w.withLock(func() error {
		f, err := os.OpenFile(w.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return fmt.Errorf("open history file: %w", err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close() //nolint:errcheck // best-effort close on write failure
			return fmt.Errorf("append history entry: %w", err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close() //nolint:errcheck // best-effort close on sync failure
			return fmt.Errorf("sync history file: %w", err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("close history file: %w", err)
		}
		if err := os.Chmod(w.path, 0o600); err != nil {
			slog.Warn("history: cannot tighten file permissions", "file", w.path, "error", err)
		}
		return w.trim()
	})
}

// historyLines splits history file data into records, dropping the trailing
// empty element a final newline produces.
func historyLines(data []byte) []string {
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// trim keeps only the most recent maxEntries lines of the history file. It
// must be called with the lock held.
func (w *Writer) trim() error {
	data, err := os.ReadFile(w.path)
	if err != nil {
		return fmt.Errorf("read history file: %w", err)
	}
	lines := historyLines(data)
	if len(lines) <= maxEntries {
		return nil
	}
	lines = lines[len(lines)-maxEntries:]

	out := []byte(strings.Join(lines, "\n") + "\n")
	if err := fsatomic.WriteFile(w.path, out, 0o600); err != nil {
		return fmt.Errorf("write history file: %w", err)
	}
	return nil
}

// Path returns the configured history file path.
func (w *Writer) Path() string {
	return w.path
}

// historyUnescaper reverses Record's escaping in a single pass, so an escaped
// backslash before n or t is not re-read as a newline or tab escape.
var historyUnescaper = strings.NewReplacer("\\\\", "\\", "\\n", "\n", "\\t", "\t")

// Load reads the stored prompts from the history file.
func (w *Writer) Load() ([]string, error) {
	var prompts []string
	err := w.withLock(func() error {
		data, err := os.ReadFile(w.path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("read history file: %w", err)
		}
		for _, line := range historyLines(data) {
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) != 2 {
				continue
			}
			prompt := parts[1]
			prompt = historyUnescaper.Replace(prompt)
			prompts = append(prompts, prompt)
		}
		if len(prompts) > maxEntries {
			prompts = prompts[len(prompts)-maxEntries:]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return prompts, nil
}
