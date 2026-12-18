package delegation

import (
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/provider"
)

// Status represents the lifecycle state of a delegation.
type Status string

const (
	// StatusPending indicates the delegation has been created but not started.
	StatusPending Status = "pending"
	// StatusRunning indicates the child agent is actively executing.
	StatusRunning Status = "running"
	// StatusComplete indicates the child agent finished successfully. It is the
	// ledger's complete vocabulary, so derivation keeps the persisted record
	// status equal to the completion status it copies.
	StatusComplete Status = Status(agent.SubAgentOutputComplete)
	// StatusPartial indicates the child stopped due to a resource budget (turn or
	// token limit) rather than completing its task. The result may be incomplete.
	StatusPartial Status = "partial"
	// StatusFailed indicates the child agent terminated with an error.
	StatusFailed Status = "failed"
	// StatusCancelled indicates the delegation was cancelled before completion.
	StatusCancelled Status = "cancelled"
)

// Spec defines what the parent sends to the child agent.
type Spec struct {
	// Task is the required task description.
	Task string `json:"task"`

	// Objective is the raw brief objective, kept for sub-agent output records.
	// Internal bookkeeping only, not part of the wire contract; Task holds the
	// assembled content the child receives.
	Objective string `json:"-"`

	// Context is optional additional context for the child.
	Context string `json:"context,omitempty"`

	// InheritedContext is the rendered context_from section that
	// buildChildPrompt appends after the child's task message. Internal
	// bookkeeping only: the host keeps Task as the child's task and the section
	// reaches the model only inside the child's first message.
	InheritedContext string `json:"-"`

	// SystemPrompt is an optional override of the system prompt.
	SystemPrompt string `json:"system_prompt,omitempty"`

	// SystemSuffix is appended after the shared system preamble; it does not replace it.
	SystemSuffix string `json:"system_suffix,omitempty"`

	// Images are optional image blocks to include in the first child message.
	Images []provider.ImageBlock `json:"images,omitempty"`

	// Limits define resource constraints for the child execution.
	Limits Limits `json:"limits"`

	// AgentID is a unique identifier for this delegation.
	AgentID string `json:"agent_id"`

	// AgentType identifies the specialized child type for this delegation.
	AgentType AgentType `json:"agent_type"`

	// WorktreeFrom names another agent's worktree this delegation borrows
	// instead of provisioning its own.
	WorktreeFrom *BorrowedWorktree `json:"worktree_from,omitempty"`

	// PriorTokenUsage carries the child agent's cumulative input, cache, and output
	// tokens from runs before this spawn and prior follow-ups. The
	// follow_up handler seeds it from the stored ChildSession so reported token
	// figures describe the agent's whole life rather than a single run.
	// Zero for a fresh spawn.
	PriorTokenUsage TokenUsage `json:"-"`
	// PriorTurnCount is the highest turn stamped in the child's conversation
	// before this run. The follow_up handler seeds it so result attribution
	// ignores earlier runs, whose answers must not be reported as this run's
	// output. Zero for a fresh spawn. Internal bookkeeping only.
	PriorTurnCount int `json:"-"`
	// ParentCallID is the ID of the tool call that triggered this delegation,
	// threaded through from tool.ExecutionCallIDKey{} in the handler's context.
	// Used by the TUI to bind this delegation's display box without relying on
	// event-arrival order. Internal bookkeeping only, not part of the wire contract.
	ParentCallID string `json:"-"`
	// BatchID is the tool batch that issued this delegation call; with
	// ParentCallID it identifies the delegation occurrence. Set by the handlers
	// from the handler context, never persisted. Internal bookkeeping only.
	BatchID string `json:"-"`

	// RunMessage is the exact follow_up message that starts this run; empty for
	// an initial delegation. The child's run history records it once the run
	// starts. Internal bookkeeping only, not part of the wire contract.
	RunMessage string `json:"-"`
	// RunContextFrom lists the agent IDs this call referenced through
	// context_from, in listed order, for the child's run history. Internal
	// bookkeeping only, not part of the wire contract.
	RunContextFrom []string `json:"-"`

	// inherited carries this dispatch's context_from cursor bookkeeping: the
	// recipient's cursor at preparation, what InheritedContext delivered, and
	// how many copies of the section its base conversation held. The save paths
	// store the union when the section survives in the returned conversation.
	// Internal and transient: it never leaves the process.
	inherited inheritedDispatch

	// AdvisorBudget is the effective per-child advisor budget for this
	// delegation, zero if advisor is unavailable to this child. Set by the
	// specialized/follow_up handlers before SpawnDelegate runs so SpawnDelegate
	// can stamp it onto Result before the completion/failed event is emitted.
	AdvisorBudget int `json:"-"`
}

// Result defines what the child returns to the parent.
type Result struct {
	// AgentID matches the request.
	AgentID string `json:"agent_id"`

	// Status indicates the final state of the child.
	Status Status `json:"status"`

	// Output is the child's final answer or result.
	Output string `json:"output"`

	// Reason holds the failure or cancellation explanation surfaced to the
	// parent model in the compact envelope's reason field. Empty for a complete
	// delegate.
	Reason string `json:"reason,omitempty"`

	// TurnCount is the number of turns the child executed.
	TurnCount int `json:"turn_count"`

	// TokenCount is output/completion tokens used by the child, cumulative across
	// remediation and retained-summary runs, and prior follow-ups.
	TokenCount int `json:"token_count"`

	// InputTokens is the total uncached prompt tokens used by the child.
	InputTokens int `json:"input_tokens,omitempty"`

	// CacheReadTokens is the total cache-read tokens used by the child.
	CacheReadTokens int `json:"cache_read_tokens,omitempty"`

	// CacheCreateTokens is the total cache-create tokens used by the child.
	CacheCreateTokens int `json:"cache_create_tokens,omitempty"`

	// CacheReportedInputTokens is the prompt-side input total (uncached plus
	// cache read plus cache create) over the calls whose provider reported cache
	// data. Zero means none did, so a cache hit rate is not defined.
	CacheReportedInputTokens int `json:"cache_reported_input_tokens,omitempty"`

	// StopReason carries the raw stop reason string when Status is StatusPartial.
	// It distinguishes budget exhaustion cause (e.g. "max_turns", "max_tokens").
	StopReason string `json:"stop_reason,omitempty"`

	// ToolCallCount is the number of tool calls the child executed across all turns.
	ToolCallCount int `json:"tool_call_count"`

	// AdvisorBudget is the effective per-child advisor budget for this delegation,
	// zero if advisor was never available to this child.
	AdvisorBudget int `json:"advisor_budget,omitempty"`

	// AdvisorUses is the number of successful advisor calls made by the child.
	AdvisorUses int `json:"advisor_uses,omitempty"`

	// AdvisorDenied is the number of advisor calls the child attempted after
	// the budget was exhausted.
	AdvisorDenied int `json:"advisor_denied,omitempty"`

	// FollowUpCount is the number of successful follow-up turns resumed for this child.
	FollowUpCount int `json:"follow_up_count,omitempty"`

	// SessionResumable indicates the child session is still in the session store
	// and can be resumed with follow_up using the same AgentID. True for follow-up
	// results after the session was successfully saved, and for delegate results
	// when the parent should expect the session to remain warm. False when the
	// session was not preserved (e.g. the initial delegate failed before the
	// session could be saved, or the follow-up call returned no such session).
	//
	// Set by buildResultInternal for any StopReasonCancelled mapping, and by
	// failedDelegateExecution for StatusCancelled outcomes. Both paths assume
	// SpawnDelegate's session-save contract: the caller persists the session on
	// the err==nil return path. Direct callers of buildResultInternal that bypass
	// SpawnDelegate must not rely on SessionResumable being accurate.
	SessionResumable bool `json:"session_resumable,omitempty"`

	// WorktreePath is the absolute path to the worktree-isolated child's git
	// worktree. It is empty only when no worktree was provisioned, in which
	// case a worktree-isolated delegation fails. Only set for types where
	// UsesWorktree is true.
	WorktreePath string `json:"worktree_path,omitempty"`

	// WorktreeBranch is the branch name of the worktree-isolated child's
	// worktree. Only set for UsesWorktree types when provisioning succeeded.
	WorktreeBranch string `json:"worktree_branch,omitempty"`

	// Warnings holds human-readable worktree-isolated child warnings surfaced
	// to the orchestrator, such as uncommitted parent-tree changes not visible
	// to the isolated worktree or a dirty-worktree warning after failed commit
	// remediation. Only populated for UsesWorktree types.
	Warnings []string `json:"warnings,omitempty"`

	persisted bool
	// repeatedToolFailure records that the child run stopped because the same
	// tool error repeated. ProjectToolResult uses it to add follow-up guidance
	// when the session is persisted. Unexported: projection input only, never
	// stored or sent as its own field.
	repeatedToolFailure bool
	// followUpBudget records, for a persisted child, whether another follow_up
	// resume is known to be available. The zero value means no handler recorded
	// the budget, and the projection adds no follow-up guidance.
	followUpBudget followUpBudgetState
	// providerWorktreePath is the project-relative path to the worktree,
	// computed from WorktreePath. It is unexported and sent only to the provider
	// via ProjectToolResult, never exposed in JSON or stored in the session.
	providerWorktreePath string
	// worktreeFrom is the borrowed-worktree report for a borrower. It is
	// unexported and sent only to the provider via ProjectToolResult, never
	// exposed in JSON or stored in the session.
	worktreeFrom *agent.WorktreeFromReport
	// truncationNotice explains that Output is the partial assistant message
	// committed when the child's model call ended mid-message. It is unexported
	// and reaches the parent only as a suffix on the partial projection's reason.
	truncationNotice string
}

// Limits defines resource constraints for a child execution.
type Limits struct {
	// MaxTurns limits the number of agent turns.
	MaxTurns int `json:"max_turns"`

	// OutputLimitTokens limits the size of the output.
	OutputLimitTokens int `json:"output_limit_tokens"`

	// Timeout is the maximum time allowed for execution.
	Timeout time.Duration `json:"timeout"`
}
