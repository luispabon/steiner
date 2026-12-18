package delegation

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/tool"
)

const cancellationCleanupTimeout = 30 * time.Second

const (
	cancelledSessionRetentionPhrase = "the child session is preserved and can be resumed with follow_up"
	cancelledSessionDiscardNotice   = "session discarded and worktree removed by request"
)

func pruneCodeWorktreeWithHostGit(projectRoot string, worktree CodeWorktree, options HostGitOptions) (bool, error) {
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return false, err
	}
	delegationBase := canonicalDelegationWorktreeBase(root)
	relID, err := filepath.Rel(delegationBase, canonicalWorktreePath(worktree.Path))
	if err != nil {
		return false, err
	}

	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), cancellationCleanupTimeout)
	defer cleanupCancel()
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	// In-process discard relies on the Supervisor's shared worktree-use lock
	// instead of the CLI exclusive check, so the job's own lock cannot block
	// its discard; the prune core still deletes the lock file after removal.
	return pruneCodeWorktreeLockedHost(cleanupCtx, root, relID, options)
}

func applyFinalizeCancellationHost(events evt.EventSink, store *SessionStore, controller *ActiveController, projectRoot, agentID string, result *tool.ExecutionResult, options HostGitOptions) {
	dr, ok := result.Value.(Result)
	if !ok {
		return
	}
	finalizeDelegateCancellationHost(events, store, controller, projectRoot, agentID, &dr, options)
	result.Value = dr
}

// finalizeDelegateCancellationHost invalidates and optionally prunes a child
// after its runner has returned. It never derives cleanup from the child context.
// An explicit discard request is authoritative even when the returned result is
// complete because cancellation and completion are linearized by the controller.
func finalizeDelegateCancellationHost(events evt.EventSink, store *SessionStore, controller *ActiveController, projectRoot, agentID string, result *Result, options HostGitOptions) {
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
		event := evt.NewDelegationWorktreeDisposalEvent(agentID, removed, errMsg)
		event = evt.WithAgentScope(event, agentID)
		if agentType, ok := controller.TypeFor(agentID); ok {
			event = evt.WithAgentTypeScope(event, string(agentType))
		}
		events.Emit(event)
	}

	worktree, ok := controller.WorktreeFor(agentID)
	if !ok || worktree.Path == "" {
		emitDisposal(false, "no owned worktree to discard")
		return
	}

	removed, err := pruneCodeWorktreeWithHostGit(projectRoot, worktree, options)
	if err != nil {
		emitDisposal(removed, err.Error())
		return
	}
	emitDisposal(removed, "")
}
