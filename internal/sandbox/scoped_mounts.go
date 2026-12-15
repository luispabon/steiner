package sandbox

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/config"
)

func buildScopedArgs(root, writeRoot, workDir, sandboxHome, userHome string, hostMounts []config.HostMount, overlayArgs []string, tmpDir string, readOnlyProject bool, perms config.PermissionsConfig, bindHostCache bool, scope WriteScope, extraWritableRoots []string) ([]string, error) {
	stateMounts, err := scopedStateMounts(root, sandboxHome, userHome, tmpDir, readOnlyProject, bindHostCache, scope)
	if err != nil {
		return nil, err
	}
	validatedTmp := ""
	for _, mount := range stateMounts {
		if mount.destination == "/tmp" {
			validatedTmp = mount.source
			break
		}
	}
	args := buildSystemArgs(root, validatedTmp, readOnlyProject)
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
		info, statErr := os.Lstat(path)
		if os.IsNotExist(statErr) && name == "reftable" {
			continue
		}
		if statErr != nil {
			return nil, fmt.Errorf("inspect git allowlist path %q: %w", path, statErr)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("git allowlist path %q is not a real directory", path)
		}
		args = append(args, "--bind", path, path)
	}
	commondirControl := filepath.Join(scope.GitDir, "commondir")
	args = append(args, "--ro-bind", commondirControl, commondirControl)
	for _, mount := range stateMounts {
		if mount.destination == "/tmp" {
			continue
		}
		args = append(args, "--bind", mount.source, mount.destination)
	}
	args = appendExtraRootArgs(args, extraWritableRoots, readOnlyProject)
	args = appendHostMountArgs(args, hostMounts)
	args = append(args, overlayArgs...)
	if !perms.Docker {
		args = append(args, dockerDenyArgs(dockerSocketCandidates())...)
	}
	return append(args, "--chdir", workDir), nil
}
