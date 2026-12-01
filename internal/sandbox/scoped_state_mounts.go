package sandbox

import (
	"fmt"
	"path/filepath"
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
	protected := []string{root, scope.WorkTree, scope.GitDir, scope.CommonDir}
	allowedState := []string{filepath.Join(root, ".steiner", "home"), filepath.Join(root, ".steiner", "tmp")}
	for _, mount := range mounts {
		source, err := resolveNoSymlinks(mount.source)
		if err != nil {
			return nil, fmt.Errorf("resolve scoped state mount source %q: %w", mount.source, err)
		}
		if !realDirectory(mount.source) {
			return nil, fmt.Errorf("scoped state source %q is not a real directory", mount.source)
		}
		var destination string
		if mount.destination != "/tmp" {
			destination, err = resolveNoSymlinks(mount.destination)
			if err != nil {
				return nil, fmt.Errorf("resolve scoped state mount destination %q: %w", mount.destination, err)
			}
		}
		for _, path := range protected {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil, fmt.Errorf("resolve protected mount path %q: %w", path, err)
			}
			if pathsOverlap(source, resolved) && !statePathAllowed(source, allowedState) {
				return nil, fmt.Errorf("scoped state source %q overlaps protected path %q", mount.source, path)
			}
			if mount.destination != "/tmp" && pathsOverlap(destination, resolved) && !statePathAllowed(destination, allowedState) {
				return nil, fmt.Errorf("scoped state destination %q overlaps protected path %q", mount.destination, path)
			}
		}
	}
	return mounts, nil
}

func statePathAllowed(path string, allowed []string) bool {
	for _, base := range allowed {
		resolved, err := filepath.EvalSymlinks(base)
		if err == nil && pathWithin(resolved, path) {
			return true
		}
	}
	return false
}
