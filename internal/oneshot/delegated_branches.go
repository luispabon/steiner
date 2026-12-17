package oneshot

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

const (
	delegatedBranchCleanupTimeout = 5 * time.Second
	delegatedBranchWaitDelay      = 250 * time.Millisecond
)

var errGitRefMissing = errors.New("git ref is missing")

type delegatedBranchCollector struct {
	mu       sync.Mutex
	branches map[string]struct{}
}

func newDelegatedBranchCollector() *delegatedBranchCollector {
	return &delegatedBranchCollector{branches: make(map[string]struct{})}
}

func (c *delegatedBranchCollector) record(branch string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.branches[branch] = struct{}{}
}

func (c *delegatedBranchCollector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	branches := make([]string, 0, len(c.branches))
	for branch := range c.branches {
		branches = append(branches, branch)
	}
	return branches
}

func (o *Orchestrator) cleanupMergedDelegatedBranches(ctx context.Context, collector *delegatedBranchCollector, runRoot, targetBranch string) {
	if collector == nil || o.deps.SandboxStatus != "active" {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), delegatedBranchCleanupTimeout)
	defer cancel()
	for _, branch := range collector.snapshot() {
		if err := deleteMergedDelegatedBranch(cleanupCtx, runRoot, targetBranch, branch); err != nil && o.deps.Events != nil {
			o.deps.Events.Emit(output.NewConfigWarningEvent(fmt.Sprintf("oneshot delegated branch cleanup skipped: %s", boundedGitError(err))))
		}
	}
}

type cleanupRefs struct {
	ref         string
	targetRef   string
	delegateOID string
	targetOID   string
}

func deleteMergedDelegatedBranch(ctx context.Context, root, targetBranch, branch string) error {
	refs, ready, err := resolveCleanupRefs(ctx, root, targetBranch, branch)
	if err != nil || !ready {
		return err
	}
	if safe, err := worktreesSafeForRefCleanup(ctx, root, refs.ref); err != nil {
		return fmt.Errorf("inspect host worktrees: %w", err)
	} else if !safe {
		return nil
	}
	if err := deleteRefIfUnchanged(ctx, root, refs.targetRef, refs.targetOID, refs.ref, refs.delegateOID); err != nil {
		return fmt.Errorf("delete merged delegated branch: %w", err)
	}
	return nil
}

// resolveCleanupRefs validates the delegated and target refs and reports whether
// the delegated branch is merged into the target. ready is false when a ref is
// missing or the branch is not an ancestor of the target.
func resolveCleanupRefs(ctx context.Context, root, targetBranch, branch string) (cleanupRefs, bool, error) {
	if !strings.HasPrefix(branch, "delegate/") || strings.ContainsAny(branch, "\x00\n\r") {
		return cleanupRefs{}, false, errors.New("invalid delegated branch name")
	}
	ref := "refs/heads/" + branch
	targetRef := "refs/heads/" + targetBranch
	if !validGitRef(ctx, root, ref) || !validGitRef(ctx, root, targetRef) {
		return cleanupRefs{}, false, errors.New("invalid branch ref")
	}
	delegateOID, err := resolveGitRef(ctx, root, ref)
	if errors.Is(err, errGitRefMissing) {
		return cleanupRefs{}, false, nil
	}
	if err != nil {
		return cleanupRefs{}, false, fmt.Errorf("read delegated branch tip: %w", err)
	}
	targetOID, err := resolveGitRef(ctx, root, targetRef)
	if errors.Is(err, errGitRefMissing) {
		return cleanupRefs{}, false, nil
	}
	if err != nil {
		return cleanupRefs{}, false, fmt.Errorf("read target branch tip: %w", err)
	}
	if _, err := cleanupGitOutput(ctx, gitGraphEnv(ctx), root, "--no-replace-objects", "merge-base", "--is-ancestor", delegateOID, targetOID); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return cleanupRefs{}, false, nil
		}
		return cleanupRefs{}, false, fmt.Errorf("check delegated branch ancestry: %w", err)
	}
	return cleanupRefs{ref: ref, targetRef: targetRef, delegateOID: delegateOID, targetOID: targetOID}, true, nil
}

func resolveGitRef(ctx context.Context, root, ref string) (string, error) {
	out, err := cleanupGitOutput(ctx, gitCommandEnv(ctx), root, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", ref)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		name, oid, found := strings.Cut(line, " ")
		if !found || name != ref {
			continue
		}
		oid, symref, found := strings.Cut(oid, " ")
		if !found || symref != "" {
			return "", errors.New("symbolic git ref is not eligible for cleanup")
		}
		if oid == "" || strings.ContainsAny(oid, "\r\n \t") {
			return "", errors.New("git returned an invalid object id")
		}
		return oid, nil
	}
	return "", errGitRefMissing
}

func worktreesSafeForRefCleanup(ctx context.Context, root, ref string) (bool, error) {
	worktrees, err := cleanupGitOutput(ctx, gitCommandEnv(ctx), root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	var fields []string
	for _, field := range strings.Split(worktrees, "\x00") {
		if field == "" {
			if len(fields) > 0 {
				if safe, err := inspectWorktreeState(ctx, fields, ref); err != nil || !safe {
					return safe, err
				}
				fields = nil
			}
			continue
		}
		fields = append(fields, field)
	}
	if len(fields) > 0 {
		return inspectWorktreeState(ctx, fields, ref)
	}
	return true, nil
}

func parseWorktreeState(fields []string, ref string) (string, bool, bool, error) {
	path := ""
	head := false
	detached := false
	branch := false
	bare := false
	for _, field := range fields {
		switch {
		case strings.HasPrefix(field, "worktree "):
			path = strings.TrimPrefix(field, "worktree ")
		case strings.HasPrefix(field, "HEAD "):
			head = true
		case field == "detached":
			detached = true
		case strings.HasPrefix(field, "branch "):
			branch = true
			if field == "branch "+ref {
				return "", false, false, nil
			}
		case field == "bare":
			bare = true
		}
	}
	if bare {
		return "", false, true, nil
	}
	if path == "" || !head || detached == branch {
		return "", false, false, errors.New("worktree state is incomplete or unreadable")
	}
	return path, detached, true, nil
}

func inspectWorktreeState(ctx context.Context, fields []string, ref string) (bool, error) {
	path, _, safe, err := parseWorktreeState(fields, ref)
	if err != nil || !safe {
		return safe, err
	}
	gitDir, err := cleanupGitOutput(ctx, gitCommandEnv(ctx), path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	gitDir = strings.TrimSpace(gitDir)
	if gitDir == "" {
		return false, errors.New("detached worktree has no git directory")
	}
	for _, state := range []string{"rebase-apply", "rebase-merge", "BISECT_START", "BISECT_LOG", "BISECT_NAMES"} {
		if _, err := os.Stat(filepath.Join(gitDir, state)); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return true, nil
}

func deleteRefIfUnchanged(ctx context.Context, root, targetRef, targetOID, delegateRef, delegateOID string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", root, "update-ref", "--no-deref", "--stdin", "-z")
	cmd.Env = gitCommandEnv(ctx)
	cmd.WaitDelay = delegatedBranchWaitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open update-ref input: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("open update-ref output: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start update-ref transaction: %w", err)
	}
	reader := bufio.NewReader(stdout)
	prefix := updateRefTransactionScript(targetRef, targetOID, delegateRef, delegateOID)
	if _, err := stdin.Write(prefix); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		return fmt.Errorf("prepare update-ref transaction: %w", err)
	}
	prepared := false
	for {
		line, readErr := reader.ReadString('\n')
		if strings.TrimSpace(line) == "prepare: ok" {
			prepared = true
			break
		}
		if readErr != nil {
			_ = stdin.Close()
			waitErr := cmd.Wait()
			return fmt.Errorf("prepare update-ref transaction: %w: %s %s", errors.Join(readErr, waitErr), strings.TrimSpace(line), strings.TrimSpace(stderr.String()))
		}
	}
	defer func() {
		if !prepared {
			_ = stdin.Close()
			_ = cmd.Wait()
		}
	}()
	for _, item := range []struct{ ref, oid string }{{targetRef, targetOID}, {delegateRef, delegateOID}} {
		current, err := resolveGitRef(ctx, root, item.ref)
		if err != nil || current != item.oid {
			_ = stdin.Close()
			waitErr := cmd.Wait()
			prepared = false
			return fmt.Errorf("ref changed or became symbolic during update-ref transaction: %w", errors.Join(err, waitErr))
		}
	}
	if _, err := stdin.Write([]byte("commit\x00")); err != nil {
		_ = stdin.Close()
		waitErr := cmd.Wait()
		prepared = false
		return fmt.Errorf("commit update-ref transaction: %w", errors.Join(err, waitErr))
	}
	if err := stdin.Close(); err != nil {
		waitErr := cmd.Wait()
		prepared = false
		return fmt.Errorf("close update-ref transaction: %w", errors.Join(err, waitErr))
	}
	if err := cmd.Wait(); err != nil {
		prepared = false
		return fmt.Errorf("commit update-ref transaction: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	prepared = false
	return nil
}

// updateRefTransactionScript builds the update-ref --stdin script that verifies
// both refs at their expected object ids and deletes the delegated branch.
func updateRefTransactionScript(targetRef, targetOID, delegateRef, delegateOID string) []byte {
	return []byte("start\x00option no-deref\x00verify " + targetRef + "\x00" + targetOID + "\x00option no-deref\x00delete " + delegateRef + "\x00" + delegateOID + "\x00prepare\x00")
}

func gitGraphEnv(ctx context.Context) []string {
	env := append([]string(nil), gitCommandEnv(ctx)...)
	return append(env, "GIT_GRAFT_FILE=/dev/null", "GIT_NO_LAZY_FETCH=1")
}

func cleanupGitOutput(ctx context.Context, env []string, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	cmd.Env = env
	cmd.WaitDelay = delegatedBranchWaitDelay
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func validGitRef(ctx context.Context, root, ref string) bool {
	_, err := cleanupGitOutput(ctx, gitCommandEnv(ctx), root, "check-ref-format", ref)
	return err == nil
}

func boundedGitError(err error) string {
	const limit = 240
	message := strings.Join(strings.Fields(err.Error()), " ")
	if len(message) > limit {
		message = message[:limit]
	}
	return message
}
