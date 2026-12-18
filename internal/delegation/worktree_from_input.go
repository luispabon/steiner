package delegation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/tool"
)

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
	raw, present := input["worktree_from"]
	if !present || raw == nil {
		return "", nil
	}
	sourceID, ok := parseWorktreeFromValue(raw)
	if !ok {
		return "", worktreeFromShapeError(toolName)
	}
	return sourceID, nil
}

// parseWorktreeFromValue returns the trimmed source agent ID raw names, and
// whether raw names one. Anything but a non-blank string names none, so a
// display caller can reuse the backend's rule without its error text.
func parseWorktreeFromValue(raw any) (string, bool) {
	sourceID, _ := raw.(string)
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return "", false
	}
	return sourceID, true
}

// worktreeFromShapeError reports a malformed worktree_from value.
func worktreeFromShapeError(toolName string) error {
	return tool.WithModelGuidance(errors.New(toolName + ": worktree_from must be a sub-agent ID string"))
}

// resolveWorktreeFrom parses the optional worktree_from input and resolves a
// named source into the borrowed-worktree contract. Absent or null names no
// source; a named source requires an agent type that may borrow.
func resolveWorktreeFrom(ctx context.Context, deps SpecializedToolDeps, agentType AgentType, input map[string]any) (*BorrowedWorktree, error) {
	sourceID, err := parseWorktreeFrom(SubAgentToolName, input)
	if err != nil || sourceID == "" {
		return nil, err
	}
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
