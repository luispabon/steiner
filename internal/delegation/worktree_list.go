package delegation

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// ListCodeWorktrees lists all provisioned worktrees owned by delegation (both
// worktree-isolated types, code and documentor) under
// projectRoot/.steiner/worktrees, parsing git worktree list --porcelain.
// Only includes worktrees whose branch name starts with "delegate/" (the delegation ownership marker).
func ListCodeWorktrees(ctx context.Context, projectRoot string) ([]CodeWorktree, error) {
	return ListCodeWorktreesWithHostGit(ctx, projectRoot, HostGitOptions{})
}

// ListCodeWorktreesWithHostGit lists delegation-owned worktrees using the supplied host Git options.
func ListCodeWorktreesWithHostGit(ctx context.Context, projectRoot string, options HostGitOptions) ([]CodeWorktree, error) {
	entries, err := listWorktreeEntriesHost(ctx, projectRoot, options)
	if err != nil {
		return nil, err
	}

	return delegationWorktrees(entries, filepath.Clean(filepath.Join(projectRoot, ".steiner", "worktrees"))), nil
}

// delegationWorktrees keeps entries under delegationPath with a delegate/
// branch. The trailing separator guards against sibling directories that
// merely share the string prefix (e.g. .steiner/worktrees-other).
func delegationWorktrees(entries []CodeWorktree, delegationPath string) []CodeWorktree {
	delegationPathPrefix := delegationPath + string(filepath.Separator)
	worktrees := make([]CodeWorktree, 0, len(entries))
	for _, entry := range entries {
		if !samePath(entry.Path, delegationPath) && !hasPathPrefix(entry.Path, delegationPathPrefix) {
			continue
		}
		if !strings.HasPrefix(entry.Branch, "delegate/") {
			continue
		}

		worktrees = append(worktrees, entry)
	}

	return worktrees
}

// samePath reports whether two native paths are equal. Windows filesystems are
// case-insensitive, so Windows compares case-folded; other hosts compare exactly.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// hasPathPrefix reports whether path starts with prefix. Callers pass a prefix
// ending in a separator; Windows compares case-folded like samePath.
func hasPathPrefix(path, prefix string) bool {
	if runtime.GOOS == "windows" {
		return strings.HasPrefix(strings.ToLower(path), strings.ToLower(prefix))
	}
	return strings.HasPrefix(path, prefix)
}

// ListProcessCodeWorktrees lists delegation-owned worktrees (code and
// documentor) created by this process.
func ListProcessCodeWorktrees(ctx context.Context, projectRoot string) ([]CodeWorktree, error) {
	return ListProcessCodeWorktreesWithHostGit(ctx, projectRoot, HostGitOptions{})
}

// ListProcessCodeWorktreesWithHostGit lists this process's delegation worktrees using the supplied host Git options.
func ListProcessCodeWorktreesWithHostGit(ctx context.Context, projectRoot string, options HostGitOptions) ([]CodeWorktree, error) {
	worktrees, err := ListCodeWorktreesWithHostGit(ctx, projectRoot, options)
	if err != nil {
		return nil, err
	}

	return filterProcessCodeWorktrees(worktrees)
}

func filterProcessCodeWorktrees(worktrees []CodeWorktree) ([]CodeWorktree, error) {
	processHash, err := getProcessHash()
	if err != nil {
		return nil, fmt.Errorf("get process hash: %w", err)
	}
	processPrefix := "delegate/" + processHash + "/"
	filtered := make([]CodeWorktree, 0, len(worktrees))
	for _, worktree := range worktrees {
		if strings.HasPrefix(worktree.Branch, processPrefix) {
			filtered = append(filtered, worktree)
		}
	}
	return filtered, nil
}

// listWorktreeEntries parses git worktree list --porcelain and returns all entries.
// Branch may be empty for detached-HEAD worktrees.
func listWorktreeEntries(ctx context.Context, projectRoot string) ([]CodeWorktree, error) {
	return listWorktreeEntriesHost(ctx, projectRoot, HostGitOptions{})
}

func listWorktreeEntriesHost(ctx context.Context, projectRoot string, options HostGitOptions) ([]CodeWorktree, error) {
	out, err := gitOutputHost(ctx, projectRoot, options, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	return parseWorktreeListPorcelain(out), nil
}

// parseWorktreeListPorcelain parses git worktree list --porcelain output.
// Git emits forward-slash paths on Windows, so entry paths are stored cleaned
// and in the host's native separator form.
func parseWorktreeListPorcelain(out string) []CodeWorktree {
	var worktrees []CodeWorktree
	lines := strings.Split(out, "\n")
	i := 0

	for i < len(lines) {
		line := strings.TrimSpace(lines[i])
		i++

		if line == "" {
			continue
		}

		// Parse "worktree <path>" line format.
		parts := strings.Fields(line)
		if len(parts) < 2 || parts[0] != "worktree" {
			continue
		}

		worktreePath := parts[1]

		// Extract branch name from following lines (skip HEAD line, look for branch line).
		branch := ""
		for i < len(lines) {
			nextLine := strings.TrimSpace(lines[i])
			if nextLine == "" {
				// End of this worktree entry.
				i++
				break
			}
			if strings.HasPrefix(nextLine, "branch ") {
				// Extract the branch ref and get just the branch name.
				ref := strings.TrimPrefix(nextLine, "branch ")
				// ref is typically "refs/heads/branch-name", extract just the branch name.
				if strings.HasPrefix(ref, "refs/heads/") {
					branch = strings.TrimPrefix(ref, "refs/heads/")
				} else {
					branch = ref
				}
				i++
				break
			}
			i++
		}

		worktrees = append(worktrees, CodeWorktree{
			Path:   filepath.Clean(filepath.FromSlash(worktreePath)),
			Branch: branch,
		})
	}

	return worktrees
}
