package agent

import (
	"encoding/json"
	"errors"
)

// DelegationResultEnvelope is the provider-facing result of a delegated tool.
// Output is preserved exactly; the other fields are present only when useful.
type DelegationResultEnvelope struct {
	Output       string                  `json:"output"`
	Status       string                  `json:"status,omitempty"`
	Reason       string                  `json:"reason,omitempty"`
	Continuation *DelegationContinuation `json:"continuation,omitempty"`
	WorktreePath string                  `json:"worktree_path,omitempty"`
	WorktreeFrom *WorktreeFromReport     `json:"worktree_from,omitempty"`
}

// DelegationContinuation identifies a child session that can be resumed.
type DelegationContinuation struct {
	AgentID string `json:"agent_id"`
}

// WorktreeFromReport describes the borrowed worktree a borrower ran in: which
// agent lent it, where it is, and what the child changed there. It never
// grants ownership, so it carries no worktree_path to merge.
type WorktreeFromReport struct {
	// AgentID is the agent that owns the borrowed worktree.
	AgentID string `json:"agent_id"`
	// Path is the project-relative worktree path the borrower ran in.
	Path string `json:"path"`
	// Revision is the worktree HEAD when the borrower started.
	Revision string `json:"revision,omitempty"`
	// Dirty reports uncommitted changes present when the borrower started.
	Dirty bool `json:"dirty,omitempty"`
	// TreeChanged reports an observed difference between the worktree's start
	// and end captures. It is also set when the end capture fails, since the
	// end state is unknown. Concurrent borrowers share the tree, so the
	// difference is not attributed to this borrower.
	TreeChanged bool `json:"tree_changed,omitempty"`
	// EndRevision is the worktree HEAD when the borrower finished.
	EndRevision string `json:"end_revision,omitempty"`
	// ChangedPaths lists the paths that differ between the worktree's start and
	// end captures, bounded by the caller. No paths are reported when the end
	// capture fails, since none were observed.
	ChangedPaths []string `json:"changed_paths,omitempty"`
	// ChangedPathsOmitted is the count of changed paths left out of ChangedPaths.
	ChangedPathsOmitted int `json:"changed_paths_omitted,omitempty"`
}

// ToolResultProjector lets a result owner define its provider-facing projection.
type ToolResultProjector interface {
	ProjectToolResult() DelegationResultEnvelope
}

// ToolErrorProjector lets an error owner define its provider-facing projection.
type ToolErrorProjector interface {
	ProjectToolError() DelegationResultEnvelope
}

func projectedToolResult(value any) (string, bool) {
	projector, ok := value.(ToolResultProjector)
	if !ok {
		return "", false
	}
	data, err := json.Marshal(projector.ProjectToolResult())
	if err != nil {
		return "", false
	}
	return string(data), true
}

func projectedToolError(err error) (string, bool) {
	var projector ToolErrorProjector
	if !errors.As(err, &projector) {
		return "", false
	}
	data, marshalErr := json.Marshal(projector.ProjectToolError())
	if marshalErr != nil {
		return "", false
	}
	return string(data), true
}
