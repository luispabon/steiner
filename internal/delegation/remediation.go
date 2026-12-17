package delegation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
)

// RemediationConfig configures an optional post-run commit-remediation hook.
// The generic SpawnDelegate orchestrates only; git behavior is injected via
// the function fields so SpawnDelegate stays agnostic of git.
type RemediationConfig struct {
	WorktreePath   string
	ExpectedBranch string
	// IsDirty returns the list of dirty/untracked paths in the worktree.
	IsDirty func(ctx context.Context) ([]string, error)
	// Head returns the current HEAD commit hash of the worktree.
	Head func(ctx context.Context) (string, error)
	// Committed reports whether the given initial dirty paths were all
	// committed between preHEAD and the current HEAD, leaving a clean tree.
	Committed func(ctx context.Context, preHEAD string, initialDirty []string) (bool, error)
}

type spawnOption func(*spawnOptions)

type spawnOptions struct {
	remediation *RemediationConfig
}

// WithRemediation opts SpawnDelegate into post-run commit remediation.
func WithRemediation(cfg *RemediationConfig) spawnOption {
	return func(o *spawnOptions) {
		o.remediation = cfg
	}
}

type remediationOutcome string

const (
	remediationNotAttempted remediationOutcome = "not_attempted"
	remediationAttempted    remediationOutcome = "attempted"
)

func applyRemediation(
	ctx context.Context,
	spec Spec,
	req agent.RunRequest,
	runner AgentRunner,
	state agent.RunState,
	runUsage TokenUsage,
	cfg *RemediationConfig,
	tc *traceCollector,
) (agent.RunState, TokenUsage, Result, remediationOutcome, error) {
	total := spec.PriorTokenUsage.Add(runUsage)
	result := buildResultWithTrace(spec.AgentID, state, spec.PriorTurnCount, tc, total)
	if cfg == nil {
		return state, runUsage, result, remediationNotAttempted, nil
	}

	if state.StopReason != agent.StopReasonComplete || result.Status != StatusComplete {
		dirty, err := cfg.IsDirty(ctx)
		if err != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("child worktree %s: could not verify the working tree is clean: %v", cfg.WorktreePath, err))
		} else if len(dirty) > 0 {
			result.Warnings = append(result.Warnings, dirtyWorktreeWarning(cfg.WorktreePath, dirty))
		}
		return state, runUsage, result, remediationNotAttempted, nil
	}

	dirty, err := cfg.IsDirty(ctx)
	if err != nil {
		originalOutput := result.Output
		checkErr := fmt.Errorf("check worktree cleanliness: %w", err)
		result = buildResultWithTrace(spec.AgentID, state, spec.PriorTurnCount, tc, spec.PriorTokenUsage.Add(runUsage))
		result.Status = StatusFailed
		result.Output = originalOutput
		result.Warnings = append(result.Warnings, fmt.Sprintf("child worktree %s: could not verify the working tree is clean: %v", cfg.WorktreePath, err))
		result.SessionResumable = false
		tc.add("remediation", "remediation failed", map[string]any{
			"verification_error": checkErr.Error(),
			"initial_dirty":      dirtyPathsForTrace(dirty),
		})
		return state, runUsage, result, remediationAttempted, checkErr
	}
	if len(dirty) == 0 {
		return state, runUsage, result, remediationNotAttempted, nil
	}

	preHEAD, err := cfg.Head(ctx)
	if err != nil {
		return failedRemediation(
			spec, state, runUsage, result.Output, cfg.WorktreePath, dirty, tc,
			fmt.Errorf("get pre-remediation HEAD: %w", err),
		)
	}

	originalOutput := result.Output
	remedReq := remediationContinuationRequest(req, state, spec, cfg, preHEAD, dirty)

	tc.add("remediation", "remediation attempted", map[string]any{
		"pre_head":        preHEAD,
		"initial_dirty":   dirtyPathsForTrace(dirty),
		"worktree_path":   cfg.WorktreePath,
		"expected_branch": cfg.ExpectedBranch,
	})
	remedState, remErr := runner.Run(ctx, remedReq)
	runUsage = runUsage.Add(tokenUsageOf(remedState))
	state = remedState
	tc.add("remediation", "remediation run complete", runStateFields(remErr, ctx.Err(), remedState))

	stillDirty, dirtyErr := cfg.IsDirty(ctx)
	committed, committedErr := cfg.Committed(ctx, preHEAD, dirty)
	succeeded := remErr == nil && dirtyErr == nil && committedErr == nil && len(stillDirty) == 0 && committed
	if succeeded {
		result = buildResultWithTrace(spec.AgentID, state, spec.PriorTurnCount, tc, spec.PriorTokenUsage.Add(runUsage))
		result.Output = originalOutput + "\n\n<remediation note: committed remaining changes; worktree left clean>"
		tc.add("remediation", "remediation succeeded", map[string]any{
			"pre_head":      preHEAD,
			"initial_dirty": dirtyPathsForTrace(dirty),
		})
		return state, runUsage, result, remediationAttempted, nil
	}

	verificationErr := remediationVerificationError(remErr, dirtyErr, committedErr, stillDirty, committed)
	failedStateResult := failedRemediationResult(spec, state, runUsage, originalOutput, cfg, tc, preHEAD, dirty, stillDirty, committed, verificationErr)
	return state, runUsage, failedStateResult, remediationAttempted, verificationErr
}

// remediationContinuationRequest builds the continuation request that asks the
// child to commit the remaining dirty paths and leave its worktree clean.
func remediationContinuationRequest(req agent.RunRequest, state agent.RunState, spec Spec, cfg *RemediationConfig, preHEAD string, dirty []string) agent.RunRequest {
	remediationMsg := fmt.Sprintf(`This delegation requires you to commit your changes and leave the worktree clean before reporting completion. Your worktree is still dirty. Please:
- Stage only your intended, in-scope changes (no blanket git add).
- Commit with a clear message describing what changed and why.
- Verify the working tree is clean: git status --porcelain must be empty.
Do not merge, rebase, or push. Do not switch branches.

Worktree root: %s
Branch: %s
Pre-remediation HEAD: %s
Uncommitted paths: %s`, cfg.WorktreePath, cfg.ExpectedBranch, preHEAD, strings.Join(dirty, ", "))
	remedReq := buildContinuationRequest(req, state.Conversation, state.LastMainRequest, remediationMsg, nil, state.TurnCount, spec.Limits)
	remedReq.Events = nil
	// req's TurnBudgetNotice is not meaningful for this separate remediation
	// run; drop it rather than surface stale budget information.
	remedReq.TurnBudgetNotice = nil
	return remedReq
}

// failedRemediationResult builds the failed result for a remediation run that
// did not commit the initial dirty paths or leave the worktree clean.
func failedRemediationResult(spec Spec, state agent.RunState, runUsage TokenUsage, originalOutput string, cfg *RemediationConfig, tc *traceCollector, preHEAD string, dirty, stillDirty []string, committed bool, verificationErr error) Result {
	failedStateResult := buildResultWithTrace(spec.AgentID, state, spec.PriorTurnCount, tc, spec.PriorTokenUsage.Add(runUsage))
	failedStateResult.Status = StatusFailed
	failedStateResult.Output = originalOutput
	// The kept output is the initial complete run's text, not the failed
	// remediation attempt's streamed partial, so it carries no interruption notice.
	failedStateResult.truncationNotice = ""
	failedStateResult.Warnings = append(failedStateResult.Warnings, dirtyWorktreeWarning(cfg.WorktreePath, dirty))
	failedStateResult.SessionResumable = false
	tc.add("remediation", "remediation failed", map[string]any{
		"pre_head":           preHEAD,
		"initial_dirty":      dirtyPathsForTrace(dirty),
		"still_dirty":        dirtyPathsForTrace(stillDirty),
		"committed":          committed,
		"verification_error": verificationErr.Error(),
	})
	return failedStateResult
}

func failedRemediation(
	spec Spec,
	state agent.RunState,
	runUsage TokenUsage,
	originalOutput string,
	worktreePath string,
	dirty []string,
	tc *traceCollector,
	err error,
) (agent.RunState, TokenUsage, Result, remediationOutcome, error) {
	result := buildResultWithTrace(spec.AgentID, state, spec.PriorTurnCount, tc, spec.PriorTokenUsage.Add(runUsage))
	result.Status = StatusFailed
	result.Output = originalOutput
	// The kept output is the initial complete run's text; drop any notice
	// derived from the state built here.
	result.truncationNotice = ""
	result.Warnings = append(result.Warnings, dirtyWorktreeWarning(worktreePath, dirty))
	result.SessionResumable = false
	tc.add("remediation", "remediation failed", map[string]any{
		"verification_error": err.Error(),
		"initial_dirty":      dirtyPathsForTrace(dirty),
	})
	return state, runUsage, result, remediationAttempted, err
}

func remediationVerificationError(runErr, dirtyErr, committedErr error, stillDirty []string, committed bool) error {
	var details []string
	if runErr != nil {
		details = append(details, "remediation run: "+runErr.Error())
	}
	if dirtyErr != nil {
		details = append(details, "worktree verification: "+dirtyErr.Error())
	}
	if committedErr != nil {
		details = append(details, "commit verification: "+committedErr.Error())
	}
	if len(stillDirty) > 0 {
		details = append(details, "still dirty: "+formatDirtyPaths(stillDirty))
	}
	if !committed {
		details = append(details, "initial changes were not committed")
	}
	if len(details) == 0 {
		return errors.New("remediation verification did not confirm a commit")
	}
	return errors.New(strings.Join(details, "; "))
}

func dirtyWorktreeWarning(worktreePath string, dirty []string) string {
	return fmt.Sprintf("child worktree %s is not clean; uncommitted changes: %s", worktreePath, formatDirtyPaths(dirty))
}

func formatDirtyPaths(paths []string) string {
	const maxPaths = 10
	if len(paths) <= maxPaths {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s, ...and %d more", strings.Join(paths[:maxPaths], ", "), len(paths)-maxPaths)
}

func dirtyPathsForTrace(paths []string) []string {
	if len(paths) <= 10 {
		return paths
	}
	return append(append([]string(nil), paths[:10]...), fmt.Sprintf("...and %d more", len(paths)-10))
}
