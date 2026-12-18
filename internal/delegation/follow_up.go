package delegation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// FollowUpToolName is the registered name of the follow-up tool.
const FollowUpToolName = "follow_up"

// FollowUpToolDef returns a ToolDef for resuming a delegated child session.
func FollowUpToolDef(handler func(ctx context.Context, input map[string]any) (any, error)) tool.ToolDef {
	properties := map[string]any{
		"agent_id": map[string]any{"type": "string", "description": "Required. The delegated agent ID to resume."},
		"message":  map[string]any{"type": "string", "description": "Required. The follow-up user message to append."},
	}
	properties["context_from"] = contextFromSchema()
	properties["group"] = map[string]any{"type": "string", "description": "Optional conversation-unique group name. In async sessions, calls sharing a name in one assistant response deliver together after all finish, failures included. Use a name not reserved in earlier responses; omit for independent delivery."}
	return tool.ToolDef{
		Name:        FollowUpToolName,
		Description: "Continue work with an existing sub-agent by sending a follow-up message. Use this to resume a suitable warm agent for the same bounded deliverable in the same live workspace, sequentially, to guide incomplete work, request refinements, make related corrections with the responsible implementation agent, or request a narrow re-check from the original reviewer. Use fresh delegation for unavailable or non-resumable sessions, material lane or scope changes, independent or wider review, or removed worktrees; workflow handoffs are not safe continuation boundaries.",
		ParameterSchema: map[string]any{
			"type":       "object",
			"properties": properties,
			"required":   []any{"agent_id", "message"},
		},
		Handler: handler,
	}
}

// buildContinuationRequest prepares a request for a continuation agent run.
// images, when non-empty, are reattached to the appended final user message so
// a vision follow-up re-sends the original image payload; the child session
// stores images only on its first message, and the provider has no server-side
// image cache to fall back on.
//
// last is the session's last main request, seeded as SeedLastMainRequest so the
// continuation's compaction fallback sees the prior cache warmth. It appends no
// inherited context_from section; follow-ups that inherit results use
// buildContinuationRequestWithInherited.
func buildContinuationRequest(base agent.RunRequest, conversation []agent.Message, last agent.LastMainRequest, message string, images []provider.ImageBlock, priorTurns int, freshLimits Limits) agent.RunRequest {
	return buildContinuationRequestWithInherited(base, conversation, last, message, "", images, priorTurns, freshLimits)
}

// buildContinuationRequestWithInherited is buildContinuationRequest plus an
// optional inherited context_from section appended after the follow-up message.
// RequestText pins only the message, so child compaction's latest-request block
// never quotes inherited reference material. An empty inherited string produces
// exactly buildContinuationRequest's message.
func buildContinuationRequestWithInherited(base agent.RunRequest, conversation []agent.Message, last agent.LastMainRequest, message, inherited string, images []provider.ImageBlock, priorTurns int, freshLimits Limits) agent.RunRequest {
	final := agent.Message{
		Role:    agent.MessageRoleUser,
		Content: message,
		Images:  agent.ImageBlocksFromProvider(images),
	}
	if inherited != "" {
		final.Content = message + "\n\n" + inherited
		final.RequestText = message
	}
	base.SourceConversation = append(agent.ReplaySafeConversation(conversation), final)
	base.Prompt.Conversation = nil
	base.SeedLastMainRequest = last
	base.Limits.MaxTurns = priorTurns + freshLimits.MaxTurns
	base.Limits.MaxTokens = freshLimits.OutputLimitTokens
	base.Limits.TurnTimeout = freshLimits.Timeout
	return base
}

// NewFollowUpHandler returns the in-process handler for the follow-up tool.
func NewFollowUpHandler(deps SubAgentHandlerDeps) func(ctx context.Context, input map[string]any) (any, error) {
	ensureSupervisor(&deps)
	return func(ctx context.Context, input map[string]any) (any, error) {
		return runFollowUp(ctx, input, deps)
	}
}

func runFollowUp(ctx context.Context, input map[string]any, deps SubAgentHandlerDeps) (any, error) {
	if err := requireGroupScope(deps, input); err != nil {
		return nil, err
	}
	if pendingID, _ := input["agent_id"].(string); deps.AsyncSubAgents && deps.Supervisor.IsPending(pendingID) {
		return nil, tool.WithModelGuidance(fmt.Errorf("follow_up: agent %s is still running, queued, or has a result you have not received yet; wait for its result or cancel it first", pendingID))
	}
	agentID, message, session, err := validateFollowUp(input, deps)
	if err != nil {
		return nil, tool.WithModelGuidance(err)
	}
	childHasMutate := childHasMutateTool(session.Request)
	usesWorktree := childHasMutate && session.Remediation != nil
	if err := denyFollowUpOnDeadWorktreeHost(ctx, agentID, usesWorktree, session.Remediation, deps.HostGitOptions); err != nil {
		return nil, tool.WithModelGuidance(err)
	}
	if err := denyFollowUpInPlanMode(ctx, childHasMutate); err != nil {
		return nil, err
	}
	if session.FollowUpCount >= deps.SubAgentCfg.MaxFollowUps {
		return nil, tool.WithModelGuidance(fmt.Errorf(
			"follow_up: agent %q has reached the maximum of %d follow-up resumes; "+
				"delegate a fresh sub-agent for further work instead of continuing this one",
			agentID, deps.SubAgentCfg.MaxFollowUps))
	}
	freshLimits := DefaultLimits(deps.SubAgentCfg)
	// One snapshot supplies both the continuation base and the cursor the delta
	// renders against, so the two can never describe different histories.
	conversation, cursor, ok := deps.SessionStore.snapshotConversation(agentID)
	if !ok {
		return nil, tool.WithModelGuidance(errFollowUpNoSession(agentID))
	}
	inherited, contextFrom, delivery, err := prepareInheritedContext(ctx, deps, inheritedParams{
		toolName: FollowUpToolName,
		selfID:   agentID,
		batchID:  agent.ToolBatchIDFrom(ctx),
		input:    input,
		model:    session.Request.ResolvedModel,
		cursor:   cursor,
	})
	if err != nil {
		return nil, err
	}
	// The caller's message stays verbatim for the run record; only the child
	// continuation request carries the borrowed-worktree note.
	requestMessage := message
	if session.Spec.WorktreeFrom != nil {
		requestMessage, err = prepareFollowUpBorrow(ctx, deps, session, message)
		if err != nil {
			return nil, err
		}
	}
	req := buildContinuationRequestWithInherited(session.Request, conversation, session.LastMainRequest, requestMessage, inherited, followUpImages(session), session.TurnCount, freshLimits)
	// The segment policy is read per request from the handler deps, not reused
	// from the request the session was spawned with.
	req.SegmentedCompaction = deps.ContextManagement.CompactionSegments

	spec := buildFollowUpSpec(ctx, deps, session, req, conversation, cursor, delivery, message, inherited, contextFrom, freshLimits)
	worktree := followUpWorktree(usesWorktree, session.Remediation)
	result, err := superviseDelegate(ctx, deps, spec, groupInput(input), worktree, nil,
		func(childCtx context.Context) (tool.ExecutionResult, error) {
			return executeFollowUp(childCtx, deps, spec, req, session, usesWorktree)
		},
		func() tool.ExecutionResult {
			emitDelegateStarted(deps.Events, spec, req.ResolvedModel.Alias, spec.AgentType)
			emitDelegateStopped(deps.Events, spec, spec.AgentType)
			result := cancelledBeforeDispatchResult(agentID)
			applyFinalizeCancellationHost(deps.Events, deps.SessionStore, deps.ActiveController, deps.WorkDir, agentID, &result, deps.HostGitOptions)
			emitDelegateCancelled(deps.Events, spec, spec.AgentType)
			return result
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// buildFollowUpSpec prepares the delegation spec for a follow-up run from the
// stored session and the prepared continuation request.
func buildFollowUpSpec(ctx context.Context, deps SubAgentHandlerDeps, session *ChildSession, req agent.RunRequest, conversation []agent.Message, cursor inheritedCursor, delivery inheritedCursor, message, inherited string, contextFrom []string, freshLimits Limits) Spec {
	spec := session.Spec
	spec.Limits = freshLimits
	spec.PriorTokenUsage = session.TokenUsage
	// The runner numbers resumed turns after the highest stamp in the source it
	// receives, so that value separates this run's messages from earlier runs'.
	spec.PriorTurnCount = agent.HighestTurn(req.SourceConversation)
	// ParentCallID must be this follow_up call's own CallID, not the
	// original delegate call's (carried over from session.Spec) — the TUI
	// binds each follow-up's display box to its DelegationStartedEvent by
	// matching CallID, and a stale ID causes it to fall back to FIFO
	// matching, misrouting streaming into an unrelated agent's box.
	spec.ParentCallID, _ = ctx.Value(tool.ExecutionCallIDKey{}).(string)
	// BatchID likewise: session.Spec carries the original call's batch.
	spec.BatchID = agent.ToolBatchIDFrom(ctx)
	// The run history records what started this run: the follow-up message
	// verbatim and the results it inherited. The inherited fields are replaced
	// unconditionally, never carried over from the session's initial Spec.
	spec.RunMessage = message
	spec.RunContextFrom = contextFrom
	spec.InheritedContext = inherited
	// Retention is judged on the exact final user message the runner receives,
	// against a baseline counted from the same snapshot the delta rendered, so an
	// older message that merely quotes the section never counts.
	dispatch := req.SourceConversation[len(req.SourceConversation)-1]
	spec.inherited = inheritedDispatch{
		base:       cursor,
		delivered:  delivery,
		dispatch:   dispatch,
		baseCopies: countDispatchMessages(conversation, dispatch),
	}
	advisorAvailable := childHasAdvisorTool(session.Request)
	spec.AdvisorBudget = effectiveAdvisorBudget(advisorAvailable, deps.AdvisorSubAgentBudget)
	return spec
}

// followUpWorktree projects the session's remediation worktree for a mutate
// child; other children run without a worktree.
func followUpWorktree(usesWorktree bool, remediation *RemediationConfig) CodeWorktree {
	if !usesWorktree {
		return CodeWorktree{}
	}
	return CodeWorktree{
		Path:   remediation.WorktreePath,
		Branch: remediation.ExpectedBranch,
	}
}

// executeFollowUp resumes the child on the supervisor-owned goroutine.
func executeFollowUp(childCtx context.Context, deps SubAgentHandlerDeps, spec Spec, req agent.RunRequest, session *ChildSession, usesWorktree bool) (tool.ExecutionResult, error) {
	agentID := spec.AgentID
	traces := deps.traceStore()
	reopenFollowUpTrace(traces, agentID)
	emitDelegateStarted(deps.Events, spec, req.ResolvedModel.Alias, spec.AgentType)

	var opts []spawnOption
	if usesWorktree {
		opts = append(opts, WithRemediation(session.Remediation))
	}
	result, state, runUsage, err := SpawnDelegate(withToolCallTraceStore(childCtx, traces), spec, req, deps.Runner, deps.Events, deps.TraceLogger, opts...)
	if err == nil {
		updatedOK := deps.SessionStore.Update(agentID, SessionUpdateParams{
			Conversation:    state.Conversation,
			TurnCount:       state.TurnCount - session.TurnCount, // Update adds a delta; state.TurnCount is cumulative
			TokenCount:      runUsage.OutputTokens,
			ToolCallCount:   countToolCalls(state.Conversation),
			TokenUsage:      runUsage,
			LastMainRequest: state.LastMainRequest,
			inherited:       spec.inherited.cursorAfter(spec.InheritedContext, state.Conversation),
		})
		updated, ok := deps.SessionStore.Get(agentID)
		if !updatedOK || !ok {
			return tool.ExecutionResult{}, fmt.Errorf("follow_up: session disappeared for agent %q", agentID)
		}
		if delegationResult, ok := result.Value.(Result); ok {
			delegationResult.FollowUpCount = updated.FollowUpCount
			delegationResult.persisted = true
			// Update has already counted this resume, so the budget reflects the
			// same count < max rule the next follow_up call enforces.
			delegationResult.followUpBudget = followUpBudgetFor(updated.FollowUpCount, deps.SubAgentCfg.MaxFollowUps)
			delegationResult = applyFollowUpWorktreeResult(delegationResult, usesWorktree, session.Remediation, deps.WorkDir)
			result.Value = delegationResult
		}
	}
	// Release the job's worktree-use lock before the finalizer prunes a
	// discarded worktree, so the job's own shared lock cannot block it.
	deps.Supervisor.releaseWorktreeUse(agentID)
	applyFinalizeCancellationHost(deps.Events, deps.SessionStore, deps.ActiveController, deps.WorkDir, agentID, &result, deps.HostGitOptions)
	if err != nil {
		if result != (tool.ExecutionResult{}) {
			return result, nil
		}
		return tool.ExecutionResult{}, fmt.Errorf("follow_up failed: %w", err)
	}
	return result, nil
}

// followUpImages returns the image payload to reattach to a follow-up, which is
// non-empty only for vision children; other agent types have no stored image to
// re-send.
func followUpImages(session *ChildSession) []provider.ImageBlock {
	if session.Spec.AgentType == AgentTypeVision {
		return session.Spec.Images
	}
	return nil
}

// errFollowUpNoSession is the denial for an agent whose session is not held by
// this process. Sessions do not survive a restart, so the model is pointed at a
// fresh sub_agent instead.
func errFollowUpNoSession(agentID string) error {
	return fmt.Errorf(
		"follow_up: agent %q has no session in this process (sessions do not survive a restart); dispatch a fresh sub_agent with the context it needs instead",
		agentID)
}

func validateFollowUp(input map[string]any, deps SubAgentHandlerDeps) (string, string, *ChildSession, error) {
	agentID, _ := input["agent_id"].(string)
	if agentID == "" {
		return "", "", nil, errors.New("follow_up: agent_id is required")
	}
	message, _ := input["message"].(string)
	if message == "" {
		return "", "", nil, errors.New("follow_up: message is required")
	}
	if deps.SessionStore == nil {
		return "", "", nil, errFollowUpNoSession(agentID)
	}
	session, ok := deps.SessionStore.Get(agentID)
	if !ok {
		return "", "", nil, errFollowUpNoSession(agentID)
	}
	if deps.GroupScope != "" && deps.Supervisor != nil && !deps.Supervisor.ownsAgent(deps.GroupScope, agentID) {
		return "", "", nil, errFollowUpNoSession(agentID)
	}
	if len(session.Conversation) == 0 {
		return "", "", nil, fmt.Errorf(
			"follow_up: agent %q has no recorded conversation because its initial delegation was cancelled before it ran; dispatch a fresh sub_agent with the task and context it needs instead",
			agentID)
	}
	return agentID, message, session, nil
}

func denyFollowUpOnDeadWorktreeHost(ctx context.Context, agentID string, usesWorktree bool, remediation *RemediationConfig, options HostGitOptions) error {
	if !usesWorktree {
		return nil
	}
	if err := verifyCodeWorktreeHost(ctx, remediation.WorktreePath, remediation.ExpectedBranch, options); err != nil {
		return fmt.Errorf(
			"follow_up: agent %q's worktree is no longer usable (%w); delegate a fresh sub-agent instead of resuming this one",
			agentID, err)
	}
	return nil
}

// applyFollowUpWorktreeResult sets the absolute and provider-relative worktree
// locators on a follow-up result from the stored remediation config, once the
// worktree has already passed validation (denyFollowUpOnDeadWorktree).
func applyFollowUpWorktreeResult(result Result, usesWorktree bool, remediation *RemediationConfig, workDir string) Result {
	if !usesWorktree || remediation == nil {
		return result
	}
	result.WorktreePath = remediation.WorktreePath
	result.WorktreeBranch = remediation.ExpectedBranch
	result.providerWorktreePath = providerRelativeWorktreePath(workDir, result.WorktreePath)
	return result
}

func denyFollowUpInPlanMode(ctx context.Context, childHasMutate bool) error {
	mode, ok := ctx.Value(tool.ExecutionModeKey{}).(config.ExecutionMode)
	if !ok || mode != config.ExecutionModePlan || !childHasMutate {
		return nil
	}
	return errors.New("follow_up: plan mode is active; sub-agents that can mutate files are unavailable. " +
		"Ask the user to switch to build mode, or call workflow_handoff when your plan is ready")
}

// childHasMutateTool reports whether the child session's request includes the "mutate" tool.
// Only worktree-isolated write agents (code and documentor) have mutate in
// their allowlist, so this discriminates write children that run in a worktree.
func childHasMutateTool(req agent.RunRequest) bool {
	for _, toolSpec := range req.Tools {
		if toolSpec.Function.Name == "mutate" {
			return true
		}
	}
	return false
}

// childHasAdvisorTool reports whether the child session's request includes the "advisor" tool.
func childHasAdvisorTool(req agent.RunRequest) bool {
	for _, toolSpec := range req.Tools {
		if toolSpec.Function.Name == advisor.ToolName {
			return true
		}
	}
	return false
}

// reopenFollowUpTrace re-registers the agent's trace writer for a follow-up
// run. Best-effort: tracing must not block the follow-up, so failures are
// logged rather than returned.
func reopenFollowUpTrace(traces *toolCallTraceStore, agentID string) {
	if err := traces.reactivate(agentID); err != nil {
		slog.Warn("follow_up: cannot reopen tool call trace", "agent", agentID, "error", err)
	}
}
