package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

var errSessionRuntimeUnavailable = errors.New("acp: session runtime is unavailable")

// sessionActions is the narrow action surface the prompt path drives on the
// published interactive session. Keeping it separate lets the ownership
// callbacks load the live session without taking the descriptor mutex and
// gives tests a package-local seam.
type sessionActions interface {
	Handle(context.Context, interactive.Action) error
	Steer(context.Context, interactive.SteerInput) error
	WithdrawSubmission(string) bool
	HandoffSession() handoffSession
}

// interactiveSessionActions adapts the concrete SessionHost session contract.
type interactiveSessionActions struct {
	session *interactive.Session
}

func (a interactiveSessionActions) Handle(ctx context.Context, action interactive.Action) error {
	if a.session == nil {
		return errSessionRuntimeUnavailable
	}
	return a.session.Handle(ctx, action)
}

func (a interactiveSessionActions) Steer(ctx context.Context, in interactive.SteerInput) error {
	if a.session == nil {
		return errSessionRuntimeUnavailable
	}
	return a.session.Steer(ctx, in)
}

func (a interactiveSessionActions) WithdrawSubmission(id string) bool {
	if a.session == nil {
		return false
	}
	return a.session.WithdrawSubmission(id)
}

func (a interactiveSessionActions) HandoffSession() handoffSession {
	if a.session == nil {
		return nil
	}
	return a.session
}

// sessionProtocol is the per-session prompt wiring published once under
// acpSession.mu. own and sink are immutable after publication; live holds the
// action surface of the published host and is loaded without descriptor mu by
// ownership callbacks.
type sessionProtocol struct {
	sessionID string
	ctx       context.Context
	logger    *slog.Logger
	session   *acpSession
	own       *promptOwnership
	perm      *permissionBridge
	handoff   *handoffBridge
	sink      *updateSink
	live      atomic.Pointer[sessionActions]

	delegations *delegationTracker
}

// ensurePromptProtocol publishes the session's prompt controller and ordered
// update sink once, under the descriptor mutex so close cannot race creation.
// A descriptor closed before its first prompt returns errSessionClosing and
// leaves no sink goroutine behind.
func (s *acpSession) ensurePromptProtocol(c *connection) (*sessionProtocol, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing != nil {
		return nil, errSessionClosing
	}
	if s.proto != nil {
		return s.proto, nil
	}
	if c == nil || c.client == nil {
		return nil, errClientUnavailable
	}
	ctx := c.hostCtx
	if ctx == nil {
		ctx = context.Background()
	}
	caps, _ := c.capabilities()
	logger := slog.New(slog.DiscardHandler)
	if c.server != nil {
		logger = c.server.log()
	}
	proto := &sessionProtocol{
		sessionID: s.id,
		ctx:       ctx,
		logger:    logger,
		session:   s,
	}
	proto.delegations = newDelegationTracker(delegationTrackerOptions{
		parentSessionID: s.id,
		threadID:        s.id,
		caps:            caps,
		onChildIdle: func(childSessionID string) {
			proto.perm.cancelSession(childSessionID)
		},
	})
	proto.own = newPromptOwnership(promptOwnershipConfig{
		deferActivation: true,
		withdraw: func(id string) bool {
			actions := proto.loadActions()
			if actions == nil {
				return false
			}
			return actions.WithdrawSubmission(id)
		},
		interrupt: func() {
			actions := proto.loadActions()
			if actions == nil {
				return
			}
			if err := actions.Handle(proto.ctx, interactive.InterruptActiveRun{}); err != nil {
				proto.logger.Debug("acp interrupt active run failed", "session_id", s.id, "error", err)
			}
		},
		cancelPermissions: func() {
			proto.perm.cancel()
			proto.handoff.cancel()
		},
		handoffBusy: func() bool { return proto.handoff.busy() },
	})
	proto.perm = newPermissionBridge(permissionBridgeOptions{
		Ctx:       proto.ctx,
		SessionID: s.id,
		Client:    c.client,
		Submit: func(ctx context.Context, approval interactive.SubmitApproval) error {
			return proto.handleAction(ctx, approval)
		},
		Logger: logger,
		SessionIDFor: func(agentID string) string {
			// An unannounced child yields "", which the bridge routes to the parent.
			id, _ := proto.delegations.childTarget(agentID)
			return id
		},
	})
	proto.handoff = newHandoffBridge(handoffBridgeOptions{
		Ctx:                 proto.ctx,
		SessionID:           s.id,
		Client:              c.client,
		Handle:              proto.handleAction,
		Session:             proto.handoffSession,
		NewSubmissionID:     proto.own.newOwnerSubmissionID,
		AbandonContinuation: proto.own.abandonContinuation,
		Notify:              proto.notifyAgentMessage,
		Refresh:             func(context.Context) { proto.refreshConfigOptions() },
		OnSettled:           proto.own.recheck,
		Logger:              logger,
	})
	sink, err := newUpdateSink(updateSinkOptions{
		ctx:            proto.ctx,
		sessionID:      s.id,
		client:         c.client,
		caps:           caps,
		title:          s.titleValue,
		onEvent:        proto.observeEvent,
		onScopedEvent:  proto.observeScopedEvent,
		initialTitle:   s.title,
		suppressReplay: s.suppressHostReplay,
		delegations:    proto.delegations,
	})
	if err != nil {
		return nil, fmt.Errorf("create session update sink: %w", err)
	}
	proto.sink = sink
	s.proto = proto
	return proto, nil
}

// publishHost installs the host's live action surface before activation.
// Activation runs outside every descriptor lock. The interactive session can
// replace its conversation driver while this controller stays live (clear or
// load), and its driver event sink already drops stale state events from
// replaced handles, so activation passes epoch zero instead of a fixed epoch
// that would reject every later state event.
func (p *sessionProtocol) publishHost(host SessionHost) {
	if p == nil {
		return
	}
	if actions := sessionActionsFromHost(host); actions != nil {
		p.installActions(actions)
	}
	p.own.activate(0)
}

func sessionActionsFromHost(host SessionHost) sessionActions {
	if host == nil {
		return nil
	}
	live := host.Session()
	if live == nil {
		return nil
	}
	return interactiveSessionActions{session: live}
}

// installActions publishes the action surface once. Package tests may install
// a fake before host publication through the same seam.
func (p *sessionProtocol) installActions(actions sessionActions) bool {
	if p == nil || actions == nil {
		return false
	}
	return p.live.CompareAndSwap(nil, &actions)
}

func (p *sessionProtocol) loadActions() sessionActions {
	if p == nil {
		return nil
	}
	if ref := p.live.Load(); ref != nil {
		return *ref
	}
	return nil
}

// observeEvent fans one unscoped session event out to the ownership controller
// and both bridges, in that order. All three observers are non-blocking.
// Session-affecting events refresh config options through the ordered sink.
func (p *sessionProtocol) observeEvent(ev output.Event) {
	p.own.observe(ev)
	p.perm.observe(ev)
	p.handoff.observe(ev)
	if configRefreshEvent(ev) {
		p.refreshConfigOptions()
	}
}

// observeScopedEvent gives child-scoped events to the permission bridge. Only
// approval requests act on them; the delegation tracker takes the rest.
func (p *sessionProtocol) observeScopedEvent(ev output.Event) {
	p.perm.observe(ev)
}

// configRefreshEvent reports output events that can change an agent-initiated
// config option value without a protocol request.
func configRefreshEvent(ev output.Event) bool {
	switch ev.Type {
	case output.EventTypeModeChanged, output.EventTypeOrchestrationLevelChanged:
		return true
	default:
		return false
	}
}

// enqueueUpdates sends protocol-owned updates through the ordered sink.
func (p *sessionProtocol) enqueueUpdates(updates []sdk.SessionUpdate) {
	if p == nil || p.sink == nil {
		return
	}
	for _, update := range updates {
		p.sink.emitUpdate(update)
	}
}

// refreshConfigOptions republishes the session config option list when it
// changed since the last publish. Updates are queued on the ordered sink.
func (p *sessionProtocol) refreshConfigOptions() {
	if p == nil || p.sink == nil || p.session == nil {
		return
	}
	_ = p.session.refreshConfigOptionUpdates(func(updates []sdk.SessionUpdate) error {
		p.enqueueUpdates(updates)
		return nil
	})
}

func (p *sessionProtocol) handleAction(ctx context.Context, action interactive.Action) error {
	actions := p.loadActions()
	if actions == nil {
		return errSessionRuntimeUnavailable
	}
	return actions.Handle(ctx, action)
}

func (p *sessionProtocol) handoffSession() handoffSession {
	actions := p.loadActions()
	if actions == nil {
		return nil
	}
	return actions.HandoffSession()
}

// notifyAgentMessage sends one agent message chunk through the ordered update
// sink so it stays ordered with translated session updates.
func (p *sessionProtocol) notifyAgentMessage(_ context.Context, text string) {
	if p == nil || p.sink == nil || text == "" {
		return
	}
	p.sink.Emit(output.NewAssistantChunkEventWithSource(0, text, output.ChunkSourceAssistant))
}

func (p *sessionProtocol) submitPrompt(text string, images []agent.ImageBlock, submissionID string) error {
	actions := p.loadActions()
	if actions == nil {
		return errSessionRuntimeUnavailable
	}
	return actions.Handle(p.ctx, interactive.SubmitPrompt{
		Text:         text,
		Images:       images,
		SubmissionID: submissionID,
	})
}

func (p *sessionProtocol) steerPrompt(text string, images []agent.ImageBlock, submissionID string) error {
	actions := p.loadActions()
	if actions == nil {
		return errSessionRuntimeUnavailable
	}
	err := actions.Steer(p.ctx, interactive.SteerInput{
		ID:     submissionID,
		Text:   text,
		Images: images,
	})
	if err == nil {
		return nil
	}
	if errors.Is(err, interactive.ErrNoActiveRun) {
		return errSteerNotRunning
	}
	var queued *interactive.SteerQueuedError
	if errors.As(err, &queued) {
		// The steer is queued and accepted; a post-enqueue warning must not
		// fail the prompt. Log only session identity, never prompt content.
		p.logger.Warn("acp steer queued with warning", "session_id", p.sessionID)
		return nil
	}
	return err
}

// closeBridges cancels both event bridges and waits for their goroutines
// before the update sink closes so denies and dismisses submit through the
// live action surface. Waiting stops at ctx expiry and logs.
func (p *sessionProtocol) closeBridges(ctx context.Context) {
	if p == nil {
		return
	}
	p.perm.close()
	p.handoff.close()
	done := make(chan struct{})
	go func() {
		p.perm.wait()
		p.handoff.wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		p.logger.Warn("acp session bridges did not finish before close", "session_id", p.sessionID)
	}
}

// closeSink drains queued updates, fails the delegations still outstanding and
// stops the observer goroutine outside every descriptor and ownership lock. The
// first flush lets queued terminal events settle their delegations first; the
// second delivers the close summaries before the sink stops. Delegations are not
// cancelled.
func (p *sessionProtocol) closeSink(ctx context.Context) {
	if p == nil || p.sink == nil {
		return
	}
	if err := p.sink.flush(ctx); err != nil && ctx.Err() == nil {
		p.logger.Debug("acp session update flush failed during close", "session_id", p.sessionID, "error", err)
	}
	for _, update := range p.delegations.settleOutstanding() {
		p.sink.emitUpdate(update.update)
	}
	if err := p.sink.flush(ctx); err != nil && ctx.Err() == nil {
		p.logger.Debug("acp session update flush failed during close", "session_id", p.sessionID, "error", err)
	}
	if err := p.sink.close(ctx); err != nil && ctx.Err() == nil {
		p.logger.Debug("acp session update sink close failed", "session_id", p.sessionID, "error", err)
	}
}

// Prompt runs one session/prompt request through the session's ownership
// controller, lazily building the session host when needed. A prompt whose
// first text block invokes a published command runs that command instead:
// control commands reply and end the turn without taking ownership, while
// owned commands (skills and /compact) share the normal ownership wait path.
func (c *connection) Prompt(ctx context.Context, params sdk.PromptRequest) (sdk.PromptResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.initializeRequired(); err != nil {
		return sdk.PromptResponse{}, err
	}
	id := string(params.SessionId)
	if id == "" {
		return sdk.PromptResponse{}, invalidParamsError("sessionId is required")
	}
	sess, ok := c.registry.lookup(id)
	if !ok {
		if proto, isChild := c.registry.childOwner(id); isChild {
			return sdk.PromptResponse{}, proto.delegations.childPromptError(id)
		}
		return sdk.PromptResponse{}, sessionNotFoundError(id)
	}

	proto, entry, controlResp, err := c.admitPrompt(ctx, sess, params)
	if err != nil {
		return sdk.PromptResponse{}, err
	}
	if controlResp != nil {
		return *controlResp, nil
	}
	defer entry.cancel()

	host, ensureErr := sess.ensureHost(entry.ctx, c.hostCtx, c.server.opts, c.client, proto.sink)
	if ensureErr != nil {
		// A controller cancel or close resolves the entry before its context
		// wakes ensureHost; only a result the controller already published takes
		// precedence over the bootstrap error. dropEntry synthesizes a cancelled
		// result for an unresolved entry and must not mask a denied or failed
		// bootstrap.
		res, resolved := pollEntryResult(entry)
		proto.own.dropEntry(entry)
		if resolved {
			return finishPromptResponse(ctx, proto, res)
		}
		if errors.Is(ensureErr, context.Canceled) || errors.Is(ensureErr, context.DeadlineExceeded) {
			// The SDK cancels the prompt request context for session/cancel before
			// its Cancel handler reaches the controller. The queued entry is
			// resolved cancelled; return that outcome instead of a cancellation
			// RPC error.
			if res, ok := pollEntryResult(entry); ok {
				return finishPromptResponse(ctx, proto, res)
			}
		}
		return sdk.PromptResponse{}, ensureErr
	}
	// ensureHost can return an already published host without running
	// publishHostBuild. Publishing and activating here is idempotent, so every
	// successful prompt flow still activates before waiting for settlement.
	proto.publishHost(host)

	var res promptResult
	select {
	case res = <-entry.done:
	case <-ctx.Done():
		proto.own.dropEntry(entry)
		res = <-entry.done
	}
	return finishPromptResponse(ctx, proto, res)
}

// admitPrompt routes a prompt either through a published slash command or the
// normal converted-content admission path. Control commands return their
// response immediately; owned commands and normal prompts return an entry.
func (c *connection) admitPrompt(ctx context.Context, sess *acpSession, params sdk.PromptRequest) (*sessionProtocol, *ownershipEntry, *sdk.PromptResponse, error) {
	if cmd, isCommand := sess.parseCommand(params.Prompt); isCommand {
		proto, err := sess.ensurePromptProtocol(c)
		if err != nil {
			return nil, nil, nil, dependencyError(err.Error())
		}
		if isControlCommand(cmd.Name) {
			resp := runProtocolControlCommand(ctx, sess, proto, cmd)
			return proto, nil, &resp, nil
		}
		submit := ownedCommandSubmitter(sess, proto, cmd)
		if commandCompletionGated(cmd) {
			return proto, proto.own.admitCompletion(ctx, submit), nil, nil
		}
		return proto, proto.own.admit(ctx, submit, nil), nil, nil
	}
	text, images, err := convertPromptContent(params.Prompt)
	if err != nil {
		return nil, nil, nil, invalidParamsError(err.Error())
	}
	proto, err := sess.ensurePromptProtocol(c)
	if err != nil {
		return nil, nil, nil, dependencyError(err.Error())
	}
	entry := proto.own.admit(ctx,
		func(submissionID string) error { return proto.submitPrompt(text, images, submissionID) },
		func(submissionID string) error { return proto.steerPrompt(text, images, submissionID) },
	)
	return proto, entry, nil, nil
}

// ownedCommandSubmitter builds the lazy submit callback for an owned command.
// The host action surface is resolved when the callback runs, so a command
// admitted before the first host build still reaches the published session.
func ownedCommandSubmitter(sess *acpSession, proto *sessionProtocol, cmd parsedCommand) func(submissionID string) error {
	return func(submissionID string) error {
		actions := commandActionsForHost(sess.sessionHost(), sess.publishedSkillNames())
		if actions == nil {
			return errSessionRuntimeUnavailable
		}
		submit, ok := ownedCommandSubmissionWithCompletion(proto.ctx, actions, cmd, proto.own.complete)
		if !ok || submit == nil {
			return fmt.Errorf("command /%s is unavailable: %w", cmd.Name, errSessionRuntimeUnavailable)
		}
		if err := submit(submissionID); err != nil {
			return err
		}
		if !commandCompletionGated(cmd) {
			proto.refreshConfigOptions()
		}
		return nil
	}
}

// runProtocolControlCommand executes a control command without ownership,
// sends its one-line reply through the ordered sink, and flushes it before the
// end_turn response. /model and /profile changes refresh config options.
func runProtocolControlCommand(ctx context.Context, sess *acpSession, proto *sessionProtocol, cmd parsedCommand) sdk.PromptResponse {
	actions := commandActionsForHost(sess.sessionHost(), sess.publishedSkillNames())
	replier := protocolCommandReplier{proto: proto}
	cmdErr := replyControlCommand(ctx, actions, replier, cmd)
	if cmdErr != nil {
		proto.logger.Debug("acp control command failed", "session_id", proto.sessionID, "command", cmd.Name, "error", cmdErr)
	}
	if cmdErr == nil && (cmd.Name == commandModel || cmd.Name == commandProfile) {
		proto.refreshConfigOptions()
	}
	if err := proto.sink.flush(ctx); err != nil && ctx.Err() == nil {
		proto.logger.Debug("acp control command update flush failed", "session_id", proto.sessionID, "error", err)
	}
	return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}
}

// Cancel applies session/cancel as the ownership controller cutoff. Entry
// contexts carry the trust cancellation for the first-prompt bootstrap, so no
// blanket bootstrap trust cancel can hit a prompt admitted after the cutoff.
// A child session id cancels only its delegate. Unknown sessions are harmless.
func (c *connection) Cancel(ctx context.Context, params sdk.CancelNotification) error {
	sess, ok := c.registry.lookup(string(params.SessionId))
	if !ok {
		c.cancelChildSession(ctx, string(params.SessionId))
		return nil
	}
	proto := sess.protocolSnapshot()
	if proto == nil {
		return nil
	}
	proto.own.cancel()
	return nil
}

// cancelChildSession dispatches session/cancel for a child session as a delegate
// cancel of its agent. Dispatch errors are logged because cancel has no reply.
func (c *connection) cancelChildSession(ctx context.Context, id string) {
	proto, ok := c.registry.childOwner(id)
	if !ok {
		return
	}
	cancel, ok := proto.delegations.cancelChild(id)
	if !ok {
		return
	}
	if err := proto.handleAction(ctx, cancel); err != nil {
		proto.logger.Debug("acp child session cancel failed", "session_id", proto.sessionID, "error", err)
	}
}

func pollEntryResult(entry *ownershipEntry) (promptResult, bool) {
	select {
	case res := <-entry.done:
		return res, true
	default:
		return promptResult{}, false
	}
}

func finishPromptResponse(ctx context.Context, proto *sessionProtocol, res promptResult) (sdk.PromptResponse, error) {
	if res.err != nil {
		return sdk.PromptResponse{}, res.err
	}
	if proto != nil && proto.sink != nil {
		// The settled outcome is authoritative. Flush only to keep queued
		// updates ahead of the response; a cancelled request or a closing sink
		// must not convert a resolved outcome into an error.
		if err := proto.sink.flush(ctx); err != nil && ctx.Err() == nil {
			proto.logger.Debug("acp prompt update flush failed", "session_id", proto.sessionID, "error", err)
		}
	}
	return sdk.PromptResponse{StopReason: promptStopReason(res.outcome)}, nil
}

func promptStopReason(outcome promptOutcome) sdk.StopReason {
	reason := sdk.StopReason(outcome)
	switch reason {
	case sdk.StopReasonEndTurn, sdk.StopReasonMaxTokens, sdk.StopReasonMaxTurnRequests, sdk.StopReasonCancelled:
		return reason
	default:
		return sdk.StopReasonEndTurn
	}
}
