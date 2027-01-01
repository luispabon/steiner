//go:build !linux

package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRetireLegacyHomeCacheIsNoopOutsideLinux pins the platform gate: only
// Linux retires the private cache, where the liveness probe and forceRemoveAll
// exist.
func TestRetireLegacyHomeCacheIsNoopOutsideLinux(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".steiner", "home", "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir legacy cache: %v", err)
	}
	select {
	case <-RetireLegacyHomeCache(LegacyCacheCleanupOptions{
		ProjectRoot:  root,
		TmpDirParent: filepath.Join(root, ".steiner", "tmp", "sandbox-tmp"),
	}):
	default:
		t.Fatal("RetireLegacyHomeCache returned an open channel outside Linux")
	}
	if _, err := os.Stat(cacheDir); err != nil {
		t.Errorf("private cache was touched outside Linux: %v", err)
	}
}
