package oneshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/luispabon/steiner/internal/session"
)

// Worktree describes the provisioned checkout for a oneshot run.
type Worktree struct {
	Path       string
	BranchName string
	StartPoint string
}

// ProvisionWorktree creates or re-provisions the run worktree from the resolved base,
// preferring origin/main and falling back to the repository's local HEAD.
func ProvisionWorktree(ctx context.Context, projectRoot string, identity RunIdentity) (Worktree, error) {
	startPoint, err := resolveWorktreeStartPoint(ctx, projectRoot)
	if err != nil {
		return Worktree{}, fmt.Errorf("resolve worktree start point: %w", err)
	}
	return provisionWorktreeAt(ctx, projectRoot, identity, startPoint)
}

func provisionWorktreeAt(ctx context.Context, projectRoot string, identity RunIdentity, startPoint string) (Worktree, error) {
	if err := session.EnsureSteinerProjectDir(projectRoot); err != nil {
		return Worktree{}, err
	}

	worktreePath := identity.WorktreePath(projectRoot)
	if err := prepareWorktreePath(ctx, projectRoot, worktreePath); err != nil {
		return Worktree{}, err
	}

	if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
		return Worktree{}, fmt.Errorf("create worktree parent directory: %w", err)
	}

	branchName := identity.BranchName()
	if err := addWorktree(ctx, projectRoot, worktreePath, branchName, startPoint); err != nil {
		if retryErr := recoverWorktreePath(ctx, projectRoot, identity, startPoint, err); retryErr != nil {
			return Worktree{}, retryErr
		}
	}

	if err := verifyWorktree(ctx, worktreePath, branchName); err != nil {
		return Worktree{}, err
	}

	if err := session.EnsureSteinerProjectDir(worktreePath); err != nil {
		return Worktree{}, err
	}

	return Worktree{
		Path:       worktreePath,
		BranchName: branchName,
		StartPoint: startPoint,
	}, nil
}

// CleanupWorktree prunes worktree metadata, removes the checkout and stale admin dirs,
// then discards the run branch. Cleanup means discard, so the branch is force deleted.
func CleanupWorktree(ctx context.Context, projectRoot string, identity RunIdentity) error {
	worktreePath := identity.WorktreePath(projectRoot)
	if err := runGit(ctx, projectRoot, "worktree", "prune"); err != nil {
		return err
	}
	if err := runGit(ctx, projectRoot, "worktree", "remove", "--force", worktreePath); err != nil {
		if !isGitWorktreeRemovalMissingPath(err) {
			return err
		}
	}
	if err := os.RemoveAll(worktreePath); err != nil {
		return fmt.Errorf("remove worktree path: %w", err)
	}
	if err := removeWorktreeAdminDir(ctx, projectRoot, identity); err != nil {
		return err
	}

	branchName := identity.BranchName()
	if err := runGit(ctx, projectRoot, "branch", "-D", branchName); err != nil && !isGitBranchNotFound(err) {
		return err
	}
	return nil
}

func prepareWorktreePath(ctx context.Context, projectRoot, worktreePath string) error {
	if err := runGit(ctx, projectRoot, "worktree", "prune"); err != nil {
		return err
	}
	if err := removeWorktreeAdminDirFromPath(ctx, projectRoot, worktreePath); err != nil {
		return err
	}
	if err := os.RemoveAll(worktreePath); err != nil {
		return fmt.Errorf("clear worktree path: %w", err)
	}
	return nil
}

func recoverWorktreePath(ctx context.Context, projectRoot string, identity RunIdentity, startPoint string, addErr error) error {
	if err := runGit(ctx, projectRoot, "worktree", "prune"); err != nil {
		return errors.Join(fmt.Errorf("prune worktree metadata after add failure: %w", err), addErr)
	}
	if err := removeWorktreeAdminDir(ctx, projectRoot, identity); err != nil {
		return errors.Join(fmt.Errorf("remove stale worktree admin dir after add failure: %w", err), addErr)
	}
	if err := os.RemoveAll(identity.WorktreePath(projectRoot)); err != nil {
		return errors.Join(fmt.Errorf("remove stale worktree path after add failure: %w", err), addErr)
	}

	if retryErr := addWorktree(ctx, projectRoot, identity.WorktreePath(projectRoot), identity.BranchName(), startPoint); retryErr != nil {
		return errors.Join(fmt.Errorf("add worktree after cleanup: %w", retryErr), addErr)
	}
	return nil
}

func verifyWorktree(ctx context.Context, worktreePath, wantBranch string) error {
	if stat, err := os.Stat(worktreePath); err != nil {
		return fmt.Errorf("verify worktree path: %w", err)
	} else if !stat.IsDir() {
		return fmt.Errorf("verify worktree path: %s is not a directory", worktreePath)
	}

	out, err := gitOutput(ctx, worktreePath, "branch", "--show-current")
	if err != nil {
		return err
	}
	gotBranch := strings.TrimSpace(out)
	if gotBranch != wantBranch {
		return fmt.Errorf("verify worktree branch: got %q, want %q", gotBranch, wantBranch)
	}

	return nil
}

func runGit(ctx context.Context, workDir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workDir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = append(gitCommandEnv(ctx), "LC_ALL=C")
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return nil
}

func gitOutput(ctx context.Context, workDir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workDir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = append(gitCommandEnv(ctx), "LC_ALL=C")
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.String(), nil
}

func removeWorktreeAdminDir(ctx context.Context, projectRoot string, identity RunIdentity) error {
	commonDir, err := gitOutput(ctx, projectRoot, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	return removeWorktreeAdminDirAt(projectRoot, strings.TrimSpace(commonDir), identity.ID)
}

func addWorktree(ctx context.Context, projectRoot, worktreePath, branchName, startPoint string) error {
	if branchExists(ctx, projectRoot, branchName) {
		return runGit(ctx, projectRoot, "worktree", "add", worktreePath, branchName)
	}
	return runGit(ctx, projectRoot, "worktree", "add", "-b", branchName, worktreePath, startPoint)
}

// resolveWorktreeStartPoint resolves the commit a oneshot branch starts from:
// origin/main when it resolves, otherwise the repository's local HEAD.
func resolveWorktreeStartPoint(ctx context.Context, projectRoot string) (string, error) {
	sha, err := gitOutput(ctx, projectRoot, "rev-parse", "--verify", "--quiet", "origin/main^{commit}")
	sha = strings.TrimSpace(sha)
	if err == nil && sha != "" {
		return sha, nil
	}
	sha, err = gitOutput(ctx, projectRoot, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("resolve worktree start point: %w", err)
	}
	sha = strings.TrimSpace(sha)
	return sha, nil
}

func branchExists(ctx context.Context, projectRoot, branchName string) bool {
	if _, err := gitOutput(ctx, projectRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+branchName); err == nil {
		return true
	}
	return false
}

func removeWorktreeAdminDirFromPath(ctx context.Context, projectRoot, worktreePath string) error {
	id := filepath.Base(worktreePath)
	commonDir, err := gitOutput(ctx, projectRoot, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	return removeWorktreeAdminDirAt(projectRoot, strings.TrimSpace(commonDir), strings.TrimPrefix(id, "oneshot-"))
}

func removeWorktreeAdminDirAt(projectRoot, commonDir, id string) error {
	adminDir := commonDir
	if !filepath.IsAbs(adminDir) {
		adminDir = filepath.Join(projectRoot, adminDir)
	}
	adminDir = filepath.Join(adminDir, "worktrees", "oneshot-"+id)
	if err := os.RemoveAll(adminDir); err != nil {
		return fmt.Errorf("remove worktree admin dir: %w", err)
	}
	return nil
}

// isGitBranchNotFound reports whether err is git's error for a branch ref that no longer exists.
func isGitBranchNotFound(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "not found")
}

func isGitWorktreeRemovalMissingPath(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "not a working tree") || strings.Contains(msg, "is not a working tree") || strings.Contains(msg, "is not a valid working tree")
}
