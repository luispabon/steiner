package delegation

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

// testCommandTimeout bounds every git command the delegation tests run, so a
// hung git cannot stall the package.
const testCommandTimeout = 60 * time.Second

// fixtureCommitEnv pins the template commit's dates so every test process
// seeds a byte-identical repository.
var fixtureCommitEnv = []string{
	"GIT_AUTHOR_DATE=2026-01-01T00:00:00 +0000",
	"GIT_COMMITTER_DATE=2026-01-01T00:00:00 +0000",
}

var (
	fixtureRepoOnce sync.Once
	fixtureRepoDir  string
	fixtureRepoErr  error
)

// fixtureRepo returns the shared template repository, seeding it once per test
// process. Callers get a private copy through setupTestRepo or setupTestRepoIn.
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

// seedFixtureRepo creates the template repository outside the test's TempDir
// so copies are cheap. It records the path before seeding so
// releaseFixtureRepo also removes a partial template.
func seedFixtureRepo() error {
	dir, err := os.MkdirTemp("", "steiner-delegation-repo-template")
	if err != nil {
		return fmt.Errorf("create template dir: %w", err)
	}
	fixtureRepoDir = dir
	if err := initRepoLikeSetupTestRepo(dir); err != nil {
		return fmt.Errorf("init template repo: %w", err)
	}
	return nil
}

// releaseFixtureRepo removes the template repository. TestMain calls it once
// the test run finishes.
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

// initRepoLikeSetupTestRepo builds the repository the delegation tests used to
// create per test: one commit holding initial.txt on git's default branch, with
// the test identity in .git/config.
func initRepoLikeSetupTestRepo(dir string) error {
	git := func(env []string, args ...string) error {
		_, stderr, err := runTestCommand(dir, env, append([]string{"git"}, args...)...)
		if err != nil {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr))
		}
		return nil
	}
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
		if err := git(nil, args...); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "initial.txt"), []byte("initial"), 0o644); err != nil {
		return fmt.Errorf("write initial file: %w", err)
	}
	if err := git(nil, "add", "initial.txt"); err != nil {
		return err
	}
	return git(fixtureCommitEnv, "commit", "-m", "initial commit")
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
		return copyFile(path, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, perm fs.FileMode) error {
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

// runTestCommand runs one command in workDir with host git configuration and
// prompts isolated from the test process environment, bounded by
// testCommandTimeout.
func runTestCommand(workDir string, extraEnv []string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), testCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = workDir
	cmd.Env = append(testGitEnv(), extraEnv...)
	var out, errOut strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// testGitEnv returns the ambient environment with git pointed away from host
// configuration files and terminal prompts.
func testGitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	)
}

// TestFixtureRepoCopyIsCleanAndSelfContained pins the shape setupTestRepo used
// to build per test, so a copy is interchangeable with a freshly initialised
// repository.
func TestFixtureRepoCopyIsCleanAndSelfContained(t *testing.T) {
	repo := setupTestRepo(t)

	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "status", "--porcelain")); out != "" {
		t.Fatalf("copied repo status = %q, want a clean tree", out)
	}
	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-list", "--count", "HEAD")); out != "1" {
		t.Fatalf("copied repo commit count = %q, want 1", out)
	}
	if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "config", "user.email")); out != "test@example.com" {
		t.Fatalf("copied repo user.email = %q, want test@example.com", out)
	}
	for key, want := range map[string]string{"maintenance.auto": "false", "gc.auto": "0"} {
		if out := strings.TrimSpace(runCmdOutput(t, repo, "git", "config", "--get", key)); out != want {
			t.Fatalf("copied repo %s = %q, want %q", key, out, want)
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

// Benchmarks expose the cost each strategy pays per test, including the tree
// delete a test's TempDir cleanup performs. Run on Windows with:
//
//	go test -run '^$' -bench RepoFixture -benchtime 5x ./internal/delegation

func BenchmarkRepoFixtureCurrent(b *testing.B) {
	parent := b.TempDir()
	for i := 0; i < b.N; i++ {
		dir := filepath.Join(parent, fmt.Sprintf("current-%d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := initRepoLikeSetupTestRepo(dir); err != nil {
			b.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRepoFixtureClone(b *testing.B) {
	template := fixtureRepo(b)
	parent := b.TempDir()
	for i := 0; i < b.N; i++ {
		dst := filepath.Join(parent, fmt.Sprintf("clone-%d", i))
		if _, stderr, err := runTestCommand(parent, nil, "git", "clone", "--no-hardlinks", template, dst); err != nil {
			b.Fatalf("clone template: %v: %s", err, stderr)
		}
		if err := os.RemoveAll(dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRepoFixtureCopy(b *testing.B) {
	template := fixtureRepo(b)
	parent := b.TempDir()
	for i := 0; i < b.N; i++ {
		dst := filepath.Join(parent, fmt.Sprintf("copy-%d", i))
		if err := os.MkdirAll(dst, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := copyTree(template, dst); err != nil {
			b.Fatal(err)
		}
		if err := os.RemoveAll(dst); err != nil {
			b.Fatal(err)
		}
	}
}
