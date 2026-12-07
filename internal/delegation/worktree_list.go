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
	out, err := gitOutputHost(ctx, projectRoot, options, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}

	return parseWorktreeListPorcelain(out), nil
}

// parseWorktreeListPorcelain parses git worktree list --porcelain -z output.
// The -z form keeps paths verbatim instead of quoting or splitting them, so a
// path may contain spaces, quotes, or newlines. Fields are NUL-terminated and
// records end with an empty field. Paths are stored cleaned and in the host's
// native separator form because Git emits forward slashes on Windows.
func parseWorktreeListPorcelain(out string) []CodeWorktree {
	var worktrees []CodeWorktree
	path := ""
	branch := ""
	flush := func() {
		if path == "" {
			return
		}
		worktrees = append(worktrees, CodeWorktree{Path: path, Branch: branch})
		path = ""
		branch = ""
	}

	for _, field := range strings.Split(out, "\x00") {
		if field == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(field, "worktree "):
			path = filepath.Clean(filepath.FromSlash(strings.TrimPrefix(field, "worktree ")))
		case strings.HasPrefix(field, "branch "):
			ref := strings.TrimPrefix(field, "branch ")
			branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	flush()

	return worktrees
}
