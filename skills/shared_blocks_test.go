package skills_test

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/skills"
)

// The blocks below are deliberately duplicated verbatim across bundled
// skills. This test fails if any copy drifts from the others. Each block
// declares which skills carry it — not every block is in all three.
const worktreeHandlingBlock = "### Worktree Handling\n" +
	"\n" +
	"Every `code` or `documentor` sub-agent runs in its own runtime-provisioned and runtime-verified git worktree on a `delegate/` branch under `.steiner/worktrees/`; you arrange nothing yourself.\n" +
	"\n" +
	"1. Read `worktree_path` from the arrived result — a project-relative path (e.g. `.steiner/worktrees/<process>/<branch>/<agent>`) and the sole worktree locator returned to you. The branch name and any dirty-tree warnings are host-only and not returned; if you need the branch name, read it from the worktree itself: `git -C <worktree-path> branch --show-current`.\n" +
	"2. `follow_up` results also carry `worktree_path` for the same agent, resolving to the same worktree as its initial result.\n" +
	"3. After reviewing a step's result, merge the returned branch into the feature branch first, then remove the worktree and delete the branch, in that order: `git worktree remove <worktree-path>`, then `git branch -D <branch-name>` (from step 1).\n"

const preCommitChecklistBlock = "### Pre-Commit Checklist\n" +
	"\n" +
	"Include this checklist verbatim in every delegated task that commits. The sub-agent must run all checks before `git commit`.\n" +
	"\n" +
	"1. `git branch --show-current` — must start with `delegate/`. If it shows the feature branch, STOP and report without committing.\n" +
	"2. `git status` — must show only files within the declared scope as modified. If unexpected files appear, STOP and report.\n"

// fixDelegationBulletsBlock is shared by the review and simplify fix loops
// only. The surrounding prose deliberately differs ("The review-fix delegated
// agent must:" vs "The fix delegated agent must:"), so the pinned span is the
// bullet list itself rather than the whole section.
const fixDelegationBulletsBlock = "- receive only the approved findings, fix plan, relevant files, constraints, and verification strategy; the orchestrator passes a review result through `context_from` only when the latest reviewer run is complete and already received, every finding in it is approved, and no reviewer follow-up came after it\n" +
	"- after any reviewer follow-up, receive a summary of the approved current findings in Context instead of that history through `context_from`\n" +
	"- use `documentor` for documentation-only fixes and `code` for code or mixed fixes\n" +
	"- run the pre-commit checklist before committing (see below)\n" +
	"- commit its changes on the runtime-provided `delegate/` branch\n" +
	"- avoid unrelated cleanup or scope expansion\n" +
	"- not merge, rebase, or clean up reviewer-owned git state\n"

func TestSharedBlocksAreByteIdenticalAcrossSkills(t *testing.T) {
	skillNames := []string{"implement", "review", "simplify"}

	blocks := []struct {
		name   string
		text   string
		skills []string
	}{
		{"worktree handling", worktreeHandlingBlock, skillNames},
		{"pre-commit checklist", preCommitChecklistBlock, skillNames},
		{"fix delegation bullets", fixDelegationBulletsBlock, []string{"review", "simplify"}},
	}

	loader := skill.Loader{BundledFS: skills.FS}
	contents := make(map[string]string, len(skillNames))
	for _, name := range skillNames {
		loaded, err := loader.Load(context.Background(), name)
		if err != nil {
			t.Fatalf("load skill %q: %v", name, err)
		}
		contents[name] = loaded.Content
	}

	for _, b := range blocks {
		t.Run(b.name, func(t *testing.T) {
			for _, name := range b.skills {
				count := strings.Count(contents[name], b.text)
				if count != 1 {
					t.Errorf("skills/%s/SKILL.md contains the %q block %d times, want exactly 1", name, b.name, count)
				}
			}
		})
	}
}

// TestSecurityAuditVerifierIsolation pins the clause that keeps verifier
// sub-agents from receiving finder reasoning through context_from.
func TestSecurityAuditVerifierIsolation(t *testing.T) {
	const isolationClause = "Never pass `context_from` when dispatching a verifier"

	loader := skill.Loader{BundledFS: skills.FS}
	loaded, err := loader.Load(context.Background(), "security-audit")
	if err != nil {
		t.Fatalf("load skill %q: %v", "security-audit", err)
	}
	if count := strings.Count(loaded.Content, isolationClause); count != 1 {
		t.Errorf("skills/security-audit/SKILL.md contains the verifier isolation clause %d times, want exactly 1", count)
	}
}
