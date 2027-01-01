package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/luispabon/steiner/internal/config"
)

// BuildArgs returns the bwrap argument list (excluding the trailing -- cmd args).
func BuildArgs(writableRoot, workDir, sandboxHome, userHome string, hostMounts []config.HostMount, overlayArgs []string, tmpDir string, readOnlyProject bool, perms config.PermissionsConfig, bindHostCache bool) []string {
	return buildArgsWithExtraRoots(writableRoot, workDir, sandboxHome, userHome, hostMounts, overlayArgs, tmpDir, readOnlyProject, perms, bindHostCache, nil)
}

// buildArgsWithExtraRoots is BuildArgs with additional approved roots bound at
// their own paths. Extra binds sit before host mounts so a validated gap in
// overlap keeps later mounts from changing their writable mode.
func buildArgsWithExtraRoots(writableRoot, workDir, sandboxHome, userHome string, hostMounts []config.HostMount, overlayArgs []string, tmpDir string, readOnlyProject bool, perms config.PermissionsConfig, bindHostCache bool, extraWritableRoots []string) []string {
	args := buildSystemArgs(writableRoot, tmpDir, readOnlyProject)
	args = appendProjectArgs(args, writableRoot, readOnlyProject)
	args = appendSandboxCacheArgs(args, writableRoot, sandboxHome, userHome, readOnlyProject, bindHostCache)
	args = appendExtraRootArgs(args, extraWritableRoots, readOnlyProject)
	args = appendHostMountArgs(args, hostMounts)
	args = append(args, overlayArgs...)
	// Apply Docker masking last so earlier host mounts cannot unmask the socket.
	if !perms.Docker {
		args = append(args, dockerDenyArgs(dockerSocketCandidates())...)
	}
	return append(args, "--chdir", workDir)
}

func appendExtraRootArgs(args []string, roots []string, readOnlyProject bool) []string {
	flag := "--bind"
	if readOnlyProject {
		flag = "--ro-bind"
	}
	for _, root := range roots {
		args = append(args, flag, root, root)
	}
	return args
}

func buildSystemArgs(root, tmpDir string, readOnlyProject bool) []string {
	// --die-with-parent and --new-session prevent sandboxed processes from
	// opening /dev/tty after Steiner exits or injecting terminal input.
	args := []string{"--unshare-all", "--share-net", "--die-with-parent", "--new-session", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc"}
	if tmpDir != "" && (!readOnlyProject || safeDirectoryPath(root, tmpDir) == nil) {
		return append(args, "--bind", tmpDir, "/tmp")
	}
	return append(args, "--tmpfs", "/tmp")
}

func appendProjectArgs(args []string, root string, readOnlyProject bool) []string {
	// Plan mode overlays only validated writable paths after the project
	// ro-bind. Git metadata is existence-gated because bwrap rejects missing
	// sources, and git creates lock files absent at mount time.
	if !readOnlyProject {
		return append(args, "--bind", root, root)
	}
	args = append(args, "--ro-bind", root, root)
	for _, path := range planModeWritableBinds(root) {
		args = append(args, "--bind", path, path)
	}
	for _, gitBind := range gitWritableBinds(root) {
		args = append(args, "--bind", gitBind, gitBind)
	}
	return args
}

func appendSandboxCacheArgs(args []string, root, sandboxHome, userHome string, readOnlyProject, bindHostCache bool) []string {
	// Use a private cache by default so sandboxed tools cannot poison the host
	// cache. bindHostCache explicitly opts into the real host cache.
	sandboxHomeSafe := !readOnlyProject || safeDirectoryPath(root, sandboxHome) == nil
	if sandboxHomeSafe {
		args = append(args, "--bind", sandboxHome, sandboxHome)
	}
	if cacheDir := cacheMountPath(userHome); cacheDir != "" && cacheBindSafe(root, sandboxHome, cacheDir, readOnlyProject, sandboxHomeSafe, bindHostCache) {
		src := privateCacheDir(sandboxHome)
		if bindHostCache {
			src = cacheDir
		}
		args = append(args, "--bind", src, cacheDir)
	}
	return args
}

func cacheBindSafe(root, sandboxHome, cacheDir string, readOnlyProject, sandboxHomeSafe, bindHostCache bool) bool {
	if !readOnlyProject || bindHostCache {
		return realDirectory(cacheDir)
	}
	return sandboxHomeSafe && safeDirectoryPath(root, privateCacheDir(sandboxHome)) == nil && realDirectory(cacheDir)
}

func appendHostMountArgs(args []string, hostMounts []config.HostMount) []string {
	for _, hm := range hostMounts {
		flag := "--ro-bind"
		if hm.Mode == "rw" {
			flag = "--bind"
		}
		args = append(args, flag, hm.Path, hm.Path)
	}
	return args
}

// planModeWritableBinds returns only existing, in-root plan directories safe to bind writable.
func planModeWritableBinds(root string) []string {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return nil
	}

	steinerPath := filepath.Join(root, ".steiner")
	steinerInfo, err := os.Lstat(steinerPath)
	if err != nil || steinerInfo.Mode()&os.ModeSymlink != 0 || !steinerInfo.IsDir() {
		return nil
	}

	var binds []string
	for _, dir := range config.PlanModeWritableDirs() {
		path := filepath.Join(root, filepath.FromSlash(dir))
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		resolvedPath, err := filepath.EvalSymlinks(path)
		if err != nil || !pathWithin(resolvedRoot, resolvedPath) {
			continue
		}
		binds = append(binds, path)
	}
	return binds
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func safeDirectoryPath(root, path string) error {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return errors.New("root is not a directory")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) || !pathWithin(root, filepath.Clean(path)) {
		return errors.New("path is outside root")
	}
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("path component is not a real directory")
		}
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil || !pathWithin(resolvedRoot, resolvedPath) {
		return errors.New("path resolves outside root")
	}
	return nil
}

func realDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// gitWritableBinds returns the absolute paths that must be bound writable
// (on top of an otherwise read-only project mount) for git plumbing to work:
// the repo's .git directory, or — for a linked worktree, where .git is a
// pointer file — the worktree-specific gitdir and its shared common dir.
// Returns nil (no binds) whenever a path can't be resolved, doesn't exist, or
// fails a sanity check appropriate to a real git layout; bwrap hard-fails the
// whole invocation if a bind source is missing, so binds are only ever
// emitted for paths confirmed to exist and to have been resolved through any
// symlinks along the way.
func gitWritableBinds(root string) []string {
	gitPath := filepath.Join(root, ".git")
	fi, err := os.Lstat(gitPath)
	if err != nil {
		return nil
	}

	// Real git never makes .git itself a symlink — it's either an ordinary
	// directory (plain repo) or a regular pointer file (linked worktree).
	// Reject a symlinked .git outright rather than deciding whether to bind
	// the symlink path or its resolved target: the bind's destination is
	// always gitPath (the call site binds it onto itself), so resolving and
	// binding the target instead would expose that target writable at its
	// own real location too, which is strictly worse. There's no legitimate
	// case for .git-as-symlink, so it fails closed here.
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if fi.IsDir() {
		return []string{gitPath}
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	resolvedGitDir := linkedWorktreeGitDir(root, gitPath)
	if resolvedGitDir == "" {
		return nil
	}
	return linkedWorktreeBinds(gitPath, resolvedGitDir)
}

// linkedWorktreeGitDir resolves the worktree gitdir a .git pointer file names.
// It returns "" unless the pointer is readable, names a gitdir that resolves,
// and the result has the .git/worktrees/<name> shape real git creates.
func linkedWorktreeGitDir(root, gitPath string) string {
	// .git is a regular file: linked worktree, pointing at the real gitdir
	// via "gitdir: <path>".
	data, err := os.ReadFile(gitPath)
	if err != nil {
		return ""
	}
	const prefix = "gitdir:"
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, prefix) {
		return ""
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	resolvedGitDir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return ""
	}

	// A real worktree gitdir always lives at
	// <main-repo>/.git/worktrees/<name>; anything else (e.g. a "gitdir:"
	// line pointing straight at an attacker-chosen directory like /etc)
	// doesn't have that shape and is rejected rather than trusted.
	if filepath.Base(filepath.Dir(resolvedGitDir)) != "worktrees" {
		return ""
	}
	return resolvedGitDir
}

// linkedWorktreeBinds returns the binds a linked worktree needs: the .git
// pointer file, the worktree gitdir and its shared common dir when one resolves
// to the expected location.
func linkedWorktreeBinds(gitPath, resolvedGitDir string) []string {
	binds := []string{gitPath, resolvedGitDir}
	if commonDir := worktreeCommonDir(resolvedGitDir); commonDir != "" {
		binds = append(binds, commonDir)
	}
	return binds
}

// worktreeCommonDir returns the resolved common dir the worktree gitdir points
// to, or "" when "commondir" is missing or does not resolve to the expected
// location two levels above the worktree gitdir.
func worktreeCommonDir(resolvedGitDir string) string {
	// The worktree gitdir holds only worktree-local state (HEAD, index,
	// logs); refs, objects, and config live in the common dir it points to
	// via "commondir". Branch/commit operations need that writable too. Git
	// always records this as "../..", i.e. two levels up from
	// .git/worktrees/<name> — verify the resolved commondir actually lands
	// there rather than trusting whatever the file says.
	commonData, err := os.ReadFile(filepath.Join(resolvedGitDir, "commondir"))
	if err != nil {
		return ""
	}
	commonDir := strings.TrimSpace(string(commonData))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(resolvedGitDir, commonDir)
	}
	resolvedCommonDir, err := filepath.EvalSymlinks(commonDir)
	if err != nil {
		return ""
	}
	expectedCommonDir := filepath.Dir(filepath.Dir(resolvedGitDir))
	if resolvedCommonDir != expectedCommonDir || resolvedCommonDir == resolvedGitDir {
		return ""
	}
	return resolvedCommonDir
}

// privateCacheName is the sandbox home entry that holds the private cache.
const privateCacheName = "cache"

func privateCacheDir(sandboxHome string) string {
	return filepath.Join(sandboxHome, privateCacheName)
}

func cacheMountPath(userHome string) string {
	cacheDir := filepath.Join(userHome, ".cache")
	if _, err := os.Stat(cacheDir); err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cacheDir); err == nil {
		return resolved
	}
	return cacheDir
}

// WritableHostMounts returns the sandbox host-mount paths configured
// writable, preserving config order. Mounts with Mode other than "rw"
// (including empty, meaning read-only) are excluded. Paths are already
// home-expanded at config load.
func WritableHostMounts(cfg config.SandboxConfig) []string {
	var mounts []string
	for _, m := range cfg.HostMounts {
		if m.Mode == "rw" {
			mounts = append(mounts, m.Path)
		}
	}
	return mounts
}
