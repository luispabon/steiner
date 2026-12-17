package session

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// HistoryPath returns the absolute path of the history archive for session id.
// The file is created by AppendHistory and may not exist yet.
func (s *Store) HistoryPath(id string) (string, error) {
	sessionDir, err := safeSessionDir(s.dir, id)
	if err != nil {
		return "", fmt.Errorf("validate session id: %w", err)
	}
	path, err := filepath.Abs(filepath.Join(sessionDir, historyFile))
	if err != nil {
		return "", fmt.Errorf("resolve history path: %w", err)
	}
	return path, nil
}

// AppendHistory appends chunk to the history archive for session id, creating
// the session directory and file as needed. header is written before chunk only
// when the file is new or empty. Existing directory and file modes are tightened
// to dirMode and fileMode on a best-effort basis: chmod failures are logged and
// do not fail the append. It returns the archive's absolute path.
func (s *Store) AppendHistory(id, header, chunk string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.HistoryPath(id)
	if err != nil {
		return "", fmt.Errorf("append history: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return "", fmt.Errorf("append history: create session directory: %w", err)
	}
	if err := chmod(filepath.Dir(path), dirMode); err != nil {
		slog.Warn("session store: cannot tighten session directory permissions", "dir", filepath.Dir(path), "error", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, fileMode)
	if err != nil {
		return "", fmt.Errorf("append history: open file: %w", err)
	}
	if err := fchmod(f, fileMode); err != nil {
		slog.Warn("session store: cannot tighten history file permissions", "file", path, "error", err)
	}
	err = writeHistoryChunk(f, header, chunk)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("append history: %w", err)
	}
	return path, nil
}

// writeHistoryChunk writes header then chunk to f and syncs f to disk before
// returning. The header is skipped when f already has content.
func writeHistoryChunk(f *os.File, header, chunk string) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat history file: %w", err)
	}
	if info.Size() == 0 {
		if _, err := f.WriteString(header); err != nil {
			return fmt.Errorf("write history header: %w", err)
		}
	}
	if _, err := f.WriteString(chunk); err != nil {
		return fmt.Errorf("write history chunk: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync history file: %w", err)
	}
	return nil
}

// ReadHistory returns the contents of the history archive for session id. A
// missing archive returns an error that matches os.ErrNotExist.
func (s *Store) ReadHistory(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.HistoryPath(id)
	if err != nil {
		return "", fmt.Errorf("read history: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read history: %w", err)
	}
	return string(data), nil
}
