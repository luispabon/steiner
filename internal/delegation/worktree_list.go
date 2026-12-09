package delegation

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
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
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return nil, err
	}
	entries, err := listWorktreeEntriesHost(ctx, root, options)
	if err != nil {
		return nil, err
	}

	return delegationWorktrees(entries, delegationWorktreeBase(root)), nil
}

// delegationWorktrees keeps entries strictly inside delegationPath with a
// delegate/ branch. The base itself is never a delegation worktree, and the
// trailing separator guards against sibling directories that merely share the
// string prefix (e.g. .steiner/worktrees-other).
func delegationWorktrees(entries []CodeWorktree, delegationPath string) []CodeWorktree {
	delegationPathPrefix := delegationPath + string(filepath.Separator)
	worktrees := make([]CodeWorktree, 0, len(entries))
	for _, entry := range entries {
		if !hasPathPrefix(entry.Path, delegationPathPrefix) {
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
// ending in a separator; Windows compares case-folded like samePath, rune by
// rune so a fold never meets a half-decoded rune.
func hasPathPrefix(path, prefix string) bool {
	if runtime.GOOS != "windows" {
		return strings.HasPrefix(path, prefix)
	}
	rest := path
	for _, want := range prefix {
		got, size := utf8.DecodeRuneInString(rest)
		if size == 0 || !strings.EqualFold(string(got), string(want)) {
			return false
		}
		rest = rest[size:]
	}
	return true
}

// worktreeListing is one parsed git worktree list plus the porcelain format it
// came from. A listing always comes from exactly one format. The newline
// fallback cannot delimit paths, so a listing parsed from it is ambiguous and
// needs independent verification before any destructive use.
type worktreeListing struct {
	entries         []CodeWorktree
	newlineFallback bool
}

// canonicalWorktreeEntries resolves each listed path the way worktreeRoot
// resolves the project root. Git echoes the spelling a worktree was registered
// with, so an 8.3 short or aliased path would otherwise match neither the root
// nor the candidate prune path. A path that cannot be resolved keeps its raw
// spelling; it is then still refused by sameWorktreeFile before any removal.
func canonicalWorktreeEntries(entries []CodeWorktree) []CodeWorktree {
	for i := range entries {
		if !filepath.IsAbs(entries[i].Path) {
			continue
		}
		if resolved, err := worktreeRoot(entries[i].Path); err == nil {
			entries[i].Path = resolved
		}
	}
	return entries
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

// listWorktreeEntriesHost returns every listed worktree with canonicalized
// paths, for callers that do not need the porcelain format behind the listing.
func listWorktreeEntriesHost(ctx context.Context, projectRoot string, options HostGitOptions) ([]CodeWorktree, error) {
	listing, err := listWorktreeListingHost(ctx, projectRoot, options)
	if err != nil {
		return nil, err
	}
	return listing.entries, nil
}

// listWorktreeListingHost parses git worktree list into entries plus the format
// they came from, so provenance is recorded once per listing rather than per
// entry.
func listWorktreeListingHost(ctx context.Context, projectRoot string, options HostGitOptions) (worktreeListing, error) {
	zOut, zErr := worktreeListGitOutput(ctx, projectRoot, options, "worktree", "list", "--porcelain", "-z")
	if zErr == nil {
		// Malformed -z output is a protocol error, never a reason to fall back.
		entries, err := parseWorktreeListPorcelainZ(zOut)
		if err != nil {
			return worktreeListing{}, fmt.Errorf("list worktrees: %w", err)
		}
		return worktreeListing{entries: canonicalWorktreeEntries(entries)}, nil
	}
	// Only Git before 2.36, which does not know -z, may fall back.
	if !isUnsupportedWorktreeListZ(zErr) {
		return worktreeListing{}, fmt.Errorf("list worktrees: %w", zErr)
	}
	if strings.Contains(projectRoot, "\n") {
		return worktreeListing{}, fmt.Errorf("list worktrees: %w", errors.Join(zErr, errors.New("project root contains a newline; the newline porcelain fallback cannot represent it")))
	}
	out, err := worktreeListGitOutput(ctx, projectRoot, options, "worktree", "list", "--porcelain")
	if err != nil {
		return worktreeListing{}, fmt.Errorf("list worktrees: %w", errors.Join(zErr, err))
	}
	entries, err := parseWorktreeListPorcelainNewline(out)
	if err != nil {
		return worktreeListing{}, fmt.Errorf("list worktrees: %w", errors.Join(zErr, err))
	}
	return worktreeListing{entries: canonicalWorktreeEntries(entries), newlineFallback: true}, nil
}

// isUnsupportedWorktreeListZ reports whether err is Git rejecting the -z
// option, which older Git reports as a usage error (exit status 129).
func isUnsupportedWorktreeListZ(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 129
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

// add consumes one NUL-mode porcelain attribute. A non-worktree attribute
// before the worktree line, an empty path, and a duplicate worktree line are
// protocol errors. Unknown attributes after the worktree line are ignored so
// newer Git fields do not fail the listing.
func (r *worktreeRecord) add(field string) error {
	handled, err := r.addWorktree(field)
	if err != nil || handled {
		return err
	}
	if !r.seen {
		return fmt.Errorf("attribute %q before worktree", field)
	}
	if strings.HasPrefix(field, "branch ") {
		ref := strings.TrimPrefix(field, "branch ")
		r.branch = strings.TrimPrefix(ref, "refs/heads/")
	}
	return nil
}

// addNewline consumes one newline-mode porcelain attribute. This mode is the
// old-Git fallback, so it accepts only the attributes that older Git emits and
// rejects anything else rather than misreading a continuation line.
func (r *worktreeRecord) addNewline(field string) error {
	handled, err := r.addWorktree(field)
	if err != nil || handled {
		return err
	}
	if !r.seen {
		return fmt.Errorf("attribute %q before worktree", field)
	}
	switch {
	case strings.HasPrefix(field, "branch "):
		ref := strings.TrimPrefix(field, "branch ")
		if !strings.HasPrefix(ref, "refs/") {
			return fmt.Errorf("invalid branch attribute %q", field)
		}
		r.branch = strings.TrimPrefix(ref, "refs/heads/")
	case strings.HasPrefix(field, "HEAD "):
		if !isObjectID(strings.TrimPrefix(field, "HEAD ")) {
			return fmt.Errorf("invalid HEAD attribute %q", field)
		}
	case field == "detached", field == "bare":
	case field == "locked", strings.HasPrefix(field, "locked "):
	case field == "prunable", strings.HasPrefix(field, "prunable "):
	default:
		return fmt.Errorf("unknown attribute %q after worktree", field)
	}
	return nil
}

func (r *worktreeRecord) addWorktree(field string) (bool, error) {
	if field == "worktree" {
		return false, errors.New("worktree attribute has an empty path")
	}
	if !strings.HasPrefix(field, "worktree ") {
		return false, nil
	}
	if r.seen {
		return false, errors.New("duplicate worktree attribute")
	}
	path := strings.TrimPrefix(field, "worktree ")
	if path == "" {
		return false, errors.New("worktree attribute has an empty path")
	}
	r.seen = true
	r.path = filepath.Clean(filepath.FromSlash(path))
	return true, nil
}

func isObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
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
		return nil, errors.New("worktree list output is empty")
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
// output. This is the fallback for Git older than 2.36, which lacks -z. Real
// Git ends the listing with a blank line, so non-empty output must end in two
// newlines. Only older-Git attributes are accepted, records are terminator
// delimited, and duplicate paths are rejected because a path containing a
// newline would otherwise be misread as a second entry.
func parseWorktreeListPorcelainNewline(out string) ([]CodeWorktree, error) {
	if out == "" {
		return nil, errors.New("worktree list output is empty")
	}
	if !strings.HasSuffix(out, "\n\n") {
		return nil, errors.New("worktree list output is missing its final blank record terminator")
	}
	var worktrees []CodeWorktree
	var record worktreeRecord
	flush := func() error {
		entry, ok := record.entry()
		record.reset()
		if !ok {
			return nil
		}
		for _, existing := range worktrees {
			if samePath(existing.Path, entry.Path) {
				return fmt.Errorf("duplicate worktree path %q", entry.Path)
			}
		}
		worktrees = append(worktrees, entry)
		return nil
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			if err := flush(); err != nil {
				return nil, err
			}
			continue
		}
		if err := record.addNewline(line); err != nil {
			return nil, err
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(worktrees) == 0 {
		return nil, errors.New("worktree list output has no records")
	}
	return worktrees, nil
}
