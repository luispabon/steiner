package sandbox

import (
	"fmt"
	"path/filepath"
	"strings"
)

type stateMount struct{ source, destination string }

func scopedStateMounts(root, sandboxHome, userHome, tmpDir string, readOnlyProject, bindHostCache bool, scope WriteScope) ([]stateMount, error) {
	mounts := candidateStateMounts(root, sandboxHome, userHome, tmpDir, readOnlyProject, bindHostCache)
	rootReal, err := resolveNoSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}
	protected := scopedProtectedPaths(rootReal, scope)
	if err := validateStateMounts(mounts, rootReal, protected); err != nil {
		return nil, err
	}
	return mounts, nil
}

func candidateStateMounts(root, sandboxHome, userHome, tmpDir string, readOnlyProject, bindHostCache bool) []stateMount {
	var mounts []stateMount
	if tmpDir != "" && (!readOnlyProject || safeDirectoryPath(root, tmpDir) == nil) {
		mounts = append(mounts, stateMount{tmpDir, "/tmp"})
	}
	homeSafe := !readOnlyProject || safeDirectoryPath(root, sandboxHome) == nil
	if homeSafe {
		mounts = append(mounts, stateMount{sandboxHome, sandboxHome})
	}
	if cacheDir := cacheMountPath(userHome); cacheDir != "" && cacheBindSafe(root, sandboxHome, cacheDir, readOnlyProject, homeSafe, bindHostCache) {
		source := privateCacheDir(sandboxHome)
		if bindHostCache {
			source = cacheDir
		}
		mounts = append(mounts, stateMount{source, cacheDir})
	}
	return mounts
}

func scopedProtectedPaths(root string, scope WriteScope) []string {
	return []string{root, scope.WorkTree, scope.GitDir, scope.CommonDir,
		filepath.Join(scope.GitDir, "commondir"), filepath.Join(scope.WorkTree, ".git"),
		filepath.Join(scope.CommonDir, "objects"), filepath.Join(scope.CommonDir, "refs"),
		filepath.Join(scope.CommonDir, "logs"), filepath.Join(scope.CommonDir, "worktrees"), filepath.Join(scope.CommonDir, "reftable")}
}

func validateStateMounts(mounts []stateMount, root string, protected []string) error {
	home := filepath.Join(root, ".steiner", "home")
	tmp := filepath.Join(root, ".steiner", "tmp")
	if _, err := resolveNoSymlinks(home); err != nil {
		return fmt.Errorf("resolve approved sandbox home: %w", err)
	}
	if _, err := resolveMaybeMissing(tmp); err != nil {
		return fmt.Errorf("resolve approved sandbox tmp: %w", err)
	}
	for i := range mounts {
		if err := validateStateMount(&mounts[i], protected, home, tmp); err != nil {
			return err
		}
	}
	return nil
}

func validateStateMount(mount *stateMount, protected []string, home, tmp string) error {
	if filepath.Clean(mount.source) != mount.source || filepath.Clean(mount.destination) != mount.destination || hasParentTraversal(mount.source) || hasParentTraversal(mount.destination) {
		return fmt.Errorf("scoped state mount contains parent traversal: %q to %q", mount.source, mount.destination)
	}
	source, err := resolveNoSymlinks(mount.source)
	if err != nil {
		return fmt.Errorf("resolve scoped state source %q: %w", mount.source, err)
	}
	if !realDirectory(source) {
		return fmt.Errorf("scoped state source %q is not a real directory", mount.source)
	}
	mount.source = source
	if mount.destination == "/tmp" {
		return nil
	}
	destination, err := resolveNoSymlinks(mount.destination)
	if err != nil {
		return fmt.Errorf("resolve scoped state destination %q: %w", mount.destination, err)
	}
	mount.destination = destination
	if err := checkStateOverlap(source, protected, home, tmp, true); err != nil {
		return err
	}
	if err := checkStateOverlap(destination, protected, home, tmp, false); err != nil {
		return err
	}
	if !pathWithin(home, destination) && !pathWithin(destination, home) && pathsOverlap(destination, "/tmp") {
		return fmt.Errorf("scoped state destination %q overlaps /tmp", destination)
	}
	return nil
}

func checkStateOverlap(path string, protected []string, home, tmp string, source bool) error {
	for i, blocked := range protected {
		resolved, err := resolveMaybeMissing(blocked)
		if err != nil {
			return fmt.Errorf("resolve protected path %q: %w", blocked, err)
		}
		if !pathsOverlap(path, resolved) {
			continue
		}
		if i == 0 && rootOverlapAllowed(path, home, tmp, source) {
			continue
		}
		return fmt.Errorf("scoped state path %q overlaps protected path %q", path, blocked)
	}
	return nil
}

func rootOverlapAllowed(path, home, tmp string, source bool) bool {
	if source {
		return pathWithin(home, path) || pathWithin(tmp, path)
	}
	return pathWithin(home, path)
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
