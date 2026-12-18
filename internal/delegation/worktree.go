package delegation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// ErrWorktreeProvisioning is a sentinel error for worktree provisioning failures.
var ErrWorktreeProvisioning = errors.New("git worktree provisioning failed")

// ErrCodeWorktreeRequiresCommit indicates that a worktree cannot be created because the parent repository has no commit.
var ErrCodeWorktreeRequiresCommit = errors.New("worktree requires a commit")

// ErrWorktreeNotDelegation indicates an attempt to prune a worktree that is not owned by delegation.
var ErrWorktreeNotDelegation = errors.New("worktree is not delegation-owned")

// ErrWorktreePathEscape indicates that the worktree path would escape the delegation directory.
var ErrWorktreePathEscape = errors.New("worktree id escapes the delegation worktrees directory")

// providerRelativeWorktreePath computes a project-relative, slash-separated
// path for a worktree to expose in the provider result, so the model sees the
// same form on every platform. It returns an empty string if the path cannot be
// safely resolved as relative to the project root or if it doesn't fall under
// .steiner/worktrees/.
func providerRelativeWorktreePath(projectRoot, worktreePath string) string {
	if projectRoot == "" || worktreePath == "" {
		return ""
	}

	absRoot, err := worktreeRoot(projectRoot)
	if err != nil {
		return ""
	}

	absWorktree, err := worktreeRoot(worktreePath)
	if err != nil {
		return ""
	}

	rel, err := filepath.Rel(absRoot, absWorktree)
	if err != nil {
		return ""
	}

	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return ""
	}

	if !strings.HasPrefix(rel, ".steiner"+string(filepath.Separator)+"worktrees"+string(filepath.Separator)) {
		return ""
	}

	return filepath.ToSlash(rel)
}

// worktreeMu serializes git worktree mutations (add, remove, prune, branch
// deletion) against the same .git metadata store to avoid index-lock races
// between concurrent provisioning and pruning.
var worktreeMu sync.Mutex

// removeAll wraps os.RemoveAll so tests can inject stale-checkout cleanup
// failures without affecting git worktree removal.
var removeAll = os.RemoveAll

// worktreeSeq is a process-local monotonic sequence minted at provisioning and
// kept out of the child ID sequence. It makes the worktree leaf unique even
// when two conversations mint the same public agent ID, and it never resets: a
// kept worktree owns its leaf until it is pruned.
var worktreeSeq atomic.Uint64

// errWorktreeSequenceExhausted reports that the worktree leaf space is spent.
// Allocation must fail instead of wrapping, because a wrapped value would
// reuse a kept worktree's leaf and branch.
var errWorktreeSequenceExhausted = errors.New("worktree sequence space exhausted")

// nextWorktreeSeq mints the sequence inserted into the worktree leaf. It
// returns an error once the counter reaches MaxUint64, so the last valid leaf
// uses MaxUint64 and no earlier leaf is ever reissued.
func nextWorktreeSeq() (uint64, error) {
	for {
		current := worktreeSeq.Load()
		if current == math.MaxUint64 {
			return 0, errWorktreeSequenceExhausted
		}
		if worktreeSeq.CompareAndSwap(current, current+1) {
			return current + 1, nil
		}
	}
}

// worktreeLeaf names a worktree directory: the agent ID the model sees plus
// the provisioning sequence that keeps repeated public IDs distinct.
func worktreeLeaf(agentID string, sequence uint64) string {
	return fmt.Sprintf("%s-wt-%d", agentID, sequence)
}

// CodeWorktree describes the provisioned checkout for a delegation run.
type CodeWorktree struct {
	Path   string
	Branch string
}

// getParentBranchName returns the current branch of the parent repo, or "detached" if HEAD is detached.
func getParentBranchNameHost(ctx context.Context, projectRoot string, options HostGitOptions) (string, error) {
	if _, err := gitOutputHost(ctx, projectRoot, options, "rev-parse", "--is-inside-work-tree"); err != nil {
		return "", err
	}
	out, err := gitOutputHost(ctx, projectRoot, options, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		if _, verifyErr := gitOutputHost(ctx, projectRoot, options, "rev-parse", "--verify", "HEAD"); verifyErr != nil {
			return "", ErrCodeWorktreeRequiresCommit
		}
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "HEAD" {
		branch = "detached"
	}
	return branch, nil
}

// sanitizeBranchName removes or replaces characters that are unsafe in git branch names
// or filesystem paths. It preserves "/" for nested namespacing.
func sanitizeBranchName(name string) string {
	// Git disallows these characters in branch names:
	// space, ~, ^, :, ?, *, [, leading/trailing /, consecutive /, trailing .lock, ..
	// Also disallow backslash for cross-platform safety.
	// We'll replace these with underscores, and strip leading/trailing slashes.

	// Replace problematic characters with underscores.
	name = regexp.MustCompile(`[~^:?\[\]\\*\x00]`).ReplaceAllString(name, "_")

	// Replace spaces with underscores.
	name = strings.ReplaceAll(name, " ", "_")

	// Remove leading/trailing slashes.
	name = strings.Trim(name, "/")

	// Replace consecutive slashes with a single slash.
	name = regexp.MustCompile(`/+`).ReplaceAllString(name, "/")

	// Remove trailing .lock suffix (not strictly necessary but defensive).
	name = strings.TrimSuffix(name, ".lock")

	// Handle double-dot path component edge case.
	name = strings.ReplaceAll(name, "..", "_")

	return name
}

// checkCodeWorktreeFeasibleHost runs the checks that can fail before any git
// worktree work, so callers can surface them synchronously ahead of dequeue-time
// provisioning.
func checkCodeWorktreeFeasibleHost(ctx context.Context, projectRoot string, options HostGitOptions) error {
	_, _, err := worktreeIdentityHost(ctx, projectRoot, options)
	return err
}

// worktreeIdentity derives the sanitized parent branch name and process hash
// that make worktree paths collision-free.
func worktreeIdentityHost(ctx context.Context, projectRoot string, options HostGitOptions) (sanitizedBranch, processHash string, err error) {
	parentBranch, err := getParentBranchNameHost(ctx, projectRoot, options)
	if err != nil {
		return "", "", fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, err))
	}
	processHash, err = getProcessHash()
	if err != nil {
		return "", "", fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, fmt.Errorf("get process hash: %w", err)))
	}
	return sanitizeBranchName(parentBranch), processHash, nil
}

// provisioningErrorDetailLimit bounds how much of git's output a provisioning
// failure carries into the model-facing delegate error.
const provisioningErrorDetailLimit = 400

// truncateDetailTail keeps the last max runes of s behind an ellipsis. git's
// diagnostic line comes last, while the echoed command line (long on Windows
// worktree paths) comes first, so an over-long detail must drop its head.
func truncateDetailTail(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max < 3 {
		return string(runes[len(runes)-max:])
	}
	return "..." + string(runes[len(runes)-(max-3):])
}

// provisionWorktreeFailure wraps a provisioning failure with
// ErrWorktreeProvisioning while keeping the underlying cause, so git's stderr
// (for example "fatal: '$GIT_DIR' too big") reaches the caller.
func provisionWorktreeFailure(err error) error {
	detail := errors.New(truncateDetailTail(err.Error(), provisioningErrorDetailLimit))
	return fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, detail))
}

// ProvisionCodeWorktree provisions a new worktree for the given agentID,
// branching from the current HEAD. It holds worktreeMu for the entire
// provisioning and verification critical section to serialize concurrent
// git worktree add calls. The worktree path and branch are derived from the
// process hash, parent branch name, agentID, and a process-local sequence, so
// distinct provisioning events stay isolated even when they share an agent ID.
func ProvisionCodeWorktree(ctx context.Context, projectRoot, agentID string) (CodeWorktree, error) {
	return provisionCodeWorktreeHost(ctx, projectRoot, agentID, HostGitOptions{})
}

func provisionCodeWorktreeHost(ctx context.Context, projectRoot, agentID string, options HostGitOptions) (CodeWorktree, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()

	// A root that cannot be canonicalized cannot be matched against Git's
	// worktree paths, so provisioning fails closed rather than clobbering one.
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return CodeWorktree{}, fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, err))
	}

	sanitizedBranch, processHash, err := worktreeIdentityHost(ctx, root, options)
	if err != nil {
		return CodeWorktree{}, err
	}

	// Construct the nested worktree path and branch name. The sequence is
	// allocated inside worktreeMu so no concurrent provisioning can take this
	// value between prediction and use; exhaustion fails the call rather than
	// reusing a leaf.
	sequence, err := nextWorktreeSeq()
	if err != nil {
		return CodeWorktree{}, fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, err))
	}
	relID := filepath.Join(processHash, sanitizedBranch, worktreeLeaf(agentID, sequence))
	worktreePath := filepath.Join(canonicalDelegationWorktreeBase(root), relID)
	branchName := "delegate/" + strings.ReplaceAll(relID, string(filepath.Separator), "/")

	// Prune stale metadata and remove any existing path at this location.
	if err := runHostGit(ctx, root, options, "worktree", "prune"); err != nil {
		return CodeWorktree{}, provisionWorktreeFailure(err)
	}

	// Refuse to clobber a path that is still a registered worktree: kept
	// worktrees may hold uncommitted or unmerged work needed by follow_up.
	// samePath folds case on Windows so a differently-cased projectRoot cannot
	// slip past this check and delete the registered checkout, and
	// sameWorktreeFile catches alias spellings of the same directory. A
	// listing error fails closed because the following RemoveAll could destroy
	// that checkout.
	registered, err := listWorktreeEntriesHost(ctx, root, options)
	if err != nil {
		return CodeWorktree{}, fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, fmt.Errorf("list registered worktrees: %w", err)))
	}
	for _, e := range registered {
		same := samePath(e.Path, worktreePath)
		if !same {
			var statErr error
			same, statErr = sameWorktreeFile(e.Path, worktreePath)
			if statErr != nil {
				return CodeWorktree{}, fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, fmt.Errorf("compare worktree identity: %w", statErr)))
			}
		}
		if same {
			return CodeWorktree{}, fmt.Errorf("provision worktree: %w", errors.Join(ErrWorktreeProvisioning, fmt.Errorf("worktree %s already exists (branch %s); refusing to overwrite", worktreePath, e.Branch)))
		}
	}

	// Remove any stale checkout path.
	if err := os.RemoveAll(worktreePath); err != nil {
		return CodeWorktree{}, provisionWorktreeFailure(err)
	}

	// Ensure parent directory exists.
	if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
		return CodeWorktree{}, provisionWorktreeFailure(err)
	}

	// Create the worktree, branching from current HEAD.
	if err := runHostGit(ctx, root, options, "worktree", "add", "-b", branchName, worktreePath, "HEAD"); err != nil {
		// Best-effort cleanup on failure.
		_ = runHostGit(ctx, root, options, "worktree", "prune")
		_ = os.RemoveAll(worktreePath)
		return CodeWorktree{}, provisionWorktreeFailure(err)
	}

	// Verify the worktree was created correctly.
	if err := verifyCodeWorktreeHost(ctx, worktreePath, branchName, options); err != nil {
		// Best-effort cleanup on failure.
		_ = runHostGit(ctx, root, options, "worktree", "prune")
		_ = os.RemoveAll(worktreePath)
		return CodeWorktree{}, provisionWorktreeFailure(err)
	}

	return CodeWorktree{
		Path:   worktreePath,
		Branch: branchName,
	}, nil
}

// DirtyPaths returns the list of modified/untracked paths in the project,
// by parsing git status --porcelain -z. Renames and copies contribute both the
// new and the original path. Returns an empty slice if the tree is clean.
func DirtyPaths(ctx context.Context, projectRoot string) ([]string, error) {
	return dirtyPathsHost(ctx, projectRoot, HostGitOptions{})
}

func dirtyPathsHost(ctx context.Context, projectRoot string, options HostGitOptions) ([]string, error) {
	out, err := gitOutputHost(ctx, projectRoot, options, "status", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	return parsePorcelainStatusPaths(out), nil
}

// parsePorcelainStatusPaths returns the paths in `git status --porcelain -z`
// output. In -z format a rename or copy entry is "XY new\x00old\x00", so both
// the new and the original path are reported. The status prefix is never
// trimmed: it decides whether the next record is a path.
func parsePorcelainStatusPaths(statusOut string) []string {
	records := strings.Split(statusOut, "\x00")
	paths := make([]string, 0, len(records))
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) <= 3 {
			continue
		}
		paths = append(paths, record[3:])
		if record[0] == 'R' || record[0] == 'C' || record[1] == 'R' || record[1] == 'C' {
			i++
			if i < len(records) && records[i] != "" {
				paths = append(paths, records[i])
			}
		}
	}
	return paths
}

// Internal helpers.

func verifyCodeWorktreeHost(ctx context.Context, worktreePath, wantBranch string, options HostGitOptions) error {
	if stat, err := os.Stat(worktreePath); err != nil {
		return fmt.Errorf("verify worktree path: %w", err)
	} else if !stat.IsDir() {
		return fmt.Errorf("verify worktree path: %s is not a directory", worktreePath)
	}

	out, err := gitOutputHost(ctx, worktreePath, options, "branch", "--show-current")
	if err != nil {
		return err
	}
	gotBranch := strings.TrimSpace(out)
	if gotBranch != wantBranch {
		return fmt.Errorf("verify worktree branch: got %q, want %q", gotBranch, wantBranch)
	}

	// A plain directory nested inside another checkout reports that checkout as
	// its toplevel, so the branch check alone would accept the main tree as a
	// worktree fallback.
	topOut, err := gitOutputHost(ctx, worktreePath, options, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	gotTop, err := worktreeRoot(strings.TrimSpace(topOut))
	if err != nil {
		return fmt.Errorf("verify worktree toplevel: %w", err)
	}
	wantTop, err := worktreeRoot(worktreePath)
	if err != nil {
		return fmt.Errorf("verify worktree toplevel: %w", err)
	}
	if !samePath(gotTop, wantTop) {
		return fmt.Errorf("verify worktree toplevel: got %q, want %q", gotTop, wantTop)
	}

	return nil
}
