package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SetExtraWritableRoots validates and records additional host directories for
// the sandbox. Each root must be an absolute existing directory; roots are
// canonicalized and deduplicated, and any root overlapping a protected path,
// blocked path or configured host mount is rejected. A failed call leaves the
// previously recorded roots unchanged.
func (s *Sandbox) SetExtraWritableRoots(roots, blockedPaths []string) error {
	if len(roots) == 0 {
		s.extraWritableRoots = nil
		return nil
	}
	guards, err := s.extraRootGuards()
	if err != nil {
		return err
	}
	guards, err = appendBlockedPathGuards(guards, s.root, blockedPaths)
	if err != nil {
		return err
	}
	if filepath.IsAbs("/tmp") {
		guards, err = appendExtraRootGuard(guards, "sandbox temporary mount", "/tmp", true)
		if err != nil {
			return err
		}
	}
	seen := make(map[string]struct{}, len(roots))
	canonicalRoots := make([]string, 0, len(roots))
	for _, raw := range roots {
		canonical, err := canonicalExtraRoot(raw)
		if err != nil {
			return fmt.Errorf("validate extra writable root %q: %w", raw, err)
		}
		forms := []string{canonical}
		if cleaned := filepath.Clean(raw); cleaned != canonical {
			forms = append(forms, cleaned)
		}
		if err := checkExtraRootOverlap(raw, forms, guards); err != nil {
			return err
		}
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		canonicalRoots = append(canonicalRoots, canonical)
	}
	s.extraWritableRoots = canonicalRoots
	return nil
}

// validateExtraRootsAgainstScope checks already-validated extra roots against
// a proposed write scope before the scope is published.
func validateExtraRootsAgainstScope(roots []string, root string, scope WriteScope) error {
	if len(roots) == 0 {
		return nil
	}
	guards, err := appendScopeExtraRootGuards(nil, root, scope)
	if err != nil {
		return err
	}
	for _, extra := range roots {
		if err := checkExtraRootOverlap(extra, []string{extra}, guards); err != nil {
			return err
		}
	}
	return nil
}

// extraRootGuard is one protected path that no extra root may overlap. Exact
// guards only reject equality, so a virtual mount destination does not forbid
// roots below it.
type extraRootGuard struct {
	label string
	paths []string
	exact bool
}

func (s *Sandbox) extraRootGuards() ([]extraRootGuard, error) {
	var guards []extraRootGuard
	var err error
	add := func(label, raw string) {
		if err != nil || raw == "" {
			return
		}
		guards, err = appendExtraRootGuard(guards, label, raw, false)
	}
	add("project root", s.root)
	add("work directory", s.workDir)
	add("write root", s.writeRoot)
	if s.root != "" {
		add("sandbox state", filepath.Join(s.root, ".steiner"))
		add("sandbox home", filepath.Join(s.root, ".steiner", "home"))
		for _, path := range gitWritableBinds(s.root) {
			add("git metadata", path)
		}
	}
	if s.writeRoot != "" && s.writeRoot != s.root {
		for _, path := range gitWritableBinds(s.writeRoot) {
			add("git metadata", path)
		}
	}
	add("sandbox temp directory", s.tmpDir)
	if s.userHome != "" {
		add("sandbox cache", cacheMountPath(s.userHome))
	}
	if s.scope != nil {
		guards, err = appendScopeExtraRootGuards(guards, s.root, *s.scope)
	}
	for _, mount := range s.cfg.HostMounts {
		add("host mount", mount.Path)
	}
	if err != nil {
		return nil, err
	}
	return guards, nil
}

func appendScopeExtraRootGuards(guards []extraRootGuard, root string, scope WriteScope) ([]extraRootGuard, error) {
	var err error
	add := func(label, raw string) {
		if err != nil || raw == "" {
			return
		}
		guards, err = appendExtraRootGuard(guards, label, raw, false)
	}
	add("worktree", scope.WorkTree)
	add("git directory", scope.GitDir)
	add("git common directory", scope.CommonDir)
	for _, path := range scopedProtectedPaths(root, scope) {
		add("sandbox scope path", path)
	}
	for _, path := range gitWritableBinds(scope.WorkTree) {
		add("git metadata", path)
	}
	if err != nil {
		return nil, err
	}
	return guards, nil
}

func appendBlockedPathGuards(guards []extraRootGuard, root string, blockedPaths []string) ([]extraRootGuard, error) {
	for _, raw := range blockedPaths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		path := raw
		if !filepath.IsAbs(path) {
			if root == "" {
				return nil, fmt.Errorf("blocked path %q is relative and project root is empty", raw)
			}
			path = filepath.Join(root, path)
		}
		var err error
		guards, err = appendExtraRootGuard(guards, "blocked path", path, false)
		if err != nil {
			return nil, err
		}
	}
	return guards, nil
}

func appendExtraRootGuard(guards []extraRootGuard, label, raw string, exact bool) ([]extraRootGuard, error) {
	if raw == "" {
		return guards, nil
	}
	cleaned := filepath.Clean(raw)
	paths := []string{cleaned}
	resolved, err := resolveExistingOrMissingPath(cleaned)
	if err != nil {
		return nil, fmt.Errorf("resolve protected path %q: %w", raw, err)
	}
	if resolved != cleaned {
		paths = append(paths, resolved)
	}
	return append(guards, extraRootGuard{label: label, paths: paths, exact: exact}), nil
}

func checkExtraRootOverlap(raw string, forms []string, guards []extraRootGuard) error {
	for _, guard := range guards {
		for _, form := range forms {
			for _, target := range guard.paths {
				overlap := form == target
				if !guard.exact {
					overlap = pathsOverlap(form, target)
				}
				if overlap {
					return fmt.Errorf("extra writable root %q overlaps %s %q", raw, guard.label, target)
				}
			}
		}
	}
	return nil
}

func canonicalExtraRoot(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("path is empty")
	}
	if !filepath.IsAbs(raw) {
		return "", errors.New("path is not absolute")
	}
	cleaned := filepath.Clean(raw)
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat path: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("path is not a directory")
	}
	return filepath.Clean(resolved), nil
}

// resolveExistingOrMissingPath resolves symlinks in the nearest existing
// ancestor and re-appends any missing suffix.
func resolveExistingOrMissingPath(path string) (string, error) {
	target := filepath.Clean(path)
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(target)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		if _, lstatErr := os.Lstat(target); lstatErr == nil {
			return "", err
		} else if !os.IsNotExist(lstatErr) {
			return "", lstatErr
		}
		parent := filepath.Dir(target)
		if parent == target {
			return "", err
		}
		missing = append(missing, filepath.Base(target))
		target = parent
	}
}
