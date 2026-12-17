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
	proto, err := newSessionProtocol(c, s)
	if err != nil {
		return nil, err
	}
	caps, _ := c.capabilities()
	proto.delegations = newDelegationTracker(delegationTrackerOptions{
		parentSessionID: s.id,
		threadID:        s.id,
		caps:            caps,
		onChildIdle: func(childSessionID string) {
			proto.perm.cancelSession(childSessionID)
		},
	})
	wirePromptOwnership(proto)
	wirePermissionBridge(proto, c)
	wireHandoffBridge(proto, c)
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

// newSessionProtocol builds the protocol shell with its session identity and
// logging. Its bridges and sink are wired by the callers before publication.
func newSessionProtocol(c *connection, s *acpSession) (*sessionProtocol, error) {
	if c == nil || c.client == nil {
		return nil, errClientUnavailable
	}
	ctx := c.hostCtx
	if ctx == nil {
		ctx = context.Background()
	}
	logger := slog.New(slog.DiscardHandler)
	if c.server != nil {
		logger = c.server.log()
	}
	return &sessionProtocol{
		sessionID: s.id,
		ctx:       ctx,
		logger:    logger,
		session:   s,
	}, nil
}

// wirePromptOwnership installs the ownership controller and its driver
// callbacks.
func wirePromptOwnership(proto *sessionProtocol) {
	// These callbacks run under promptOwnership.mu, so they must stay non-blocking.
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
				proto.logger.Debug("acp interrupt active run failed", "session_id", proto.sessionID, "error", err)
			}
		},
		cancelPermissions: func() {
			proto.perm.cancel()
			proto.handoff.cancel()
		},
		handoffBusy: func() bool { return proto.handoff.busy() },
	})
}

// wirePermissionBridge installs the permission bridge on the protocol.
func wirePermissionBridge(proto *sessionProtocol, c *connection) {
	proto.perm = newPermissionBridge(permissionBridgeOptions{
		Ctx:       proto.ctx,
		SessionID: proto.sessionID,
		Client:    c.client,
		Submit: func(ctx context.Context, approval interactive.SubmitApproval) error {
			return proto.handleAction(ctx, approval)
		},
		Logger: proto.logger,
		SessionIDFor: func(agentID string) string {
			// An unannounced child yields "", which the bridge routes to the parent.
			id, _ := proto.delegations.childTarget(agentID)
			return id
		},
	})
}

// wireHandoffBridge installs the workflow handoff bridge on the protocol.
func wireHandoffBridge(proto *sessionProtocol, c *connection) {
	proto.handoff = newHandoffBridge(handoffBridgeOptions{
		Ctx:                 proto.ctx,
		SessionID:           proto.sessionID,
		Client:              c.client,
		Handle:              proto.handleAction,
		Session:             proto.handoffSession,
		NewSubmissionID:     proto.own.newOwnerSubmissionID,
		AbandonContinuation: proto.own.abandonContinuation,
		Notify:              proto.notifyAgentMessage,
		Refresh:             func(context.Context) { proto.refreshConfigOptions() },
		OnSettled:           proto.own.recheck,
		Logger:              proto.logger,
	})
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
	actions := interactiveActionsFromHost(host)
	if actions.session == nil {
		return nil
	}
	return actions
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
	// The emit callback always returns nil, so refreshConfigOptionUpdates
	// cannot fail. A callback that returned an error would need handling here.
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
