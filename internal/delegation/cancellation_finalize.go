package delegation

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

const cancellationCleanupTimeout = 30 * time.Second

const (
	cancelledSessionRetentionPhrase = "the child session is preserved and can be resumed with follow_up"
	cancelledSessionDiscardNotice   = "session discarded and worktree removed by request"
)

func pruneCodeWorktree(projectRoot string, worktree CodeWorktree) (bool, error) {
	return pruneCodeWorktreeWithEnv(projectRoot, worktree, nil)
}

func pruneCodeWorktreeWithEnv(projectRoot string, worktree CodeWorktree, env []string) (bool, error) {
	delegationBase := filepath.Join(projectRoot, ".steiner", "worktrees")
	relID, err := filepath.Rel(delegationBase, worktree.Path)
	if err != nil {
		return false, err
	}

	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), cancellationCleanupTimeout)
	defer cleanupCancel()
	return pruneCodeWorktreeEnv(cleanupCtx, projectRoot, relID, env)
}

func applyFinalizeCancellation(events output.EventSink, store *SessionStore, controller *ActiveController, projectRoot, agentID string, result *tool.ExecutionResult) {
	applyFinalizeCancellationEnv(events, store, controller, projectRoot, agentID, result, nil)
}

func applyFinalizeCancellationEnv(events output.EventSink, store *SessionStore, controller *ActiveController, projectRoot, agentID string, result *tool.ExecutionResult, env []string) {
	dr, ok := result.Value.(Result)
	if !ok {
		return
	}
	finalizeDelegateCancellationEnv(events, store, controller, projectRoot, agentID, &dr, env)
	result.Value = dr
}

// finalizeDelegateCancellation invalidates and optionally prunes a child
// after its runner has returned. It never derives cleanup from the child context.
// An explicit discard request is authoritative even when the returned result is
// complete because cancellation and completion are linearized by the controller.
func finalizeDelegateCancellation(events output.EventSink, store *SessionStore, controller *ActiveController, projectRoot, agentID string, result *Result) {
	finalizeDelegateCancellationEnv(events, store, controller, projectRoot, agentID, result, nil)
}

func finalizeDelegateCancellationEnv(events output.EventSink, store *SessionStore, controller *ActiveController, projectRoot, agentID string, result *Result, env []string) {
	if result == nil || controller == nil || !controller.DiscardRequested(agentID) {
		return
	}

	if store != nil {
		store.Invalidate(agentID)
	}
	result.SessionResumable = false
	result.clearPersistence()
	result.Output = strings.ReplaceAll(result.Output, cancelledSessionRetentionPhrase, cancelledSessionDiscardNotice)
	result.Reason = strings.ReplaceAll(result.Reason, cancelledSessionRetentionPhrase, cancelledSessionDiscardNotice)

	emitDisposal := func(removed bool, errMsg string) {
		if events == nil {
			return
		}
		event := output.NewDelegationWorktreeDisposalEvent(agentID, removed, errMsg)
		event = output.WithAgentScope(event, agentID)
		if agentType, ok := controller.TypeFor(agentID); ok {
			event = output.WithAgentTypeScope(event, string(agentType))
		}
		events.Emit(event)
	}

	worktree, ok := controller.WorktreeFor(agentID)
	if !ok || worktree.Path == "" {
		emitDisposal(false, "no owned worktree to discard")
		return
	}

	removed, err := pruneCodeWorktreeWithEnv(projectRoot, worktree, env)
	if err != nil {
		emitDisposal(removed, err.Error())
		return
	}
	emitDisposal(removed, "")
}
