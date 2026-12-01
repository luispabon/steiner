package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScopedStateMountsValidateSourcesAndDestinations(t *testing.T) {
	root, scope := scopedFixture(t)
	home := filepath.Join(root, ".steiner", "home")
	if err := EnsureDirectoryPath(root, home); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryPath(root, filepath.Join(home, "cache")); err != nil {
		t.Fatal(err)
	}
	userHome := t.TempDir()
	cache := filepath.Join(userHome, ".cache")
	if err := os.Mkdir(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	mounts, err := scopedStateMounts(root, home, userHome, "", false, false, scope)
	if err != nil {
		t.Fatal(err)
	}
	foundExternal := false
	for _, mount := range mounts {
		if mount.source == filepath.Join(home, "cache") && mount.destination == cache {
			foundExternal = true
		}
	}
	if !foundExternal {
		t.Fatalf("expected private cache to be mounted at external cache path, got %#v", mounts)
	}

	aliasHome := filepath.Join(root, ".steiner", "home-link")
	if err := os.Symlink(scope.CommonDir, aliasHome); err != nil {
		t.Fatal(err)
	}
	if _, err := scopedStateMounts(root, aliasHome, "", "", false, false, scope); err == nil {
		t.Fatal("accepted symlinked private home source")
	}

	if _, err := scopedStateMounts(root, home, "", "", false, false, scope); err != nil {
		t.Fatalf("valid private home rejected: %v", err)
	}
}
