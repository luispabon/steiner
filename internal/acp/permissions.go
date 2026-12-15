package acp

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

const (
	permissionDecisionAllowOnce   = "allow_once"
	permissionDecisionAlwaysAllow = "always_allow"
	permissionDecisionDeny        = "deny"
	permissionSubmitTimeout       = 5 * time.Second
)

// permissionBridgeOptions configures the approval-to-request_permission bridge.
type permissionBridgeOptions struct {
	Ctx          context.Context
	SessionID    string
	Client       clientConn
	Submit       func(ctx context.Context, a interactive.SubmitApproval) error
	Logger       *slog.Logger
	SessionIDFor func(agentID string) string
}

// permissionBridge turns approval_requested output events into ACP
// session/request_permission calls and submits the client's decision through
// Submit. observe is non-blocking: each request runs on its own goroutine with
// a context that cancel and session-lifetime context cancellation can abort.
// Every outcome, including cancellation and RPC failure, submits a decision so
// the waiting tool call always unblocks; nothing is auto-approved.
type permissionBridge struct {
	ctx          context.Context
	sessionID    string
	client       clientConn
	submit       func(ctx context.Context, a interactive.SubmitApproval) error
	logger       *slog.Logger
	sessionIDFor func(agentID string) string

	mu       sync.Mutex
	nextSeq  uint64
	inflight map[uint64]inflightPermission
	closed   bool
	wg       sync.WaitGroup
}

// inflightPermission is a permission request the bridge is serving. agentID is
// the approval's original scope ("" for foreground); sessionID is the wire
// session it targets, which can be the parent even for a child request.
type inflightPermission struct {
	agentID   string
	sessionID string
	cancel    context.CancelFunc
}

func newPermissionBridge(opts permissionBridgeOptions) *permissionBridge {
	if opts.Ctx == nil {
		opts.Ctx = context.Background()
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	b := &permissionBridge{
		ctx:       opts.Ctx,
		sessionID: opts.SessionID,
		client:    opts.Client,
		submit:    opts.Submit,
		logger:    logger,
		inflight:  make(map[uint64]inflightPermission),
	}
	if opts.SessionIDFor != nil {
		b.sessionIDFor = opts.SessionIDFor
	} else {
		sessionID := opts.SessionID
		b.sessionIDFor = func(string) string { return sessionID }
	}
	return b
}

// observe starts the permission request for an approval_requested event and
// ignores every other event. It registers the request context before spawning
// the goroutine so a cancel that lands immediately still aborts the request.
func (b *permissionBridge) observe(ev output.Event) {
	if ev.Type != output.EventTypeApprovalRequested {
		return
	}
	payload, ok := permissionApprovalPayload(ev.Payload)
	if !ok {
		b.logger.Warn("acp approval requested event payload invalid", "session_id", b.targetSessionID(ev.Scope.AgentID))
		return
	}
	sessionID := b.targetSessionID(ev.Scope.AgentID)
	ctx, cancel := context.WithCancel(b.ctx)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		cancel()
		return
	}
	b.nextSeq++
	seq := b.nextSeq
	b.inflight[seq] = inflightPermission{agentID: ev.Scope.AgentID, sessionID: sessionID, cancel: cancel}
	b.wg.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.wg.Done()
		defer b.finish(seq, cancel)
		b.serve(ctx, sessionID, payload)
	}()
}

// cancel aborts the in-flight foreground (unscoped) permission requests. Scoped
// child requests stay pending until they are answered, cancelSession aborts them
// for an idle child, or close aborts them at teardown. Requests observed after
// cancel get a fresh context and are unaffected.
func (b *permissionBridge) cancel() {
	b.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(b.inflight))
	for _, req := range b.inflight {
		if req.agentID == "" {
			cancels = append(cancels, req.cancel)
		}
	}
	b.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// cancelSession aborts the in-flight requests aimed at sessionID. Each aborted
// request submits a deny, as cancel does; requests for other sessions are kept.
func (b *permissionBridge) cancelSession(sessionID string) {
	b.mu.Lock()
	var cancels []context.CancelFunc
	for _, req := range b.inflight {
		if req.sessionID == sessionID {
			cancels = append(cancels, req.cancel)
		}
	}
	b.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// close cancels every in-flight permission request and rejects later ones
// before session teardown waits for the bridge goroutines.
func (b *permissionBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	cancels := make([]context.CancelFunc, 0, len(b.inflight))
	for _, req := range b.inflight {
		cancels = append(cancels, req.cancel)
	}
	b.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// wait blocks until every in-flight permission request has submitted its
// decision.
func (b *permissionBridge) wait() {
	b.wg.Wait()
}

func (b *permissionBridge) finish(seq uint64, cancel context.CancelFunc) {
	b.mu.Lock()
	delete(b.inflight, seq)
	b.mu.Unlock()
	cancel()
}

func (b *permissionBridge) targetSessionID(agentID string) string {
	if agentID == "" {
		return b.sessionID
	}
	if id := b.sessionIDFor(agentID); id != "" {
		return id
	}
	return b.sessionID
}

func (b *permissionBridge) serve(ctx context.Context, sessionID string, ev output.ApprovalEvent) {
	if b.client == nil {
		b.logger.Warn("acp approval request skipped: client unavailable", "session_id", sessionID, "request_id", ev.RequestID)
		b.deliver(sessionID, ev, permissionDecisionDeny)
		return
	}
	resp, err := b.client.RequestPermission(ctx, permissionRequest(sessionID, ev))
	decision := permissionDecisionDeny
	switch {
	case ctx.Err() != nil:
		b.logger.Debug("acp approval permission request cancelled", "session_id", sessionID, "request_id", ev.RequestID)
	case err != nil:
		b.logger.Warn("acp approval permission request failed", "session_id", sessionID, "request_id", ev.RequestID, "error", err)
	default:
		decision = permissionDecisionForOutcome(resp.Outcome)
	}
	b.deliver(sessionID, ev, decision)
}

// deliver submits the decision under a bounded context detached from the
// session context so a cancelled session still unblocks the waiting tool call.
func (b *permissionBridge) deliver(sessionID string, ev output.ApprovalEvent, decision string) {
	if b.submit == nil {
		b.logger.Warn("acp approval decision not submitted: submit handler unavailable", "session_id", sessionID, "request_id", ev.RequestID, "decision", decision)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), permissionSubmitTimeout)
	defer cancel()
	err := b.submit(ctx, interactive.SubmitApproval{
		Identity: ev.RequestID,
		Tool:     ev.Tool,
		Mode:     ev.Mode,
		Decision: decision,
	})
	if err != nil {
		b.logger.Warn("acp approval decision submit failed", "session_id", sessionID, "request_id", ev.RequestID, "decision", decision, "error", err)
	}
}

func permissionApprovalPayload(payload any) (output.ApprovalEvent, bool) {
	switch v := payload.(type) {
	case output.ApprovalEvent:
		return v, true
	case *output.ApprovalEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.ApprovalEvent{}, false
}

func permissionRequest(sessionID string, ev output.ApprovalEvent) sdk.RequestPermissionRequest {
	return sdk.RequestPermissionRequest{
		SessionId: sdk.SessionId(sessionID),
		ToolCall: sdk.ToolCallUpdate{
			ToolCallId: sdk.ToolCallId(permissionToolCallID(ev)),
		},
		Options: permissionOptions(ev.NoPersist),
	}
}

func permissionToolCallID(ev output.ApprovalEvent) string {
	if id := strings.TrimSpace(ev.CallID); id != "" {
		return id
	}
	return "approval-" + strings.TrimSpace(ev.RequestID)
}

// Option ids match the bootstrap trust prompt: the protocol uses the same
// allow_once, allow_always, and reject_once values.
func permissionOptions(noPersist bool) []sdk.PermissionOption {
	options := []sdk.PermissionOption{{
		OptionId: trustAllowOnceOption,
		Name:     "Allow",
		Kind:     sdk.PermissionOptionKindAllowOnce,
	}}
	if !noPersist {
		options = append(options, sdk.PermissionOption{
			OptionId: trustAllowAlwaysOption,
			Name:     "Always allow for this session",
			Kind:     sdk.PermissionOptionKindAllowAlways,
		})
	}
	return append(options, sdk.PermissionOption{
		OptionId: trustRejectOption,
		Name:     "Reject",
		Kind:     sdk.PermissionOptionKindRejectOnce,
	})
}

func permissionDecisionForOutcome(outcome sdk.RequestPermissionOutcome) string {
	if outcome.Selected == nil {
		return permissionDecisionDeny
	}
	switch outcome.Selected.OptionId {
	case trustAllowOnceOption:
		return permissionDecisionAllowOnce
	case trustAllowAlwaysOption:
		return permissionDecisionAlwaysAllow
	default:
		return permissionDecisionDeny
	}
}
