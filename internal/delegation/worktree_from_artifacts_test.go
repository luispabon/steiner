//go:build unix || windows

package delegation

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// TestWorktreeFromBashArtifactSavesUnderParentRoot proves a borrowed-worktree
// child inherits the parent's builtin bash registry, so an over-limit bash
// result is saved under the parent root while the borrowed source worktree
// stays untouched. The child executor is rooted at the borrowed worktree and
// must not redirect the host-side artifact there.
func TestWorktreeFromBashArtifactSavesUnderParentRoot(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not available: %v", err)
	}

	repo := setupTestRepo(t)
	source := plantWorktree(t, repo, "src")
	borrowed := &BorrowedWorktree{SourceAgentID: "src", Path: canonicalWorktreePath(source.Path), Branch: source.Branch}

	policy := tool.NewPathPolicy(repo, config.PathsConfig{})
	registry := tool.NewRegistry(builtin.NewBashTool(builtin.Env{WorkDir: repo, PathPolicy: &policy}))
	deps := SubAgentHandlerDeps{
		ParentReg:   registry,
		SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
		Events:      evt.NoopSink{},
		WorkDir:     repo,
		Provider:    stubProvider{},
		Sandbox:     tool.Unsandboxed{},
	}
	handlerDeps, override := specializedBootstrapDeps(
		AgentTypeExplore,
		SpecializedToolDeps{SubAgentHandlerDeps: deps},
		stubProvider{},
		provider.ResolvedModel{},
		[]string{"bash"},
		bootstrapRoot{borrowed: borrowed},
	)
	spec := Spec{Task: "run a command with over-limit output", AgentID: "artifact-borrower"}
	req, _, err := BuildChildRun(context.Background(), handlerDeps, override, spec)
	if err != nil {
		t.Fatalf("BuildChildRun() error = %v", err)
	}
	if got := req.Prompt.ProjectRoot; got != borrowed.Path {
		t.Fatalf("child prompt project root = %q, want borrowed %q", got, borrowed.Path)
	}
	if got := execWorkDirOf(t, req); got != borrowed.Path {
		t.Fatalf("child executor workdir = %q, want borrowed %q", got, borrowed.Path)
	}

	before := runCmdOutput(t, source.Path, "git", "status", "--porcelain", "--ignored")

	// Over the 12288-byte inline preview limit, so bash saves the full output.
	const command = `for i in {1..600}; do printf 'line %d 0123456789012345678901234567890123456789\n' "$i"; done`
	value, err := req.Executor.Execute(context.Background(), "bash", "", map[string]any{"command": command})
	if err != nil {
		t.Fatalf("Execute(bash) error = %v", err)
	}
	result, ok := value.(*builtin.BashResult)
	if !ok {
		t.Fatalf("bash execution result = %T, want *builtin.BashResult", value)
	}
	if result.ExitCode != 0 {
		t.Fatalf("bash exit code = %d, want 0 (message %q)", result.ExitCode, result.Message)
	}
	if result.ArtifactStatus != "complete" {
		t.Fatalf("bash artifact status = %q, want complete (message %q)", result.ArtifactStatus, result.Message)
	}
	if result.FilePath == "" {
		t.Fatalf("bash result has no artifact path: %+v", result)
	}
	if !strings.HasPrefix(result.FilePath, ".steiner/tmp/bash-output/") {
		t.Errorf("artifact path = %q, want under .steiner/tmp/bash-output", result.FilePath)
	}

	rel := filepath.FromSlash(result.FilePath)
	artifact := filepath.Join(repo, rel)
	info, err := os.Stat(artifact)
	if err != nil {
		t.Fatalf("artifact %q missing under parent root %q: %v", result.FilePath, repo, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		t.Errorf("artifact %q mode = %v size = %d, want a non-empty regular file", artifact, info.Mode(), info.Size())
	}
	if _, err := os.Stat(filepath.Join(borrowed.Path, rel)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("artifact %q exists under borrowed root %q: err = %v", result.FilePath, borrowed.Path, err)
	}

	after := runCmdOutput(t, source.Path, "git", "status", "--porcelain", "--ignored")
	if after != before {
		t.Errorf("borrowed worktree status changed after child bash artifact:\nbefore: %q\nafter:  %q", before, after)
	}
}
