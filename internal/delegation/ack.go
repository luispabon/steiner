package delegation

import (
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

const (
	ackStatusRunning = "running"
	ackStatusQueued  = "queued"

	ackOutput = "Results arrive automatically in a separate message, and the harness then resumes you. End your turn now unless you have an action outside pending scope that needs no pending result, or a user question to answer. Do not poll, sleep, duplicate pending work, search its scope, or act on or report results before receiving them."
)

// AckResult is the immediate tool result of an async sub-agent spawn.
type AckResult struct {
	AgentID string `json:"agent_id"`
	// Queued is true when the child is waiting for a running slot.
	Queued bool `json:"queued,omitempty"`
	// WorktreeFrom reports the borrowed worktree a borrower runs in. It carries
	// no owned worktree path.
	WorktreeFrom *agent.WorktreeFromReport `json:"worktree_from,omitempty"`
}

func (a AckResult) status() string {
	if a.Queued {
		return ackStatusQueued
	}
	return ackStatusRunning
}

// ProjectToolResult returns the compact provider-facing acknowledgement.
func (a AckResult) ProjectToolResult() agent.DelegationResultEnvelope {
	return agent.DelegationResultEnvelope{
		Output:       ackOutput,
		Status:       a.status(),
		Continuation: &agent.DelegationContinuation{AgentID: a.AgentID},
		WorktreeFrom: a.WorktreeFrom,
	}
}

func ackExecutionResult(ticket SpawnTicket, worktreeFrom *agent.WorktreeFromReport) tool.ExecutionResult {
	ack := AckResult{AgentID: ticket.AgentID, Queued: ticket.Queued, WorktreeFrom: worktreeFrom}
	return tool.ExecutionResult{
		Value: ack,
		Retention: &tool.ToolRetention{
			Kind:    tool.RetentionKindDelegateSummary,
			AgentID: ack.AgentID,
			Status:  ack.status(),
		},
	}
}
