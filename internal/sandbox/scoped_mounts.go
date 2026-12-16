package sandbox

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/config"
)

type scopedArgsInput struct {
	Root               string
	WriteRoot          string
	WorkDir            string
	SandboxHome        string
	UserHome           string
	HostMounts         []config.HostMount
	OverlayArgs        []string
	TmpDir             string
	ReadOnlyProject    bool
	Perms              config.PermissionsConfig
	BindHostCache      bool
	Scope              WriteScope
	ExtraWritableRoots []string
}

func buildScopedArgs(in scopedArgsInput) ([]string, error) {
	stateMounts, err := scopedStateMounts(in.Root, in.SandboxHome, in.UserHome, in.TmpDir, in.ReadOnlyProject, in.BindHostCache, in.Scope)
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
	args := buildSystemArgs(in.Root, validatedTmp, in.ReadOnlyProject)
	if in.ReadOnlyProject {
		args = append(args, "--ro-bind", in.WriteRoot, in.WriteRoot)
		for _, path := range planModeWritableBinds(in.WriteRoot) {
			args = append(args, "--bind", path, path)
		}
	} else {
		args = append(args, "--bind", in.WriteRoot, in.WriteRoot)
	}
	args = append(args, "--ro-bind", filepath.Join(in.WriteRoot, ".git"), filepath.Join(in.WriteRoot, ".git"))
	for _, name := range []string{"objects", "refs", "logs", "worktrees", "reftable"} {
		path := filepath.Join(in.Scope.CommonDir, name)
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
	commondirControl := filepath.Join(in.Scope.GitDir, "commondir")
	args = append(args, "--ro-bind", commondirControl, commondirControl)
	for _, mount := range stateMounts {
		if mount.destination == "/tmp" {
			continue
		}
		args = append(args, "--bind", mount.source, mount.destination)
	}
	args = appendExtraRootArgs(args, in.ExtraWritableRoots, in.ReadOnlyProject)
	args = appendHostMountArgs(args, in.HostMounts)
	args = append(args, in.OverlayArgs...)
	if !in.Perms.Docker {
		args = append(args, dockerDenyArgs(dockerSocketCandidates())...)
	}
	return append(args, "--chdir", in.WorkDir), nil
}
