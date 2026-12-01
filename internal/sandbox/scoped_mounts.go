package sandbox

import (
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/config"
)

func buildScopedArgs(root, writeRoot, workDir, sandboxHome, userHome string, hostMounts []config.HostMount, overlayArgs []string, tmpDir string, readOnlyProject bool, perms config.PermissionsConfig, bindHostCache bool, scope WriteScope) []string {
	args := buildSystemArgs(root, tmpDir, readOnlyProject)
	if readOnlyProject {
		args = append(args, "--ro-bind", writeRoot, writeRoot)
		for _, path := range planModeWritableBinds(writeRoot) {
			args = append(args, "--bind", path, path)
		}
	} else {
		args = append(args, "--bind", writeRoot, writeRoot)
	}
	args = append(args, "--ro-bind", filepath.Join(writeRoot, ".git"), filepath.Join(writeRoot, ".git"))
	for _, name := range []string{"objects", "refs", "logs", "worktrees", "reftable"} {
		path := filepath.Join(scope.CommonDir, name)
		info, err := os.Lstat(path)
		if err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			args = append(args, "--bind", path, path)
		}
	}
	args = appendSandboxCacheArgs(args, root, sandboxHome, userHome, readOnlyProject, bindHostCache)
	args = appendHostMountArgs(args, hostMounts)
	args = append(args, overlayArgs...)
	if !perms.Docker {
		args = append(args, dockerDenyArgs(dockerSocketCandidates())...)
	}
	return append(args, "--chdir", workDir)
}
