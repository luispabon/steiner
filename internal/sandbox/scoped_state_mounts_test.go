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
	cacheBase, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	userHome, err := os.MkdirTemp(cacheBase, ".sandbox-cache-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(userHome) })
	userHome, err = filepath.Abs(userHome)
	if err != nil {
		t.Fatal(err)
	}
	userHome = filepath.Join(userHome, "..", filepath.Base(userHome))
	cache := filepath.Join(userHome, ".cache")
	if err := os.Mkdir(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	mounts, err := scopedStateMounts(root, home, userHome, "", false, false, scope)
	if err != nil {
		t.Fatal(err)
	}
	wantCacheSource := mustEvalSymlinks(t, filepath.Join(home, "cache"))
	wantCacheDestination := mustEvalSymlinks(t, cache)
	foundExternal := false
	for _, mount := range mounts {
		if mount.source == wantCacheSource && mount.destination == wantCacheDestination {
			foundExternal = true
		}
	}
	if !foundExternal {
		t.Fatalf("expected private cache to be mounted at external cache path, got %#v", mounts)
	}

	aliasHome := filepath.Join(root, ".steiner", "home-link")
	mustSymlink(t, scope.CommonDir, aliasHome)
	if _, err := scopedStateMounts(root, aliasHome, "", "", false, false, scope); err == nil {
		t.Fatal("accepted symlinked private home source")
	}
	if _, err := scopedStateMounts(root, home, "", filepath.Join(root, ".steiner", "tmp", "..", "tmp", "session"), false, false, scope); err == nil {
		t.Fatal("accepted tmp path with parent traversal")
	}
	if err := os.Mkdir(filepath.Join(root, ".cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := scopedStateMounts(root, home, root, "", false, true, scope); err == nil {
		t.Fatal("accepted cache destination overlapping the root when host cache enabled")
	}

	if _, err := scopedStateMounts(root, home, "", "", false, false, scope); err != nil {
		t.Fatalf("valid private home rejected: %v", err)
	}
}
