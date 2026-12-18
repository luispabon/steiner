package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// claudeSubDeliver writes a planned delta to the claude CLI and streams the
// turn. Tool results are resolved and recorded as each is delivered, and the
// user line is recorded right after it is written, so a cancelled call never
// re-sends user content (D22). A process a cancelled delivery left unsafe is
// retired here instead, and the call fails: it can never prove which call the
// events it may still produce belong to.
func claudeSubDeliver(ctx context.Context, s *claudeSubSession, req ChatRequest, delta claudeSubDelta, emit func(ChatChunk) error) error {
	if claudeSubRetireUnsafe(s) {
		return errClaudeSubSessionUnsafe
	}
	claudeSubMetricsFrom(ctx).noteProcess(s)
	if err := claudeSubPrepareDelivery(ctx, s, req, delta); err != nil {
		return err
	}
	claudeSubRecordDelivery(s, req, delta)
	if err := claudeSubConsume(ctx, s, emit); err != nil {
		if ctx.Err() != nil {
			// The caller stopped reading a turn the CLI keeps producing. When the
			// CLI can be interrupted and driven to its own aborted result the
			// process stays reusable, which keeps its prompt cache warm; every
			// other outcome abandons it, so the next request for this key replaces
			// it and reports the replacement.
			claudeSubRecoverInterrupted(ctx, s)
		}
		return err
	}
	return nil
}

// claudeSubRetireUnsafe retires s when a cancelled turn left it unsafe, and
// reports whether it did. The caller's release still follows.
func claudeSubRetireUnsafe(s *claudeSubSession) bool {
	if !s.unsafeForReuse() {
		return false
	}
	// A cancelled turn may still be producing events here, so nothing may be
	// written to this process. It is retired rather than reused; an unconfirmed
	// teardown records that the next attach must reseed.
	if !s.pool.retireConfirmed(s.key, s) {
		s.pool.noteReseedKey(s.key)
	}
	return true
}

// claudeSubPrepareDelivery runs the delivery guards and writes the planned
// delta's tool results and user line, in that order.
func claudeSubPrepareDelivery(ctx context.Context, s *claudeSubSession, req ChatRequest, delta claudeSubDelta) error {
	if len(delta.User) == 0 && len(delta.ToolResults) == 0 {
		// Nothing would be written, so the delivery would wait on an idle CLI for
		// events that never come. A plan that appends nothing is a request that
		// adds nothing to the record the process holds; it fails here instead of
		// parking the call and leaving a cancellation to drain an idle process.
		return errClaudeSubEmptyDelivery
	}
	if len(delta.User) > 0 {
		if err := claudeSubAwaitUsageGateBeforeDelivery(ctx, s, req); err != nil {
			return err
		}
	}
	if err := claudeSubApplyDeliverySettings(ctx, s, req); err != nil {
		return err
	}
	if err := claudeSubResolveToolResults(s, req, delta); err != nil {
		return err
	}
	return claudeSubWriteUserLine(s, delta)
}

// claudeSubRecordDelivery records the delivery on the session before its turn
// streams.
func claudeSubRecordDelivery(s *claudeSubSession, req ChatRequest, delta claudeSubDelta) {
	if len(delta.ToolResults) > 0 || len(delta.User) > 0 {
		s.sync.commitSent(delta)
	}
	if req.AdvisorCacheProfile {
		messages := claudeSubMessages(req.Messages)
		s.sync.commitAdvisor(messages[:len(messages)-1])
	} else {
		s.primed = true
	}
	s.parentCall = claudeSubPersists(req)
}

// claudeSubAwaitUsageGateBeforeDelivery awaits the usage gate that guards a
// delivery carrying a user line. A not-ready live result is confirmed on a
// fresh process before it refuses, and an advisor's definite refusal may run
// the independent auth check.
func claudeSubAwaitUsageGateBeforeDelivery(ctx context.Context, s *claudeSubSession, req ChatRequest) error {
	metrics := claudeSubMetricsFrom(ctx)
	getUsage := claudeSubQuotaObservedGetUsage(s.pool, s.control.getUsage)
	polls := 0
	countedGetUsage := func(ctx context.Context) (json.RawMessage, error) {
		polls++
		return getUsage(ctx)
	}
	gateStart := time.Now()
	liveErr := claudeSubAwaitUsageGate(ctx, countedGetUsage)
	metrics.noteUsageGate(time.Since(gateStart), polls)
	if errors.Is(liveErr, errClaudeSubUsageNotReady) {
		// The live process may be answering from the CLI's in-process usage
		// cache, so one fresh process confirms the state before refusing.
		probeErr := s.pool.confirmUsageFresh(ctx)
		liveErr = claudeSubUsageProbeOutcome(liveErr, probeErr)
		if liveErr != nil {
			// An advisor can otherwise hide a signed-out account behind the
			// usage refusal. Only a fresh, definite not-ready result may trigger
			// the independent auth check; cancellation, shutdown, and credits
			// enabled retain precedence.
			if err := claudeSubUsageGateAuthError(ctx, s, req, liveErr, probeErr); err != nil {
				return err
			}
			// The poll budget, and possibly the fresh confirmation, is already
			// spent, so the generic pre-output retry must not repeat it.
			return &claudeSubUsageGateError{err: liveErr}
		}
	}
	if liveErr != nil {
		return liveErr
	}
	return nil
}

// claudeSubUsageGateAuthError runs the independent auth check an advisor's
// fresh, definite not-ready refusal allows. It returns the error that ends the
// delivery, or nil when the check does not apply or the account is signed in.
func claudeSubUsageGateAuthError(ctx context.Context, s *claudeSubSession, req ChatRequest, liveErr, probeErr error) error {
	if !req.AdvisorCacheProfile || !errors.Is(probeErr, errClaudeSubUsageNotReady) || !errors.Is(liveErr, errClaudeSubUsageNotReady) ||
		errors.Is(liveErr, context.Canceled) || errors.Is(liveErr, context.DeadlineExceeded) ||
		errors.Is(liveErr, errClaudeSubPoolClosed) || errors.Is(liveErr, errClaudeSubUsageCreditsEnabled) {
		return nil
	}
	authErr := s.pool.confirmAuthFresh(ctx)
	if errors.Is(authErr, errClaudeSubSignedOut) {
		// The current process was authenticated before the external
		// logout. Retire it under the active lease; the caller must issue
		// an explicit retry after logging in, never an automatic replay.
		s.pool.retryCLILookup()
		if !s.pool.retireConfirmed(s.key, s) {
			s.pool.noteReseedKey(s.key)
		}
		return &claudeSubUsageGateError{err: authErr}
	}
	if errors.Is(authErr, context.Canceled) || errors.Is(authErr, context.DeadlineExceeded) || errors.Is(authErr, errClaudeSubPoolClosed) {
		return authErr
	}
	return nil
}

// claudeSubApplyDeliverySettings applies the model, effort and tools req asks
// the live process to use, recording each change on the session as it lands.
func claudeSubApplyDeliverySettings(ctx context.Context, s *claudeSubSession, req ChatRequest) error {
	if s.model != req.Model {
		if _, err := s.control.setModel(ctx, req.Model); err != nil {
			return err
		}
		s.model = req.Model
	}
	if effort := claudeSubEffortFor(req); effort != "" && effort != s.effort {
		if _, err := s.control.setEffort(ctx, effort); err != nil {
			return err
		}
		s.effort = effort
	}
	if s.host != nil {
		if err := s.host.setTools(req.Tools); err != nil {
			return err
		}
	}
	return nil
}

// claudeSubResolveToolResults checks every tool result before resolving any,
// adopts the planned record, and resolves each result on the session's MCP
// host. An unknown result changes nothing.
func claudeSubResolveToolResults(s *claudeSubSession, req ChatRequest, delta claudeSubDelta) error {
	// Check every tool result before resolving any, so an unknown result changes
	// nothing. Each handle is collected here, before any removal: plan rejects
	// duplicate tool result ids, so every result has one distinct pending call.
	handles := make([]*claudeSubCall, len(delta.ToolResults))
	for i, result := range delta.ToolResults {
		call := claudeSubPendingByID(s, result.ToolCallID)
		if call == nil {
			return fmt.Errorf("claude_subscription tool result %q has no pending call", result.ToolCallID)
		}
		handles[i] = call.Handle
	}
	if !req.AdvisorCacheProfile {
		s.sync.adopt(delta)
	}
	// Everything this delivery appends from here on is its own user or tool
	// entry; a drain needs that boundary to prove nothing else touched the
	// record while the turn streamed.
	s.delivery = claudeSubDelivery{entries: len(s.sync.entries)}
	for i, result := range delta.ToolResults {
		s.host.resolve(handles[i], claudeSubToolResultFromMessage(result))
		s.audit.noteResolved(result.ToolCallID, result.Name)
		claudeSubRemovePending(s, result.ToolCallID)
		s.sync.commitToolResult(result)
	}
	return nil
}

// claudeSubWriteUserLine writes the delivery's user line. A failed write after
// the delivery already handed the CLI its tool results abandons the process:
// the CLI may already be running the turn that write was meant to start.
func claudeSubWriteUserLine(s *claudeSubSession, delta claudeSubDelta) error {
	if len(delta.User) == 0 {
		return nil
	}
	if err := writeClaudeSubUser(s.conn, claudeSubUserBlocks(delta.User)); err != nil {
		if len(delta.ToolResults) > 0 {
			s.abandon()
			return fmt.Errorf("%w: %w", errClaudeSubUnconsumedTurn, err)
		}
		return err
	}
	return nil
}

// claudeSubDeliverNormal plans the request against a locked parent or
// sub-agent process and delivers it. A reseeded process receives the rendered
// transcript instead of a delta, and a resume that restates a stopped turn
// sends the folded delta attach built.
func claudeSubDeliverNormal(ctx context.Context, s *claudeSubSession, req ChatRequest, attached claudeSubAttachResult, emit func(ChatChunk) error) error {
	if attached.reseed {
		delta := claudeSubReseedDelta(claudeSubMessages(req.Messages))
		return claudeSubReseedSendError(claudeSubDeliver(ctx, s, req, delta, emit))
	}
	if attached.fold != nil {
		return claudeSubDeliver(ctx, s, req, *attached.fold, emit)
	}
	delta, err := s.sync.plan(req)
	if err != nil {
		return err
	}
	return claudeSubDeliver(ctx, s, req, delta, emit)
}
