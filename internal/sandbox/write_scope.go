package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/luispabon/steiner/internal/config"
)

// WriteScope identifies the worktree and Git metadata directories writable in a scoped sandbox.
type WriteScope struct {
	WorkTree  string
	GitDir    string
	CommonDir string
}

// ScopeWritesTo restricts sandbox writes to a worktree and its approved Git metadata directories.
// It keeps the previously recorded scope when preparation fails, so a caller
// that handles the error observes no change in write scope.
func (s *Sandbox) ScopeWritesTo(scope WriteScope) error {
	prevScope, prevWriteRoot := s.scope, s.writeRoot
	if err := s.stageScope(scope); err != nil {
		return err
	}
	if err := s.prepareScopeLogs(); err != nil {
		s.scope, s.writeRoot = prevScope, prevWriteRoot
		return err
	}
	return nil
}

// stageScope validates the scope and records its canonical paths on the
// sandbox without touching the filesystem, so startup can validate the grants a
// scoped session will use before it creates the Git logs directory.
func (s *Sandbox) stageScope(scope WriteScope) error {
	if !s.cfg.Enabled {
		return errors.New("cannot scope writes when sandbox is disabled")
	}
	if err := validateWriteScope(s.root, scope); err != nil {
		return fmt.Errorf("validate sandbox write scope: %w", err)
	}
	canonical, err := canonicalScope(scope)
	if err != nil {
		return fmt.Errorf("canonicalize sandbox write scope: %w", err)
	}
	if err := validateWritableMounts(s.root, canonical, s.cfg.HostMounts); err != nil {
		return err
	}
	if err := validateExtraRootsAgainstScope(s.extraWritableRoots, s.root, canonical); err != nil {
		return err
	}
	s.scope = &canonical
	s.writeRoot = canonical.WorkTree
	return nil
}

// prepareScopeLogs creates the Git logs directory every scoped session needs.
// It runs after stageScope, which validated the common directory it sits under.
func (s *Sandbox) prepareScopeLogs() error {
	logs := filepath.Join(s.scope.CommonDir, "logs")
	if err := EnsureDirectoryPath(s.scope.CommonDir, logs); err != nil {
		return fmt.Errorf("create git logs directory: %w", err)
	}
	return nil
}

func validateWriteScope(root string, scope WriteScope) error {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve project root: %w", err)
	}
	workTree, err := resolveScopePath(scope.WorkTree)
	if err != nil {
		return err
	}
	gitDir, err := resolveScopePath(scope.GitDir)
	if err != nil {
		return err
	}
	commonDir, err := resolveScopePath(scope.CommonDir)
	if err != nil {
		return err
	}
	if !pathWithin(resolvedRoot, workTree) || workTree == resolvedRoot {
		return errors.New("worktree must be strictly inside project root")
	}
	if pathWithin(workTree, commonDir) {
		return errors.New("common directory cannot be inside worktree")
	}
	if err := validateWorktreePointer(workTree, gitDir); err != nil {
		return err
	}
	return validateCommonRelationship(gitDir, commonDir)
}

func resolveScopePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("scope path %q is not absolute", path)
	}
	return resolveNoSymlinks(path)
}

func validateWorktreePointer(workTree, gitDir string) error {
	info, err := os.Stat(workTree)
	if err != nil || !info.IsDir() {
		return errors.New("worktree is not a directory")
	}
	pointer := filepath.Join(workTree, ".git")
	info, err = os.Lstat(pointer)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("worktree .git must be a regular pointer file")
	}
	pointed, err := readGitPointer(pointer, workTree)
	if err != nil || pointed != gitDir {
		return errors.New("worktree .git pointer does not match git directory")
	}
	return nil
}

func validateCommonRelationship(gitDir, commonDir string) error {
	worktrees := filepath.Join(commonDir, "worktrees")
	if filepath.Dir(gitDir) != worktrees {
		return errors.New("git directory must be a direct child of common worktrees")
	}
	commondirPath := filepath.Join(gitDir, "commondir")
	info, err := os.Lstat(commondirPath)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("git commondir must be a regular file")
	}
	data, err := os.ReadFile(commondirPath)
	if err != nil {
		return fmt.Errorf("read git commondir: %w", err)
	}
	pointer := strings.TrimSpace(string(data))
	if !filepath.IsAbs(pointer) {
		pointer = filepath.Join(gitDir, pointer)
	}
	resolved, err := resolveNoSymlinks(pointer)
	if err != nil || resolved != commonDir {
		return errors.New("git commondir does not match common directory")
	}
	return nil
}

func resolveNoSymlinks(path string) (string, error) {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	current := string(filepath.Separator)
	if volume != "" {
		current = volume + string(filepath.Separator)
	}
	rel := strings.TrimPrefix(clean, current)
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return "", fmt.Errorf("inspect scope path %q: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("scope path contains symlink %q", current)
		}
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve scope path %q: %w", clean, err)
	}
	return resolved, nil
}

func readGitPointer(path, base string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(data))
	value, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", errors.New("invalid git pointer")
	}
	value = strings.TrimSpace(value)
	if !filepath.IsAbs(value) {
		value = filepath.Join(base, value)
	}
	return resolveNoSymlinks(value)
}

func canonicalScope(scope WriteScope) (WriteScope, error) {
	var err error
	if scope.WorkTree, err = filepath.EvalSymlinks(scope.WorkTree); err != nil {
		return WriteScope{}, err
	}
	if scope.GitDir, err = filepath.EvalSymlinks(scope.GitDir); err != nil {
		return WriteScope{}, err
	}
	if scope.CommonDir, err = filepath.EvalSymlinks(scope.CommonDir); err != nil {
		return WriteScope{}, err
	}
	return scope, nil
}

func validateWritableMounts(root string, scope WriteScope, mounts []config.HostMount) error {
	protected := []string{root, scope.CommonDir, scope.GitDir, scope.WorkTree}
	for _, mount := range mounts {
		if mount.Mode != "rw" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(mount.Path)
		if err != nil {
			return fmt.Errorf("resolve writable host mount %q: %w", mount.Path, err)
		}
		for _, path := range protected {
			target, err := filepath.EvalSymlinks(path)
			if err != nil {
				return fmt.Errorf("resolve protected path %q: %w", path, err)
			}
			if pathsOverlap(resolved, target) {
				return fmt.Errorf("writable host mount %q overlaps protected path %q", mount.Path, path)
			}
		}
	}
	return nil
}

func pathsOverlap(a, b string) bool { return pathWithin(a, b) || pathWithin(b, a) }
