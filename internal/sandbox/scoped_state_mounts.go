package sandbox

import (
	"fmt"
	"path/filepath"
	"strings"
)

type stateMount struct{ source, destination string }

func scopedStateMounts(root, sandboxHome, userHome, tmpDir string, readOnlyProject, bindHostCache bool, scope WriteScope) ([]stateMount, error) {
	var mounts []stateMount
	if tmpDir != "" && (!readOnlyProject || safeDirectoryPath(root, tmpDir) == nil) {
		mounts = append(mounts, stateMount{tmpDir, "/tmp"})
	}
	if !readOnlyProject || safeDirectoryPath(root, sandboxHome) == nil {
		mounts = append(mounts, stateMount{sandboxHome, sandboxHome})
	}
	if cacheDir := cacheMountPath(userHome); cacheDir != "" && cacheBindSafe(root, sandboxHome, cacheDir, readOnlyProject, !readOnlyProject || safeDirectoryPath(root, sandboxHome) == nil, bindHostCache) {
		source := privateCacheDir(sandboxHome)
		if bindHostCache {
			source = cacheDir
		}
		mounts = append(mounts, stateMount{source, cacheDir})
	}

	rootReal, err := resolveNoSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}
	homeException := filepath.Join(rootReal, ".steiner", "home")
	tmpException := filepath.Join(rootReal, ".steiner", "tmp")
	if _, err := resolveNoSymlinks(homeException); err != nil {
		return nil, fmt.Errorf("resolve approved sandbox home: %w", err)
	}
	if _, err := resolveMaybeMissing(tmpException); err != nil {
		return nil, fmt.Errorf("resolve approved sandbox tmp: %w", err)
	}
	protected := []string{rootReal, scope.WorkTree, scope.GitDir, scope.CommonDir,
		filepath.Join(scope.GitDir, "commondir"), filepath.Join(scope.WorkTree, ".git"),
		filepath.Join(scope.CommonDir, "objects"), filepath.Join(scope.CommonDir, "refs"),
		filepath.Join(scope.CommonDir, "logs"), filepath.Join(scope.CommonDir, "worktrees"), filepath.Join(scope.CommonDir, "reftable")}
	for i := range mounts {
		mount := &mounts[i]
		if filepath.Clean(mount.source) != mount.source || filepath.Clean(mount.destination) != mount.destination || hasParentTraversal(mount.source) || hasParentTraversal(mount.destination) {
			return nil, fmt.Errorf("scoped state mount contains parent traversal: %q to %q", mount.source, mount.destination)
		}
		source, err := resolveNoSymlinks(mount.source)
		if err != nil {
			return nil, fmt.Errorf("resolve scoped state source %q: %w", mount.source, err)
		}
		if !realDirectory(source) {
			return nil, fmt.Errorf("scoped state source %q is not a real directory", mount.source)
		}
		mount.source = source
		if mount.destination == "/tmp" {
			continue
		}
		destination, err := resolveNoSymlinks(mount.destination)
		if err != nil {
			return nil, fmt.Errorf("resolve scoped state destination %q: %w", mount.destination, err)
		}
		mount.destination = destination
		for _, path := range protected {
			resolved, err := resolveMaybeMissing(path)
			if err != nil {
				return nil, fmt.Errorf("resolve protected path %q: %w", path, err)
			}
			if pathsOverlap(source, resolved) && !(resolved == rootReal && (pathWithin(homeException, source) || pathWithin(tmpException, source))) {
				return nil, fmt.Errorf("scoped state source %q overlaps protected path %q", source, path)
			}
			if pathsOverlap(destination, resolved) && !(resolved == rootReal && pathWithin(homeException, destination)) {
				return nil, fmt.Errorf("scoped state destination %q overlaps protected path %q", destination, path)
			}
		}
		for _, path := range protected[4:] {
			resolved, err := resolveMaybeMissing(path)
			if err == nil && pathsOverlap(destination, resolved) {
				return nil, fmt.Errorf("scoped state destination %q overlaps Git overlay %q", destination, path)
			}
		}
		if pathsOverlap(destination, "/tmp") && !pathWithin(homeException, destination) && destination != "/tmp" {
			return nil, fmt.Errorf("scoped state destination %q overlaps /tmp", destination)
		}
	}
	return mounts, nil
}

func resolveMaybeMissing(path string) (string, error) {
	current := filepath.Clean(path)
	var suffix []string
	for {
		resolved, err := resolveNoSymlinks(current)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func hasParentTraversal(path string) bool {
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if part == ".." {
			return true
		}
	}
	return false
}
