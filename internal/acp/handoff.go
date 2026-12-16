package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

const (
	handoffStopReason      = string(agent.StopReasonWorkflowHandoff)
	handoffDecisionAccept  = "accept"
	handoffDecisionDismiss = "dismiss"
	handoffToolCallPrefix  = "handoff-"
	// handoffDecisionTimeout bounds detached dismiss submissions so session
	// close or cancellation still resolves a pending workflow handoff request.
	handoffDecisionTimeout = 5 * time.Second
)

var (
	// handoffAllowProposedOption starts the next workflow with the proposed
	// model; handoffAllowCurrentOption is offered only when the current model
	// differs from it.
	handoffAllowProposedOption = trustAllowOnceOption
	handoffAllowCurrentOption  = sdk.PermissionOptionId("allow_current_once")
	handoffRejectOption        = trustRejectOption
)

// handoffSession is the interactive session surface the handoff bridge drives.
// *interactive.Session implements it.
type handoffSession interface {
	WorkflowHandoffModelSelection(destination string) interactive.WorkflowHandoffModelSelection
	CurrentModelAlias() string
	SettleWorkflowHandoff(ctx context.Context, launch interactive.WorkflowHandoffLaunch) error
}

// handoffBridgeOptions configures the ACP workflow handoff bridge. Nil optional
// hooks are skipped.
type handoffBridgeOptions struct {
	// Ctx is the session-lifetime context bounding permission requests,
	// settlement and notifications.
	Ctx       context.Context
	SessionID string
	Client    clientConn
	// Handle dispatches interactive actions for the live session.
	Handle func(ctx context.Context, action interactive.Action) error
	// Session loads the live session; it may return nil before host publication.
	Session func() handoffSession
	// NewSubmissionID allocates the owner submission id of the launched prompt.
	NewSubmissionID func() string
	// AbandonContinuation reverts an unacknowledged continuation submission id
	// when settlement fails before the continuation is acknowledged.
	AbandonContinuation func()
	// Notify sends one agent message chunk to the client.
	Notify func(ctx context.Context, text string)
	// Refresh republishes session config options after settlement.
	Refresh func(ctx context.Context)
	// OnSettled runs when an accepted handoff clears busy so ownership rechecks.
	OnSettled func()
	Logger    *slog.Logger
	// beforeRequest is a package-test seam that runs in the request goroutine
	// before handleRequest so a test can cancel before the goroutine proceeds.
	beforeRequest func()
}

// handoffBridge answers workflow handoff requests through
// session/request_permission and settles an accepted handoff once the
// workflow_handoff stop reason arrives. observe runs on the ordered update sink
// goroutine and never blocks on client or session calls.
type handoffBridge struct {
	opts   handoffBridgeOptions
	logger *slog.Logger
	wg     sync.WaitGroup

	mu     sync.Mutex
	active *handoffOperation
	closed bool

	busyFlag atomic.Bool
}

// handoffOperation is one in-flight handoff request. cancel stops its
// permission wait and settlement; stop receives the accepted run's
// workflow_handoff stop reason.
type handoffOperation struct {
	cancel context.CancelFunc
	stop   chan struct{}
}

func newHandoffBridge(opts handoffBridgeOptions) *handoffBridge {
	if opts.Ctx == nil {
		opts.Ctx = context.Background()
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &handoffBridge{opts: opts, logger: logger}
}

// observe handles one unscoped session output event without blocking.
func (b *handoffBridge) observe(ev output.Event) {
	if b == nil || ev.Scope.AgentID != "" {
		return
	}
	switch ev.Type {
	case output.EventTypeWorkflowHandoffRequested:
		payload, ok := workflowHandoffPayload(ev.Payload)
		if !ok {
			return
		}
		b.startRequest(payload)
	case output.EventTypeStopReason:
		payload, ok := stopReasonPayload(ev.Payload)
		if !ok || payload.Reason != handoffStopReason {
			return
		}
		b.signalStopReason()
	}
}

// busy reports whether an accepted handoff holds ownership settlement.
func (b *handoffBridge) busy() bool { return b != nil && b.busyFlag.Load() }

// startRequest registers the operation before its goroutine runs so a cancel
// that lands immediately still aborts the permission request and settlement. A
// second request while one is active is answered with a detached dismiss.
func (b *handoffBridge) startRequest(payload output.WorkflowHandoffEvent) {
	ctx, cancel := context.WithCancel(b.opts.Ctx)
	op := &handoffOperation{cancel: cancel}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		cancel()
		return
	}
	if b.active != nil {
		b.wg.Add(1)
		b.mu.Unlock()
		cancel()
		b.logger.Warn("acp workflow handoff ignored while another handoff is active", "session_id", b.opts.SessionID, "next", payload.Next)
		go func() {
			defer b.wg.Done()
			b.dismissDetached("acp workflow handoff dismiss failed")
		}()
		return
	}
	b.active = op
	b.wg.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.wg.Done()
		if b.opts.beforeRequest != nil {
			b.opts.beforeRequest()
		}
		b.handleRequest(ctx, op, payload)
	}()
}

// cancel cancels the pending handoff permission request or settlement.
func (b *handoffBridge) cancel() {
	if b == nil {
		return
	}
	b.mu.Lock()
	cancel := context.CancelFunc(nil)
	if b.active != nil {
		cancel = b.active.cancel
	}
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// close cancels the pending handoff and rejects later requests before session
// teardown waits for the bridge goroutines.
func (b *handoffBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	cancel := context.CancelFunc(nil)
	if b.active != nil {
		cancel = b.active.cancel
	}
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// wait blocks until every spawned handoff goroutine returns.
func (b *handoffBridge) wait() {
	if b == nil {
		return
	}
	b.wg.Wait()
}

func (b *handoffBridge) handleRequest(ctx context.Context, op *handoffOperation, payload output.WorkflowHandoffEvent) {
	defer func() {
		op.cancel()
		b.mu.Lock()
		if b.active == op {
			b.active = nil
		}
		b.mu.Unlock()
	}()

	var session handoffSession
	if b.opts.Session != nil {
		session = b.opts.Session()
	}
	if session == nil {
		b.logger.Error("acp workflow handoff has no live session", "session_id", b.opts.SessionID, "next", payload.Next)
		b.decline()
		return
	}
	next := strings.TrimSpace(payload.Next)
	target := strings.TrimSpace(payload.Target)
	message := strings.TrimSpace(payload.Message)
	submission := strings.TrimSpace(payload.Submission)
	proposed := strings.TrimSpace(session.WorkflowHandoffModelSelection(next).ModelAlias)
	current := strings.TrimSpace(session.CurrentModelAlias())

	resp, err := b.opts.Client.RequestPermission(ctx, handoffPermissionRequest(b.opts.SessionID, next, target, message, proposed, current))
	if err != nil {
		if ctx.Err() == nil {
			b.logger.Error("acp workflow handoff permission request failed", "session_id", b.opts.SessionID, "next", next, "error", err)
		}
		b.decline()
		return
	}
	if ctx.Err() != nil {
		b.decline()
		return
	}
	modelAlias, accepted := handoffChoice(resp, proposed, current)
	if !accepted {
		b.decline()
		return
	}
	launch := interactive.WorkflowHandoffLaunch{
		Next:       next,
		Target:     target,
		Submission: submission,
		ModelAlias: modelAlias,
	}
	b.accept(ctx, session, launch)
}

// accept answers the pending handoff request, waits for the workflow_handoff
// stop reason, and settles the next workflow while holding busy so ownership
// keeps the previous submission open.
func (b *handoffBridge) accept(ctx context.Context, session handoffSession, launch interactive.WorkflowHandoffLaunch) {
	stop := make(chan struct{}, 1)
	b.mu.Lock()
	if b.active != nil {
		b.active.stop = stop
	}
	b.mu.Unlock()

	b.busyFlag.Store(true)
	defer func() {
		b.busyFlag.Store(false)
		if b.opts.OnSettled != nil {
			b.opts.OnSettled()
		}
	}()

	if err := b.dispatch(ctx, interactive.SubmitWorkflowHandoff{Decision: handoffDecisionAccept}); err != nil {
		b.logger.Error("acp workflow handoff accept failed", "session_id", b.opts.SessionID, "next", launch.Next, "error", err)
		b.notify(fmt.Sprintf("Workflow handoff to /%s failed: %v", launch.Next, err))
		b.dismissDetached("acp workflow handoff dismiss after accept failure failed")
		return
	}
	if !waitForHandoffStop(ctx, stop) {
		b.logger.Info("acp workflow handoff cancelled before settlement", "session_id", b.opts.SessionID, "next", launch.Next)
		return
	}
	b.notify(fmt.Sprintf("Context cleared, starting /%s", launch.Next))
	if b.opts.NewSubmissionID != nil {
		launch.SubmissionID = b.opts.NewSubmissionID()
	}
	if err := session.SettleWorkflowHandoff(ctx, launch); err != nil {
		b.reportSettlementFailure(launch.Next, err)
		var warning *interactive.WorkflowHandoffLaunchWarning
		if !errors.As(err, &warning) && b.opts.AbandonContinuation != nil {
			b.opts.AbandonContinuation()
		}
	}
	if b.opts.Refresh != nil {
		b.opts.Refresh(b.opts.Ctx)
	}
}

func (b *handoffBridge) decline() {
	if err := b.dispatch(b.opts.Ctx, interactive.SubmitWorkflowHandoff{Decision: handoffDecisionDismiss}); err != nil {
		b.logger.Error("acp workflow handoff decline failed", "session_id", b.opts.SessionID, "error", err)
	}
}

// dismissDetached submits a best-effort dismiss under a bounded context detached
// from the session so cancellation still answers the pending request. Errors
// are logged only.
func (b *handoffBridge) dismissDetached(logMessage string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.opts.Ctx), handoffDecisionTimeout)
	defer cancel()
	if err := b.dispatch(ctx, interactive.SubmitWorkflowHandoff{Decision: handoffDecisionDismiss}); err != nil {
		b.logger.Error(logMessage, "session_id", b.opts.SessionID, "error", err)
	}
}

func (b *handoffBridge) reportSettlementFailure(next string, err error) {
	var warning *interactive.WorkflowHandoffLaunchWarning
	var handoffErr *interactive.WorkflowHandoffError
	switch {
	case errors.As(err, &warning):
		b.logger.Warn("acp workflow handoff launched with warnings", "session_id", b.opts.SessionID, "next", next, "error", err)
		b.notify(fmt.Sprintf("Workflow handoff to /%s started with warnings: %v", next, err))
	case errors.As(err, &handoffErr):
		b.logger.Error("acp workflow handoff settlement failed", "session_id", b.opts.SessionID, "next", next,
			"stage", handoffErr.Stage, "cleared", handoffErr.Cleared, "model_switched", handoffErr.ModelSwitched, "error", err)
		b.notify(fmt.Sprintf("Workflow handoff to /%s failed: %v", next, err))
	default:
		b.logger.Error("acp workflow handoff settlement failed", "session_id", b.opts.SessionID, "next", next, "error", err)
		b.notify(fmt.Sprintf("Workflow handoff to /%s failed: %v", next, err))
	}
}

func (b *handoffBridge) notify(text string) {
	if b.opts.Notify != nil {
		b.opts.Notify(b.opts.Ctx, text)
	}
}

func (b *handoffBridge) dispatch(ctx context.Context, action interactive.Action) error {
	if b.opts.Handle == nil {
		return errors.New("acp: workflow handoff action handler unavailable")
	}
	return b.opts.Handle(ctx, action)
}

func (b *handoffBridge) signalStopReason() {
	b.mu.Lock()
	var stop chan struct{}
	if b.active != nil {
		stop = b.active.stop
	}
	b.mu.Unlock()
	if stop == nil {
		return
	}
	select {
	case stop <- struct{}{}:
	default:
	}
}

func waitForHandoffStop(ctx context.Context, stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	case <-ctx.Done():
		return false
	}
}

func handoffChoice(resp sdk.RequestPermissionResponse, proposed, current string) (string, bool) {
	selected := resp.Outcome.Selected
	if selected == nil {
		return "", false
	}
	if selected.OptionId == handoffAllowProposedOption {
		return proposed, true
	}
	if selected.OptionId == handoffAllowCurrentOption && current != "" && current != proposed {
		return current, true
	}
	return "", false
}

func handoffPermissionRequest(sessionID, next, target, message, proposed, current string) sdk.RequestPermissionRequest {
	options := []sdk.PermissionOption{{
		OptionId: handoffAllowProposedOption,
		Name:     handoffStartLabel(next, proposed),
		Kind:     sdk.PermissionOptionKindAllowOnce,
	}}
	if current != "" && current != proposed {
		options = append(options, sdk.PermissionOption{
			OptionId: handoffAllowCurrentOption,
			Name:     handoffStartLabel(next, current),
			Kind:     sdk.PermissionOptionKindAllowOnce,
		})
	}
	options = append(options, sdk.PermissionOption{
		OptionId: handoffRejectOption,
		Name:     "Decline",
		Kind:     sdk.PermissionOptionKindRejectOnce,
	})
	toolCall := sdk.ToolCallUpdate{
		ToolCallId: sdk.ToolCallId(handoffToolCallPrefix + next),
		Title:      sdk.Ptr("Workflow handoff to /" + next),
		Kind:       sdk.Ptr(sdk.ToolKindSwitchMode),
	}
	var lines []string
	if message != "" {
		lines = append(lines, message)
	}
	if target != "" {
		lines = append(lines, "Planning folder: "+target)
	}
	if len(lines) > 0 {
		toolCall.Content = []sdk.ToolCallContent{{
			Content: &sdk.ToolCallContentContent{Type: "content", Content: sdk.TextBlock(strings.Join(lines, "\n"))},
		}}
	}
	return sdk.RequestPermissionRequest{
		SessionId: sdk.SessionId(sessionID),
		ToolCall:  toolCall,
		Options:   options,
	}
}

func handoffStartLabel(next, modelAlias string) string {
	if modelAlias == "" {
		return "Start /" + next
	}
	return "Start /" + next + " with " + modelAlias
}

func workflowHandoffPayload(payload any) (output.WorkflowHandoffEvent, bool) {
	switch v := payload.(type) {
	case output.WorkflowHandoffEvent:
		return v, true
	case *output.WorkflowHandoffEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.WorkflowHandoffEvent{}, false
}
