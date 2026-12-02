package oneshot

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/output"
)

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
	for _, branch := range collector.snapshot() {
		if err := deleteMergedDelegatedBranch(ctx, runRoot, targetBranch, branch); err != nil {
			if o.deps.Events != nil {
				o.deps.Events.Emit(output.NewConfigWarningEvent(fmt.Sprintf("oneshot delegated branch cleanup skipped: %s", boundedGitError(err))))
			}
		}
	}
}

func deleteMergedDelegatedBranch(ctx context.Context, root, targetBranch, branch string) error {
	if !strings.HasPrefix(branch, "delegate/") || strings.ContainsAny(branch, "\x00\n\r") {
		return errors.New("invalid delegated branch name")
	}
	ref := "refs/heads/" + branch
	if !validGitRef(ctx, root, ref) {
		return errors.New("invalid delegated branch ref")
	}
	tip, err := runGitOutputEnv(ctx, gitCommandEnv(ctx), root, "show-ref", "--verify", "--hash", ref)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil
		}
		return fmt.Errorf("read delegated branch tip: %w", err)
	}
	tip = strings.TrimSpace(tip)
	target := "refs/heads/" + targetBranch
	if _, err := runGitOutputEnv(ctx, gitCommandEnv(ctx), root, "merge-base", "--is-ancestor", tip, target); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil
		}
		return fmt.Errorf("check delegated branch ancestry: %w", err)
	}
	worktrees, err := runGitOutputEnv(ctx, gitCommandEnv(ctx), root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return fmt.Errorf("list host worktrees: %w", err)
	}
	for _, field := range strings.Split(worktrees, "\x00") {
		if field == "branch "+ref {
			return nil
		}
	}
	if _, err := runGitOutputEnv(ctx, gitCommandEnv(ctx), root, "update-ref", "-d", ref, tip); err != nil {
		return fmt.Errorf("delete merged delegated branch: %w", err)
	}
	return nil
}

func validGitRef(ctx context.Context, root, ref string) bool {
	_, err := runGitOutputEnv(ctx, gitCommandEnv(ctx), root, "check-ref-format", ref)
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
