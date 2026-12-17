package main

import (
	"context"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/provider"
)

// sessionRunner adapts cliRunner to the runExecutor interface expected by
// the interactive session.
type sessionRunner struct {
	runner  cliRunner
	mcpInit *mcpInitOnce
}

// CompactWithLineage compacts against the run's lineage and last main request.
// It waits for MCP initialization before the runner rebuilds a missing parent
// tool registry, so a resumed session sends the tools a run would have sent.
func (r sessionRunner) CompactWithLineage(ctx context.Context, conversation []agent.Message, lineage agent.ConversationLineage, lastMainRequest agent.LastMainRequest, tools []provider.ToolSpec, steering string) ([]agent.Message, bool, bool, error) {
	if err := r.waitMCPInit(ctx); err != nil {
		return nil, false, false, err
	}
	return r.runner.CompactWithLineage(ctx, conversation, lineage, lastMainRequest, nil, tools, steering)
}

func (r sessionRunner) Run(ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
	if err := r.waitMCPInit(ctx); err != nil {
		return interactive.RunResult{}, err
	}
	// Project the driver's delegation epoch into a per-run runtime copy: the
	// built request, its child handlers and its ordered ID reservation all bind
	// to the epoch that started the run, never to the live one.
	runner := r.runner
	if in.Delegation != nil {
		runner.runtime = runner.runtime.withDelegation(in.Delegation)
	}
	result, err := runner.RunWithHooks(ctx, in.Conversation, nil, runHooks{
		drainInbox:           in.DrainInbox,
		pendingSubAgents:     in.PendingSubAgents,
		delegationGroupScope: in.DelegationGroupScope,
		lineage:              in.Lineage,
		maxTokens:            in.MaxTokens,
		parentUsage:          in.ParentUsage,
		lastMainRequest:      in.LastMainRequest,
		historyCompacted:     in.HistoryCompacted,
	})
	return interactive.RunResult{
		Conversation:    result.Conversation,
		WorkflowHandoff: result.WorkflowHandoff,
		Lineage:         result.Lineage,
		TokenCount:      result.TokenCount,
		StopReason:      result.StopReason,
		ParentUsage:     result.ParentUsage,
		LastMainRequest: result.LastMainRequest,
	}, err
}
