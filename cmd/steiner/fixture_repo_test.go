package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fixtureGitTimeout bounds every git command the fixture helpers run, so a hung
// git cannot stall the package.
const fixtureGitTimeout = 60 * time.Second

// fixtureGitDates pins the template commit's dates so every test process seeds a
// byte-identical repository.
var fixtureGitDates = []string{
	"GIT_AUTHOR_DATE=2026-01-01T00:00:00 +0000",
	"GIT_COMMITTER_DATE=2026-01-01T00:00:00 +0000",
}

var (
	fixtureRepoOnce sync.Once
	fixtureRepoDir  string
	fixtureRepoErr  error
)

// fixtureRepo returns the shared template repository, seeding it once per test
// process. Each caller gets a private copy through setupTestRepo or initRepoAt:
// five git process starts per test dominate a worktree test on Windows.
func fixtureRepo(tb testing.TB) string {
	tb.Helper()
	fixtureRepoOnce.Do(func() {
		fixtureRepoErr = seedFixtureRepo()
	})
	if fixtureRepoErr != nil {
		tb.Fatalf("seed fixture repo: %v", fixtureRepoErr)
	}
	return fixtureRepoDir
}

// seedFixtureRepo creates the template repository outside any test's TempDir so
// copies are cheap. It records the path before seeding so releaseFixtureRepo
// also removes a partial template.
func seedFixtureRepo() error {
	dir, err := os.MkdirTemp("", "steiner-cmd-repo-template")
	if err != nil {
		return fmt.Errorf("create template dir: %w", err)
	}
	fixtureRepoDir = dir
	if err := initFixtureRepo(dir); err != nil {
		return fmt.Errorf("init template repo: %w", err)
	}
	return nil
}

// releaseFixtureRepo removes the template repository. TestMain calls it once the
// run finishes.
func releaseFixtureRepo() error {
	if fixtureRepoDir == "" {
		return nil
	}
	if err := os.RemoveAll(fixtureRepoDir); err != nil {
		return fmt.Errorf("remove fixture repo template: %w", err)
	}
	fixtureRepoDir = ""
	return nil
}

// initFixtureRepo builds the repository the worktree tests used to create per
// test: one commit holding initial.txt on git's default branch, with the test
// identity in .git/config and no remote or linked worktree.
func initFixtureRepo(dir string) error {
	config := [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test User"},
		// Keep git from spawning a detached maintenance run that creates and
		// removes .git/objects/maintenance.lock while tests copy this template.
		{"config", "maintenance.auto", "false"},
		{"config", "gc.auto", "0"},
	}
	for _, args := range config {
		if _, err := runFixtureGit(dir, nil, args...); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "initial.txt"), []byte("initial"), 0o644); err != nil {
		return fmt.Errorf("write initial file: %w", err)
	}
	if _, err := runFixtureGit(dir, nil, "add", "initial.txt"); err != nil {
		return err
	}
	_, err := runFixtureGit(dir, fixtureGitDates, "commit", "-m", "initial commit")
	return err
}

// runFixtureGit runs one git command in workDir with extraEnv appended.
func runFixtureGit(workDir string, extraEnv []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), fixtureGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), extraEnv...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// copyFixtureRepo copies the template into dst, which must be an empty
// directory. The copy is a plain tree copy, so .git stays self-contained with
// its own objects and index, no remote and no linked worktrees.
func copyFixtureRepo(t *testing.T, dst string) {
	t.Helper()
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatalf("read fixture repo destination %q: %v", dst, err)
	}
	if len(entries) != 0 {
		t.Fatalf("fixture repo destination %q is not empty", dst)
	}
	if err := copyTree(fixtureRepo(t), dst); err != nil {
		t.Fatalf("copy fixture repo into %q: %v", dst, err)
	}
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return fmt.Errorf("relative path of %q: %w", path, err)
		}
		if rel == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("stat %q: %w", path, err)
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return fmt.Errorf("create dir %q: %w", target, err)
			}
			return nil
		}
		return copyFixtureFile(path, target, info.Mode().Perm())
	})
}

func copyFixtureFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %q: %w", src, err)
	}
	// The source is only read, so a close error cannot affect the copy.
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("create %q: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		// The partial file is discarded, so the copy error is the one to report.
		_ = out.Close()
		return fmt.Errorf("copy %q: %w", dst, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close %q: %w", dst, err)
	}
	// OpenFile applies the umask, so restore the template's exact mode.
	if err := os.Chmod(dst, perm); err != nil {
		return fmt.Errorf("chmod %q: %w", dst, err)
	}
	return nil
}

// TestFixtureRepoCopyIsCleanAndSelfContained pins the repository shape the
// worktree tests used to build per test, so a copy is interchangeable with a
// freshly initialised repository.
func TestFixtureRepoCopyIsCleanAndSelfContained(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "status", "--porcelain")); out != "" {
		t.Fatalf("copied repo status = %q, want a clean tree", out)
	}
	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-list", "--count", "HEAD")); out != "1" {
		t.Fatalf("copied repo commit count = %q, want 1", out)
	}
	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "config", "user.email")); out != "test@example.com" {
		t.Fatalf("copied repo user.email = %q, want test@example.com", out)
	}
	for _, want := range []struct{ key, value string }{
		{"maintenance.auto", "false"},
		{"gc.auto", "0"},
	} {
		if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "config", "--get", want.key)); out != want.value {
			t.Fatalf("copied repo %s = %q, want %q", want.key, out, want.value)
		}
	}
	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "remote")); out != "" {
		t.Fatalf("copied repo remotes = %q, want none", out)
	}
	if out := runCmdOutput(t, repo, "git", "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 1 {
		t.Fatalf("copied repo worktrees = %q, want only the main worktree", out)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "objects", "info", "alternates")); !os.IsNotExist(err) {
		t.Fatalf("copied repo alternates stat error = %v, want no shared object store", err)
	}
}
