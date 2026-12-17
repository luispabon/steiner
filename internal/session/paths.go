package session

import "path/filepath"

// DefaultStorePath returns the default session store directory under homeDir.
func DefaultStorePath(homeDir string) string {
	return filepath.Join(homeDir, ".config", "steiner", "sessions")
}
