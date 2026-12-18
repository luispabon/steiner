package delegation

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

const (
	// worktreeFromReportPathLimit caps the paths carried in a run report and
	// named in its output warning.
	worktreeFromReportPathLimit = 20
	// worktreeFromEndCaptureTimeout bounds the end fingerprint read so a
	// cancelled child's produced Result still reports its end state.
	worktreeFromEndCaptureTimeout = 10 * time.Second
	// worktreeFromFollowUpNotePathLimit caps the changed paths named in the
	// follow-up advisory note.
	worktreeFromFollowUpNotePathLimit = 5
)

// BorrowedWorktree names another agent's worktree that a delegation uses
// instead of one it owns. Path is the absolute host path and Branch is the
// branch expected there; neither grants ownership of the worktree.
type BorrowedWorktree struct {
	// SourceAgentID is the agent that owns the worktree. It is the worktree's
	// identity: one worktree belongs to one owner.
	SourceAgentID string `json:"source_agent_id"`
	// Path is the absolute host path of the borrowed worktree.
	Path string `json:"path"`
	// Branch is the branch the borrowed worktree is expected to have checked out.
	Branch string `json:"branch"`
}

// bootstrapRoot is the working root a specialized child bootstraps with: a
// worktree it owns, or one borrowed from another agent. A borrowed root never
// grants ownership of the worktree.
type bootstrapRoot struct {
	owned    CodeWorktree
	borrowed *BorrowedWorktree
}

// workDir returns the root a child of agentType runs under. A borrowed path
// roots every borrower; an owned path applies only to worktree-isolated types.
// Otherwise the parent workDir is kept.
func (r bootstrapRoot) workDir(agentType AgentType, parentWorkDir string) string {
	if r.borrowed != nil {
		return r.borrowed.Path
	}
	if UsesWorktree(agentType) && r.owned.Path != "" {
		return r.owned.Path
	}
	return parentWorkDir
}

// prepareFollowUpBorrow revalidates the source of a borrowed-worktree session
// before a follow-up dispatches, without retargeting the stored request. It
// captures the current worktree fingerprint and prefixes message with a bounded
// change note against the fingerprint from the previous run. That note
// describes this handler-time snapshot; the borrowed Execute remains the
// authority on the revision the resumed run actually saw.
func prepareFollowUpBorrow(ctx context.Context, deps SubAgentHandlerDeps, session *ChildSession, message string) (string, error) {
	borrowed := session.Spec.WorktreeFrom
	if borrowed == nil {
		return message, nil
	}
	resolved, err := validateBorrowSource(ctx, SpecializedToolDeps{SubAgentHandlerDeps: deps}, borrowed.SourceAgentID)
	if err != nil {
		return "", err
	}
	if resolved.Path != borrowed.Path || resolved.Branch != borrowed.Branch {
		return "", tool.WithModelGuidance(fmt.Errorf(
			"follow_up: agent %q's borrowed worktree no longer matches the stored request (stored %q on branch %q, current %q on branch %q); dispatch a fresh sub_agent instead of resuming this one",
			borrowed.SourceAgentID, borrowed.Path, borrowed.Branch, resolved.Path, resolved.Branch))
	}
	current, err := captureWorktreeFingerprintHost(ctx, borrowed.Path, deps.HostGitOptions)
	if err != nil {
		return "", tool.WithModelGuidance(fmt.Errorf(
			"follow_up: read %s's borrowed worktree at %q: %w; re-check the source worktree before resuming, or dispatch a fresh sub_agent",
			borrowed.SourceAgentID, borrowed.Path, err))
	}
	return followUpWorktreeNote(message, borrowed.SourceAgentID, session.WorktreeFromEnd, current), nil
}

// followUpWorktreeNote prefixes message with a bounded note when the borrowed
// worktree differs from the prior run's end fingerprint. An unchanged tree or
// a missing prior fingerprint leaves message unchanged.
func followUpWorktreeNote(message, sourceID string, prior *worktreeFingerprint, current worktreeFingerprint) string {
	if prior == nil {
		return message
	}
	headMoved, changed := diffWorktreeFingerprints(*prior, current)
	if !headMoved && len(changed) == 0 {
		return message
	}
	var details []string
	if headMoved {
		details = append(details, fmt.Sprintf("HEAD %s -> %s", shortWorktreeSHA(prior.Head), shortWorktreeSHA(current.Head)))
	}
	if len(changed) > 0 {
		shown := min(len(changed), worktreeFromFollowUpNotePathLimit)
		clause := "changed: " + strings.Join(changed[:shown], ", ")
		if omitted := len(changed) - shown; omitted > 0 {
			clause += fmt.Sprintf(", +%d more", omitted)
		}
		details = append(details, clause)
	}
	note := fmt.Sprintf("Note: %s's worktree changed since your last run (%s). Re-check against the current tree.", sourceID, strings.Join(details, "; "))
	return note + "\n\n" + message
}

// shortWorktreeSHA renders up to seven characters of a revision, preserving a
// shorter value as-is.
func shortWorktreeSHA(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}

// wrapBorrowedExecute verifies the borrowed worktree is still present on its
// expected branch when the child starts executing, before any child work runs,
// and fingerprints the tree before and after the run. A vanished or moved
// source fails the run; there is no fallback to another root.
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
		if runErr != nil {
			return result, runErr
		}
		return finishBorrowedRun(ctx, deps, spec, borrowed, start, result), nil
	}
}

// cleanupBorrowedStartFailure reports a start-time failure before any child
// work ran. A resumable child keeps its retained trace writer so a later
// follow_up can reactivate it; a failed fresh start drops the writer preflight
// registered.
func cleanupBorrowedStartFailure(deps SpecializedToolDeps, spec Spec, err error) {
	if !hasStoredSession(deps.SessionStore, spec.AgentID) {
		deps.traceStore().removeAndClose(spec.AgentID)
	}
	emitDelegateFailed(deps.Events, spec, spec.AgentType, err.Error())
}

// hasStoredSession reports whether the child already has a resumable session,
// which means its trace writer is retained from an earlier run.
func hasStoredSession(store *SessionStore, agentID string) bool {
	if store == nil {
		return false
	}
	_, ok := store.Get(agentID)
	return ok
}

// finishBorrowedRun captures the borrowed worktree after the child ran and
// stamps the report and any tree-change warning onto the delegation Result.
// The end read is detached from the child's cancellation and bounded so a job
// cancelled after producing a Result still reports its end state. It also
// publishes the end fingerprint for follow-ups; a failed end read clears it.
func finishBorrowedRun(ctx context.Context, deps SpecializedToolDeps, spec Spec, borrowed *BorrowedWorktree, start worktreeFingerprint, result tool.ExecutionResult) tool.ExecutionResult {
	dr, ok := result.Value.(Result)
	if !ok {
		return result
	}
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
	report := &agent.WorktreeFromReport{
		AgentID:  b.SourceAgentID,
		Path:     providerRelativeWorktreePath(parentWorkDir, b.Path),
		Revision: start.Head,
		Dirty:    len(start.Files) > 0,
	}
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
// when a borrowed run changed its source worktree, its end state could not be
// read, or part of the tree was not hashed. The warning names the source
// without attributing changes to this run, since concurrent borrowers share
// the tree. Result.Warnings is not projected to the provider.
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

// worktreeChangedWarning describes an observed tree change. The path count is
// omitted when only HEAD moved, and HEAD start to end is named when it did.
func worktreeChangedWarning(sourceID string, report *agent.WorktreeFromReport) string {
	var details []string
	if total := len(report.ChangedPaths) + report.ChangedPathsOmitted; total > 0 {
		count := fmt.Sprintf("%d paths", total)
		if total == 1 {
			count = "1 path"
		}
		if shown := strings.Join(report.ChangedPaths, ", "); shown != "" {
			if report.ChangedPathsOmitted > 0 {
				shown += fmt.Sprintf(", +%d more", report.ChangedPathsOmitted)
			}
			count += ": " + shown
		}
		details = append(details, count)
	}
	if report.EndRevision != "" {
		details = append(details, fmt.Sprintf("HEAD %s to %s", report.Revision, report.EndRevision))
	}
	if len(details) == 0 {
		return fmt.Sprintf("Warning: %s's worktree changed during this run. Inspect it before merging.", sourceID)
	}
	return fmt.Sprintf("Warning: %s's worktree changed during this run (%s). Inspect it before merging.", sourceID, strings.Join(details, "; "))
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

// worktreeFromAgentTypes lists the agent types that may borrow another agent's
// worktree. Order is the order used in schema and error guidance.
var worktreeFromAgentTypes = []AgentType{
	AgentTypeExplore,
	AgentTypeEvaluate,
	AgentTypeReview,
	AgentTypeSanityCheck,
}

// acceptsWorktreeFrom reports whether agentType may run in a borrowed worktree.
func acceptsWorktreeFrom(agentType AgentType) bool {
	return slices.Contains(worktreeFromAgentTypes, agentType)
}

// worktreeFromTypeList renders the supported borrower types as a plain list.
func worktreeFromTypeList() string {
	names := make([]string, len(worktreeFromAgentTypes))
	for i, agentType := range worktreeFromAgentTypes {
		names[i] = string(agentType)
	}
	return strings.Join(names, ", ")
}

// worktreeFromAllowedTypesGuidance is the shared allowed-type guidance for
// worktree_from, derived from worktreeFromAgentTypes.
func worktreeFromAllowedTypesGuidance() string {
	return fmt.Sprintf("worktree_from is only supported for %s sub-agents; only a code or documentor agent whose result you received can lend its worktree", worktreeFromTypeList())
}

// worktreeFromTypeError returns the model guidance for an agent type that
// cannot borrow a worktree.
func worktreeFromTypeError(toolName string, agentType AgentType) error {
	return tool.WithModelGuidance(fmt.Errorf("%s: worktree_from is not supported for the %s sub-agent; %s", toolName, agentType, worktreeFromAllowedTypesGuidance()))
}

// worktreeFromSchema is the optional worktree_from property: the ID of a source
// agent whose delivered worktree this delegation borrows.
func worktreeFromSchema() map[string]any {
	return map[string]any{
		"type": "string",
		"description": fmt.Sprintf(
			"Optional ID of a code or documentor agent whose result you received. The supported types run with that worktree as project root: %s; source follow_up is rejected while the borrower runs or queues; the result reports revision and tree changes and has no worktree_path to merge.",
			worktreeFromTypeList()),
	}
}

// parseWorktreeFrom extracts the optional worktree_from input. Absent or null
// values borrow nothing; any present value must be a non-empty agent ID string.
func parseWorktreeFrom(toolName string, input map[string]any) (string, error) {
	raw, ok := input["worktree_from"]
	if !ok || raw == nil {
		return "", nil
	}
	sourceID, ok := raw.(string)
	if !ok {
		return "", tool.WithModelGuidance(fmt.Errorf("%s: worktree_from must be a sub-agent ID string", toolName))
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return "", tool.WithModelGuidance(fmt.Errorf("%s: worktree_from must be a sub-agent ID string", toolName))
	}
	return sourceID, nil
}

// resolveOptionalWorktreeFrom parses and resolves worktree_from only when the
// model supplied it, returning nil when the input does not name a source.
func resolveOptionalWorktreeFrom(ctx context.Context, deps SpecializedToolDeps, agentType AgentType, input map[string]any) (*BorrowedWorktree, error) {
	sourceID, err := parseWorktreeFrom(SubAgentToolName, input)
	if err != nil || sourceID == "" {
		return nil, err
	}
	return resolveWorktreeFrom(ctx, deps, agentType, sourceID)
}

// resolveWorktreeFrom validates that agentType may borrow and resolves sourceID
// into the borrowed worktree contract.
func resolveWorktreeFrom(ctx context.Context, deps SpecializedToolDeps, agentType AgentType, sourceID string) (*BorrowedWorktree, error) {
	if !acceptsWorktreeFrom(agentType) {
		return nil, worktreeFromTypeError(SubAgentToolName, agentType)
	}
	return validateBorrowSource(ctx, deps, sourceID)
}

// validateBorrowSource checks that sourceID is a delivered code or documentor
// agent owned by this conversation whose worktree is still usable, and returns
// its borrowed-worktree contract with a canonical path.
func validateBorrowSource(ctx context.Context, deps SpecializedToolDeps, sourceID string) (*BorrowedWorktree, error) {
	if deps.GroupScope == "" || deps.Supervisor == nil || !deps.Supervisor.ownsAgent(deps.GroupScope, sourceID) {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q is not an agent in this conversation (unknown, or owned by another conversation or process); only a code or documentor sub-agent whose result you received here can lend its worktree",
			sourceID))
	}
	if deps.Supervisor.IsPending(sourceID) {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q is still running, queued, or has a result you have not received yet; wait for its result before borrowing its worktree",
			sourceID))
	}
	if deps.SessionStore == nil {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q has no live session in this process; only a code or documentor agent whose result you received here can lend its worktree",
			sourceID))
	}
	session, ok := deps.SessionStore.Get(sourceID)
	if !ok {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q has no live session in this process (it may have been invalidated or predate a restart); a worktree can only be borrowed from a code or documentor agent whose result you received here",
			sourceID))
	}
	if !UsesWorktree(session.Spec.AgentType) {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q is a %s sub-agent; only code or documentor sub-agents own a worktree to lend",
			sourceID, session.Spec.AgentType))
	}
	remediation := session.Remediation
	if remediation == nil || strings.TrimSpace(remediation.WorktreePath) == "" {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q has no owned worktree; only a code or documentor sub-agent with a provisioned worktree can lend one",
			sourceID))
	}
	if strings.TrimSpace(remediation.ExpectedBranch) == "" {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q's worktree at %q has no expected branch; borrow from an agent whose worktree still matches its branch",
			sourceID, remediation.WorktreePath))
	}
	hostPath, err := worktreeRoot(remediation.WorktreePath)
	if err != nil {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: resolve agent %q's worktree at %q: %w; borrow from an agent whose worktree still matches its branch",
			sourceID, remediation.WorktreePath, err))
	}
	if err := verifyCodeWorktreeHost(ctx, hostPath, remediation.ExpectedBranch, deps.HostGitOptions); err != nil {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"worktree_from: agent %q's worktree at %q is no longer usable on expected branch %q (%w); borrow from an agent whose worktree still matches its branch",
			sourceID, remediation.WorktreePath, remediation.ExpectedBranch, err))
	}
	return &BorrowedWorktree{
		SourceAgentID: sourceID,
		Path:          hostPath,
		Branch:        remediation.ExpectedBranch,
	}, nil
}
