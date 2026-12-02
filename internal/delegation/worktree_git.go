package delegation

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// HostGitOptions controls host-side Git calls made by delegation worktree management.
type HostGitOptions struct {
	Env                      []string
	DisableHooksAndFSMonitor bool
}

func hostGitCommand(ctx context.Context, workDir string, options HostGitOptions, args ...string) *exec.Cmd {
	gitArgs := []string{"-C", workDir}
	if options.DisableHooksAndFSMonitor {
		gitArgs = append(gitArgs, "-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false")
	}
	gitArgs = append(gitArgs, args...)
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	if options.Env != nil {
		cmd.Env = options.Env
	}
	return cmd
}

func runHostGit(ctx context.Context, workDir string, options HostGitOptions, args ...string) error {
	cmd := hostGitCommand(ctx, workDir, options, args...)
	var stderr bytes.Buffer
	cmd.Stdout = &bytes.Buffer{}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return nil
}

func gitOutputHost(ctx context.Context, workDir string, options HostGitOptions, args ...string) (string, error) {
	cmd := hostGitCommand(ctx, workDir, options, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.String(), nil
}

func isGitWorktreeRemovalMissingPath(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "not a working tree") || strings.Contains(msg, "is not a working tree") || strings.Contains(msg, "is not a valid working tree")
}

func isGitBranchNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "not found")
}
