package oneshot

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

	"github.com/luispabon/steiner/internal/fsatomic"
)

// testGitTimeout bounds every git command the oneshot tests run, so a hung git
// cannot stall the package.
const testGitTimeout = 60 * time.Second

// shortenRenameRetries removes the Windows rename retry budget for a test that
// induces a failed atomic write, so the failure returns at once instead of
// waiting out the real budget on every blocked write.
func shortenRenameRetries(t *testing.T) {
	t.Helper()
	t.Cleanup(fsatomic.SetRenameRetryBudgetForTest(0))
}

// fixtureGitDates pins the template commits' dates so every test process seeds
// a byte-identical repository.
var fixtureGitDates = []string{
	"GIT_AUTHOR_DATE=2026-01-01T00:00:00 +0000",
	"GIT_COMMITTER_DATE=2026-01-01T00:00:00 +0000",
}

// gitTemplates holds the seeded templates: base/local is the setupLocalGitRepo
// repository, base/remote/project is that repository with origin pushed, and
// base/remote/origin.git is the bare remote it pushed to.
var gitTemplates struct {
	once sync.Once
	base string
	err  error
}

// fixtureProvisionIdentity is the run the shared provisioned template is built
// for. provisionFixtureWorktree rewrites the copied metadata for the caller's
// identity, so tests keep their own run ids and branch names.
var fixtureProvisionIdentity = RunIdentity{ID: "fixture0", Slug: "fixture"}

// provisionedTemplate holds a worktree provisioned once per test process and
// split into the pieces a fixture copies: the repository with the fixture
// branch, the checkout itself, and the worktree admin directory. Copying them
// replaces a worktree add plus prune, branch and common-dir lookups, which cost
// far more than a directory copy on Windows.
var provisionedTemplate struct {
	once       sync.Once
	base       string
	startPoint string
	err        error
}

// TestMain removes the seeded git templates once the package's tests finish.
func TestMain(m *testing.M) {
	code := m.Run()
	if err := releaseGitTemplates(); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}

// gitTemplateBase returns the template root, seeding it once per test process.
// Callers copy a template per test instead of building a repository with git.
func gitTemplateBase(tb testing.TB) string {
	tb.Helper()
	gitTemplates.once.Do(func() { gitTemplates.err = seedGitTemplates() })
	if gitTemplates.err != nil {
		tb.Fatalf("seed git fixture templates: %v", gitTemplates.err)
	}
	return gitTemplates.base
}

// seedGitTemplates builds the templates outside any test's TempDir so copies
// are cheap. It records the root before seeding so releaseGitTemplates also
// removes a partial template.
func seedGitTemplates() error {
	base, err := os.MkdirTemp("", "steiner-oneshot-git-templates")
	if err != nil {
		return fmt.Errorf("create template dir: %w", err)
	}
	gitTemplates.base = base

	local := filepath.Join(base, "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		return fmt.Errorf("create local template dir: %w", err)
	}
	if err := initOneshotTestRepo(local); err != nil {
		return fmt.Errorf("init local template repo: %w", err)
	}

	project := filepath.Join(base, "remote", "project")
	bare := filepath.Join(base, "remote", "origin.git")
	for _, dir := range []string{project, bare} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create remote template dir %q: %w", dir, err)
		}
	}
	if err := initOneshotTestRepo(project); err != nil {
		return fmt.Errorf("init remote project template: %w", err)
	}
	// Pinning the bare HEAD at main keeps the template independent of the host's
	// init.defaultBranch.
	if err := initTemplateGitDir(bare, "--bare", "-b", "main"); err != nil {
		return err
	}
	trimTemplateHooks(bare)
	if err := runGitIn(project, nil, "remote", "add", "origin", bare); err != nil {
		return err
	}
	return runGitIn(project, fixtureGitDates, "push", "-u", "origin", "main")
}

// trimTemplateHooks drops the sample hooks git init writes. Every fixture copy
// pays for each template file, and no test runs a hook.
func trimTemplateHooks(gitDir string) {
	_ = os.RemoveAll(filepath.Join(gitDir, "hooks"))
}

// releaseGitTemplates removes the templates. TestMain calls it once the test
// run finishes.
func releaseGitTemplates() error {
	for _, dir := range []string{gitTemplates.base, provisionedTemplate.base} {
		if dir == "" {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove git fixture templates: %w", err)
		}
	}
	gitTemplates.base = ""
	provisionedTemplate.base = ""
	return nil
}

// provisionedFixtureBase returns the provisioned template root and the commit
// its worktree starts from, seeding it once per test process.
func provisionedFixtureBase(tb testing.TB) (base, startPoint string) {
	tb.Helper()
	gitTemplateBase(tb)
	provisionedTemplate.once.Do(func() { provisionedTemplate.err = seedProvisionedTemplate() })
	if provisionedTemplate.err != nil {
		tb.Fatalf("seed provisioned git fixture: %v", provisionedTemplate.err)
	}
	return provisionedTemplate.base, provisionedTemplate.startPoint
}

// seedProvisionedTemplate provisions one worktree with git and splits it into
// copyable pieces. The template keeps the fixture branch but no live worktree.
func seedProvisionedTemplate() error {
	base, err := os.MkdirTemp("", "steiner-oneshot-provisioned-template")
	if err != nil {
		return fmt.Errorf("create provisioned template dir: %w", err)
	}
	provisionedTemplate.base = base

	project := filepath.Join(base, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		return fmt.Errorf("create project template dir: %w", err)
	}
	if err := copyTree(filepath.Join(gitTemplates.base, "remote", "project"), project); err != nil {
		return fmt.Errorf("copy project template: %w", err)
	}
	bare := filepath.Join(base, "origin.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		return fmt.Errorf("create bare template dir: %w", err)
	}
	if err := copyTree(filepath.Join(gitTemplates.base, "remote", "origin.git"), bare); err != nil {
		return fmt.Errorf("copy bare template: %w", err)
	}
	if err := setOriginURL(project, filepath.Join(gitTemplates.base, "remote", "origin.git"), bare); err != nil {
		return fmt.Errorf("point template origin at its bare copy: %w", err)
	}
	worktree, err := ProvisionWorktree(context.Background(), project, fixtureProvisionIdentity)
	if err != nil {
		return fmt.Errorf("provision template worktree: %w", err)
	}
	provisionedTemplate.startPoint = worktree.StartPoint

	admin := filepath.Join(project, ".git", "worktrees", "oneshot-"+fixtureProvisionIdentity.ID)
	worktreeTemplate := filepath.Join(base, "worktree")
	if err := os.MkdirAll(worktreeTemplate, 0o755); err != nil {
		return fmt.Errorf("create worktree template dir: %w", err)
	}
	if err := copyTree(worktree.Path, worktreeTemplate); err != nil {
		return fmt.Errorf("copy template worktree: %w", err)
	}
	adminTemplate := filepath.Join(base, "admin")
	if err := os.MkdirAll(adminTemplate, 0o755); err != nil {
		return fmt.Errorf("create worktree admin template dir: %w", err)
	}
	if err := copyTree(admin, adminTemplate); err != nil {
		return fmt.Errorf("copy template worktree admin dir: %w", err)
	}
	// Every fixture starts from the same provisioned state, so the live worktree
	// and its admin dir are dropped from the template itself.
	if err := os.RemoveAll(worktree.Path); err != nil {
		return fmt.Errorf("remove template worktree: %w", err)
	}
	if err := os.RemoveAll(admin); err != nil {
		return fmt.Errorf("remove template worktree admin dir: %w", err)
	}
	return nil
}

// provisionFixtureWorktree installs the seeded provisioned worktree into
// projectRoot for identity without running git. Only the branch name and the
// absolute gitdir pointers differ from the template, so they are rewritten.
func provisionFixtureWorktree(t *testing.T, projectRoot string, identity RunIdentity) Worktree {
	t.Helper()

	tpl, startPoint := provisionedFixtureBase(t)
	worktreePath := identity.WorktreePath(projectRoot)
	adminDir := filepath.Join(projectRoot, ".git", "worktrees", "oneshot-"+identity.ID)
	copyGitTemplate(t, filepath.Join(tpl, "worktree"), worktreePath)
	copyGitTemplate(t, filepath.Join(tpl, "admin"), adminDir)

	branch := identity.BranchName()
	writeFixtureFile(t, filepath.Join(projectRoot, ".git", "refs", "heads", branch), startPoint+"\n")
	writeFixtureFile(t, filepath.Join(adminDir, "HEAD"), "ref: refs/heads/"+branch+"\n")
	writeFixtureFile(t, filepath.Join(worktreePath, ".git"), "gitdir: "+filepath.ToSlash(adminDir)+"\n")
	writeFixtureFile(t, filepath.Join(adminDir, "gitdir"), filepath.ToSlash(worktreePath)+"\n")
	// The copied reflogs and ORIG_HEAD name the template branch, so they are
	// dropped rather than rewritten.
	for _, path := range []string{filepath.Join(adminDir, "logs"), filepath.Join(adminDir, "ORIG_HEAD")} {
		if err := os.RemoveAll(path); err != nil {
			t.Fatalf("remove copied worktree metadata %q: %v", path, err)
		}
	}

	return Worktree{Path: worktreePath, BranchName: branch, StartPoint: startPoint}
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create fixture dir %q: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture file %q: %v", path, err)
	}
}

// setOriginURL points projectRoot's origin at bare. The repository config holds
// the template's remote URL verbatim, so rewriting that one value skips a git
// subprocess per fixture; a config that does not name the template remote fails
// the fixture instead of silently keeping the wrong origin.
func setOriginURL(projectRoot, from, to string) error {
	configPath := filepath.Join(projectRoot, ".git", "config")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read fixture config: %w", err)
	}
	updated := strings.Replace(string(data), gitConfigPath(from), gitConfigPath(to), 1)
	if updated == string(data) {
		return fmt.Errorf("fixture config %q does not name %q", configPath, from)
	}
	if err := os.WriteFile(configPath, []byte(updated), 0o644); err != nil {
		return fmt.Errorf("write fixture config: %w", err)
	}
	return nil
}

// gitConfigPath renders path as git writes it in a config value, with backslashes
// escaped.
func gitConfigPath(path string) string {
	return strings.ReplaceAll(path, `\`, `\\`)
}

// initTemplateGitDir runs git init in dir and turns off git's detached auto
// maintenance, which creates and removes objects/maintenance.lock while tests
// copy the template.
func initTemplateGitDir(dir string, initArgs ...string) error {
	if err := runGitIn(dir, nil, append([]string{"init"}, initArgs...)...); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"config", "maintenance.auto", "false"},
		{"config", "gc.auto", "0"},
	} {
		if err := runGitIn(dir, nil, args...); err != nil {
			return err
		}
	}
	return nil
}

// initOneshotTestRepo builds the repository setupLocalGitRepo used to create
// per test: one commit holding README.md on branch main, with the test identity
// in .git/config.
func initOneshotTestRepo(dir string) error {
	if err := initTemplateGitDir(dir, "-b", "main"); err != nil {
		return err
	}
	config := [][]string{
		{"config", "user.name", "Steiner Test"},
		{"config", "user.email", "steiner@example.com"},
		// Isolate the template from user-level signing config, which would spawn a
		// signer on every test commit and push.
		{"config", "commit.gpgsign", "false"},
		{"config", "push.gpgSign", "false"},
	}
	for _, args := range config {
		if err := runGitIn(dir, nil, args...); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("base\n"), 0o644); err != nil {
		return fmt.Errorf("write README: %w", err)
	}
	if err := runGitIn(dir, nil, "add", "README.md"); err != nil {
		return err
	}
	if err := runGitIn(dir, fixtureGitDates, "commit", "-m", "initial"); err != nil {
		return err
	}
	trimTemplateHooks(filepath.Join(dir, ".git"))
	return nil
}

// copyGitTemplate copies the template repository at src into dst, which must be
// absent or empty, so the copy owns its .git directory outright.
func copyGitTemplate(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(dst)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		t.Fatalf("read fixture destination %q: %v", dst, err)
	case len(entries) != 0:
		t.Fatalf("fixture destination %q is not empty", dst)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("create fixture destination %q: %v", dst, err)
	}
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("copy git template %q into %q: %v", src, dst, err)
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

// runGitIn runs git in dir and wraps a failure with the command and its
// stderr.
func runGitIn(dir string, extraEnv []string, args ...string) error {
	_, stderr, err := execTestGit(dir, extraEnv, args...)
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr))
	}
	return nil
}

// execTestGit runs one git command in workDir with host git configuration and
// terminal prompts isolated from the test process environment, bounded by
// testGitTimeout.
func execTestGit(workDir string, extraEnv []string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), testGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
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

func TestGitTemplateCopiesAreIndependent(t *testing.T) {
	base := gitTemplateBase(t)
	first := t.TempDir()
	copyGitTemplate(t, filepath.Join(base, "local"), first)
	second := t.TempDir()
	copyGitTemplate(t, filepath.Join(base, "local"), second)

	// A copy must not spawn git's detached auto maintenance either, so the update
	// belongs in the template config rather than on one git command.
	for _, dir := range []string{second, filepath.Join(base, "remote", "project"), filepath.Join(base, "remote", "origin.git")} {
		for _, want := range []struct{ key, value string }{
			{"maintenance.auto", "false"},
			{"gc.auto", "0"},
		} {
			if got := strings.TrimSpace(mustGitOutput(t, dir, "config", "--get", want.key)); got != want.value {
				t.Fatalf("template copy %q %s = %q, want %q", dir, want.key, got, want.value)
			}
		}
	}

	templateHead := strings.TrimSpace(mustGitOutput(t, second, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(first, "extra.txt"), []byte("extra\n"), 0o644); err != nil {
		t.Fatalf("write extra file: %v", err)
	}
	runGitTest(t, first, "add", "extra.txt")
	runGitTest(t, first, "commit", "-m", "extra")

	if got := strings.TrimSpace(mustGitOutput(t, first, "rev-parse", "HEAD")); got == templateHead {
		t.Fatalf("commit in the first copy left HEAD at the template commit %q", got)
	}
	if got := strings.TrimSpace(mustGitOutput(t, second, "rev-parse", "HEAD")); got != templateHead {
		t.Fatalf("second copy HEAD = %q after a commit in the first, want %q", got, templateHead)
	}
	if _, err := os.Stat(filepath.Join(second, "extra.txt")); !os.IsNotExist(err) {
		t.Fatalf("extra.txt leaked into the second copy: %v", err)
	}
}

func TestSetupGitRepoScopesRemotePerTest(t *testing.T) {
	first := setupGitRepo(t)
	if got, want := strings.TrimSpace(mustGitOutput(t, first, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")), "origin/main"; got != want {
		t.Fatalf("upstream = %q, want %q", got, want)
	}
	if got, want := strings.TrimSpace(mustGitOutput(t, first, "status", "-sb")), "## main...origin/main"; got != want {
		t.Fatalf("status = %q, want %q", got, want)
	}

	second := setupGitRepo(t)
	originMain := func(dir string) string {
		return strings.TrimSpace(mustGitOutput(t, dir, "rev-parse", "origin/main"))
	}
	before := originMain(second)
	if err := os.WriteFile(filepath.Join(second, "pushed.txt"), []byte("pushed\n"), 0o644); err != nil {
		t.Fatalf("write pushed file: %v", err)
	}
	runGitTest(t, second, "add", "pushed.txt")
	runGitTest(t, second, "commit", "-m", "pushed")
	runGitTest(t, second, "push", "origin", "main")

	if got := originMain(second); got == before {
		t.Fatalf("push left the second origin/main at the template commit %q", got)
	}
	if got := originMain(first); got != before {
		t.Fatalf("first repo origin/main = %q after a push in the second, want %q", got, before)
	}
}
