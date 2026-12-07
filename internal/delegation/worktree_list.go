package delegation

import (
	"context"
	"errors"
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

// worktreeListGitOutput is a test seam for the two porcelain flavors so tests
// can simulate Git versions without -z support.
var worktreeListGitOutput = gitOutputHost

func listWorktreeEntriesHost(ctx context.Context, projectRoot string, options HostGitOptions) ([]CodeWorktree, error) {
	zOut, zErr := worktreeListGitOutput(ctx, projectRoot, options, "worktree", "list", "--porcelain", "-z")
	if zErr == nil {
		entries, err := parseWorktreeListPorcelainZ(zOut)
		if err == nil {
			return entries, nil
		}
		zErr = err
	}

	// Git before 2.36 has no worktree list -z; fall back to newline porcelain.
	out, err := worktreeListGitOutput(ctx, projectRoot, options, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", errors.Join(zErr, err))
	}
	entries, err := parseWorktreeListPorcelainNewline(out)
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", errors.Join(zErr, err))
	}
	return entries, nil
}

// worktreeRecord accumulates the attributes of one porcelain record.
type worktreeRecord struct {
	path   string
	branch string
	seen   bool
}

func (r *worktreeRecord) reset() {
	r.path = ""
	r.branch = ""
	r.seen = false
}

// add consumes one porcelain attribute. A non-worktree attribute before the
// worktree line, an empty path, and a duplicate worktree line are protocol
// errors. Unknown attributes after the worktree line are ignored so newer Git
// fields do not fail the listing.
func (r *worktreeRecord) add(field string) error {
	switch {
	case strings.HasPrefix(field, "worktree "):
		if r.seen {
			return errors.New("duplicate worktree attribute")
		}
		path := strings.TrimPrefix(field, "worktree ")
		if path == "" {
			return errors.New("worktree attribute has an empty path")
		}
		r.seen = true
		r.path = filepath.Clean(filepath.FromSlash(path))
	case field == "worktree":
		return errors.New("worktree attribute has an empty path")
	case !r.seen:
		return fmt.Errorf("attribute %q before worktree", field)
	case strings.HasPrefix(field, "branch "):
		ref := strings.TrimPrefix(field, "branch ")
		r.branch = strings.TrimPrefix(ref, "refs/heads/")
	}
	return nil
}

func (r *worktreeRecord) entry() (CodeWorktree, bool) {
	if !r.seen {
		return CodeWorktree{}, false
	}
	return CodeWorktree{Path: r.path, Branch: r.branch}, true
}

// parseWorktreeListPorcelainZ parses git worktree list --porcelain -z output.
// Fields are NUL-terminated and each record ends with an empty field, so
// non-empty output must end in two NULs. The -z form keeps paths verbatim, so
// a path may contain spaces, quotes, or newlines. Paths are stored cleaned and
// in the host's native separator form because Git emits forward slashes on
// Windows.
func parseWorktreeListPorcelainZ(out string) ([]CodeWorktree, error) {
	if out == "" {
		return nil, nil
	}
	if !strings.HasSuffix(out, "\x00\x00") {
		return nil, errors.New("worktree list output is missing its record terminator")
	}
	var worktrees []CodeWorktree
	var record worktreeRecord
	for _, field := range strings.Split(out, "\x00") {
		if field == "" {
			if entry, ok := record.entry(); ok {
				worktrees = append(worktrees, entry)
			}
			record.reset()
			continue
		}
		if err := record.add(field); err != nil {
			return nil, err
		}
	}
	return worktrees, nil
}

// parseWorktreeListPorcelainNewline parses git worktree list --porcelain
// output. Records end at an empty line; EOF also ends the last record. This is
// the fallback for Git older than 2.36, which lacks -z, so a path containing a
// newline cannot be represented in this mode.
func parseWorktreeListPorcelainNewline(out string) ([]CodeWorktree, error) {
	var worktrees []CodeWorktree
	var record worktreeRecord
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			if entry, ok := record.entry(); ok {
				worktrees = append(worktrees, entry)
			}
			record.reset()
			continue
		}
		if err := record.add(line); err != nil {
			return nil, err
		}
	}
	if entry, ok := record.entry(); ok {
		worktrees = append(worktrees, entry)
	}
	return worktrees, nil
}
