package delegation

import (
	"context"
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

// wrapBorrowedExecute verifies the borrowed worktree is still present on its
// expected branch when the child starts executing, before any child work runs,
// and fingerprints the tree before and after the run. A vanished or moved
// source fails the run; there is no fallback to another root. The end capture
// and baseline store also run when the inner execute returns an error, so the
// next follow-up compares against a real end state.
func wrapBorrowedExecute(deps SpecializedToolDeps, spec Spec, inner func(context.Context) (tool.ExecutionResult, error)) func(context.Context) (tool.ExecutionResult, error) {
	return func(ctx context.Context) (tool.ExecutionResult, error) {
		borrowed := spec.WorktreeFrom
		if borrowed == nil {
			return inner(ctx)
		}
		// Preflight Git reads fail with the context error when ctx is cancelled,
		// so hand those cases to the inner cancellation path with only the
		// borrowed identity instead of reporting the source as failed.
		innerCancelled := func() (tool.ExecutionResult, error) {
			result, err := inner(ctx)
			return stampBorrowedWorktreeIdentity(result, borrowed, deps.WorkDir), err
		}
		if ctx.Err() != nil {
			return innerCancelled()
		}
		if err := verifyCodeWorktreeHost(ctx, borrowed.Path, borrowed.Branch, deps.HostGitOptions); err != nil {
			if ctx.Err() != nil {
				return innerCancelled()
			}
			err = fmt.Errorf("worktree_from: %s's worktree is missing or no longer on branch %s: %w", borrowed.SourceAgentID, borrowed.Branch, err)
			cleanupBorrowedStartFailure(deps, spec, err)
			return tool.ExecutionResult{}, tool.WithModelGuidance(err)
		}
		start, err := captureWorktreeFingerprintHost(ctx, borrowed.Path, deps.HostGitOptions)
		if err != nil {
			if ctx.Err() != nil {
				return innerCancelled()
			}
			err = fmt.Errorf("worktree_from: read %s's worktree: %w", borrowed.SourceAgentID, err)
			cleanupBorrowedStartFailure(deps, spec, err)
			return tool.ExecutionResult{}, tool.WithModelGuidance(err)
		}
		if ctx.Err() != nil {
			return innerCancelled()
		}
		result, runErr := inner(ctx)
		return finishBorrowedRun(ctx, deps, spec, borrowed, start, result), runErr
	}
}

// cleanupBorrowedStartFailure reports a start-time failure before any child
// work ran. A resumable child keeps its retained trace writer so a later
// follow_up can reactivate it; a failed fresh start drops the writer preflight
// registered.
func cleanupBorrowedStartFailure(deps SpecializedToolDeps, spec Spec, err error) {
	resumable := false
	if deps.SessionStore != nil {
		_, resumable = deps.SessionStore.Get(spec.AgentID)
	}
	if !resumable {
		deps.traceStore().removeAndClose(spec.AgentID)
	}
	emitDelegateFailed(deps.Events, spec, spec.AgentType, err.Error())
}

// finishBorrowedRun captures the borrowed worktree after the child ran and
// stamps the report and any tree-change warning onto the delegation Result.
// The end read is detached from the child's cancellation and bounded so a job
// cancelled after producing a Result still reports its end state. It runs on
// an inner error too and always publishes the baseline for follow-ups: a
// failed end read records an unknown baseline. A result that carries no Result
// value (an error return with no result) keeps its shape and only stores the
// baseline.
func finishBorrowedRun(ctx context.Context, deps SpecializedToolDeps, spec Spec, borrowed *BorrowedWorktree, start worktreeFingerprint, result tool.ExecutionResult) tool.ExecutionResult {
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeFromEndCaptureTimeout)
	defer cancel()
	fp, endErr := captureWorktreeFingerprintHost(endCtx, borrowed.Path, deps.HostGitOptions)
	var end *worktreeFingerprint
	if endErr == nil {
		end = &fp
	}
	if deps.SessionStore != nil {
		deps.SessionStore.SetWorktreeFromEnd(spec.AgentID, end)
	}
	dr, ok := result.Value.(Result)
	if !ok {
		return result
	}
	report := buildWorktreeFromReport(borrowed, deps.WorkDir, start, end, endErr)
	dr.worktreeFrom = report
	unhashed := 0
	if end != nil {
		unhashed = unhashedWorktreePathCount(start, *end)
	}
	if line := worktreeFromWarning(borrowed.SourceAgentID, report, endErr, unhashed); line != "" {
		if strings.TrimSpace(dr.Output) == "" {
			dr.Output = line
		} else {
			dr.Output += "\n" + line
		}
	}
	result.Value = dr
	return result
}

// buildWorktreeFromReport describes the revision a borrowed run examined, its
// starting dirty state, and the changes it left. A failed end read reports a
// changed tree with no paths so the parent inspects the worktree itself.
func buildWorktreeFromReport(b *BorrowedWorktree, parentWorkDir string, start worktreeFingerprint, end *worktreeFingerprint, endErr error) *agent.WorktreeFromReport {
	report := ackWorktreeFromReport(b, parentWorkDir)
	if report == nil {
		return nil
	}
	report.Revision = start.Head
	report.Dirty = len(start.Files) > 0
	if endErr != nil || end == nil {
		report.TreeChanged = true
		return report
	}
	headMoved, changed := diffWorktreeFingerprints(start, *end)
	report.TreeChanged = headMoved || len(changed) > 0
	if headMoved {
		report.EndRevision = end.Head
	}
	if len(changed) > worktreeFromReportPathLimit {
		report.ChangedPaths = changed[:worktreeFromReportPathLimit]
		report.ChangedPathsOmitted = len(changed) - worktreeFromReportPathLimit
	} else {
		report.ChangedPaths = changed
	}
	return report
}

// worktreeFromWarning renders the final output lines the parent model sees
// when a borrowed run's worktree differs between the start and end of the run,
// its end state could not be read, or part of the tree was not hashed. The
// warning names the source without attributing changes to this run, since
// concurrent borrowers share the tree. Result.Warnings is not projected to the
// provider.
func worktreeFromWarning(sourceID string, report *agent.WorktreeFromReport, endErr error, unhashedCount int) string {
	var lines []string
	if endErr != nil {
		lines = append(lines, fmt.Sprintf("Warning: %s's worktree could not be read at the end of this run: %v.", sourceID, endErr))
	} else if report != nil && report.TreeChanged {
		lines = append(lines, worktreeChangedWarning(sourceID, report))
	}
	if unhashedCount > 0 {
		lines = append(lines, fmt.Sprintf("Warning: %d paths exceeded the hash cap; changes to their contents were not checked.", unhashedCount))
	}
	return strings.Join(lines, "\n")
}

// worktreeChangedWarning describes an observed start-to-end tree difference.
// The wording attributes nothing to this run, since concurrent borrowers and
// out-of-band edits also write the worktree. The path count is omitted when
// only HEAD moved, and HEAD start to end is named when it did.
func worktreeChangedWarning(sourceID string, report *agent.WorktreeFromReport) string {
	var details []string
	if total := len(report.ChangedPaths) + report.ChangedPathsOmitted; total > 0 {
		count := fmt.Sprintf("%d paths", total)
		if total == 1 {
			count = "1 path"
		}
		if shown := formatCappedPathList(report.ChangedPaths, report.ChangedPathsOmitted); shown != "" {
			count += ": " + shown
		}
		details = append(details, count)
	}
	if report.EndRevision != "" {
		details = append(details, fmt.Sprintf("HEAD %s to %s", report.Revision, report.EndRevision))
	}
	if len(details) == 0 {
		return fmt.Sprintf("Warning: %s's worktree differs between the start and end of this run. Inspect it before merging.", sourceID)
	}
	return fmt.Sprintf("Warning: %s's worktree differs between the start and end of this run (%s). Inspect it before merging.", sourceID, strings.Join(details, "; "))
}

// ackWorktreeFromReport returns the borrowed-worktree identity an async ack
// echoes: only the source agent and its project-relative path, never a run
// report or owned path.
func ackWorktreeFromReport(b *BorrowedWorktree, parentWorkDir string) *agent.WorktreeFromReport {
	if b == nil {
		return nil
	}
	return &agent.WorktreeFromReport{
		AgentID: b.SourceAgentID,
		Path:    providerRelativeWorktreePath(parentWorkDir, b.Path),
	}
}

// stampBorrowedWorktreeIdentity sets the identity-only borrowed-worktree report
// on a Result produced before a borrowed child ran. It reads no worktree, so a
// cancelled child names its source and path without claiming revision or
// changes.
func stampBorrowedWorktreeIdentity(result tool.ExecutionResult, borrowed *BorrowedWorktree, parentWorkDir string) tool.ExecutionResult {
	report := ackWorktreeFromReport(borrowed, parentWorkDir)
	if report == nil {
		return result
	}
	dr, ok := result.Value.(Result)
	if !ok {
		return result
	}
	dr.worktreeFrom = report
	result.Value = dr
	return result
}
