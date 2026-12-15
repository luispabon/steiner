package acp

import (
	"context"
	"errors"
	"strings"
	"sync"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

// errUpdateSinkClosed reports that the session update sink was canceled before
// a queued event or flush barrier could be delivered.
var errUpdateSinkClosed = errors.New("acp: update sink closed")

// updateSinkOptions configures one session's ordered ACP update sink.
type updateSinkOptions struct {
	// ctx bounds the sink and every client call it makes. It must be the
	// session-lifetime context, not a prompt context.
	ctx       context.Context
	sessionID string
	client    clientConn
	caps      clientCapabilities
	// title reads the current session title after submission acknowledgements.
	// Nil disables title notifications.
	title func() string
	// onScopedEvent receives events carrying a child Scope.AgentID. Nil drops
	// them. It runs on the sender goroutine without any sink lock held.
	onScopedEvent func(output.Event)
	// onEvent observes every unscoped event in queue order on the sender
	// goroutine, after the event's translated updates and correlated title
	// notification have been sent. It runs even when the event produced no
	// wire update, never from Emit, and never under the sink mutex. Nil skips
	// the observer without changing forwarding. Scoped events go only to
	// onScopedEvent and the delegation tracker.
	//
	// The callback is local and must be bounded and nonblocking: waiting on
	// the sink (for example flush, join, or close) or synchronously
	// re-entering it stalls the sender goroutine and every later update.
	onEvent func(output.Event)
	// initialTitle is the title the client already knows; the sink does not
	// notify it again until it changes.
	initialTitle string
	// suppressReplay drops events between replay_started and replay_finished.
	// A session/load descriptor sets it because session/load already replayed
	// the stored conversation and the host resume replays it again.
	suppressReplay bool
	// delegations routes sub-agent lifecycle, child-scoped and child diff
	// updates. Nil drops them; scoped events then reach only onScopedEvent.
	delegations *delegationTracker
}

// updateSink converts one session's output events into ordered ACP session
// updates. Emit only appends to the queue; one goroutine drains it in order,
// calling translators, callbacks and the client without holding the queue
// mutex.
type updateSink struct {
	ctx            context.Context
	cancelFn       context.CancelCauseFunc
	sessionID      sdk.SessionId
	client         clientConn
	caps           clientCapabilities
	title          func() string
	onScopedEvent  func(output.Event)
	onEvent        func(output.Event)
	suppressReplay bool
	delegations    *delegationTracker

	mu    sync.Mutex
	queue []updateQueueItem
	wake  chan struct{}
	done  chan struct{}

	// Owned by the sender goroutine.
	translator     eventTranslation
	lastTitle      string
	droppingReplay bool

	// diffMu guards activeCalls and diffContent. activeCalls maps the call ids
	// of ToolCallStarted events in flight to the child agent that owns them (""
	// for the parent); diff updates are queued only for those calls. diffContent
	// maps a session and tool call id to diff content already sent for it so the
	// completed update can resend it. The diff observer queues from the tool
	// goroutine while the sender goroutine sends and tracks on completion.
	diffMu      sync.Mutex
	activeCalls map[sdk.ToolCallId]string
	diffContent map[diffContentKey][]sdk.ToolCallContent
}

var _ output.EventSink = (*updateSink)(nil)

type updateQueueItem struct {
	event   output.Event
	update  *sdk.SessionUpdate
	agentID string
	barrier chan struct{}
}

// newUpdateSink starts the session-lifetime ordered update sender. The caller
// owns cancellation through opts.ctx; cancel, join and close stop and retire
// the sink.
func newUpdateSink(opts updateSinkOptions) (*updateSink, error) {
	if opts.ctx == nil {
		return nil, errors.New("acp: update sink context is required")
	}
	if opts.sessionID == "" {
		return nil, errors.New("acp: update sink session id is required")
	}
	if opts.client == nil {
		return nil, errors.New("acp: update sink client is required")
	}
	ctx, cancel := context.WithCancelCause(opts.ctx)
	s := &updateSink{
		ctx:            ctx,
		cancelFn:       cancel,
		sessionID:      sdk.SessionId(opts.sessionID),
		client:         opts.client,
		caps:           opts.caps,
		title:          opts.title,
		onScopedEvent:  opts.onScopedEvent,
		onEvent:        opts.onEvent,
		suppressReplay: opts.suppressReplay,
		delegations:    opts.delegations,
		wake:           make(chan struct{}, 1),
		done:           make(chan struct{}),
		lastTitle:      strings.TrimSpace(opts.initialTitle),
	}
	go s.run()
	return s, nil
}

// Emit queues event without waiting for the client. Accepted events are
// delivered in enqueue order; events emitted after cancellation are dropped.
// An accepted ToolCallStarted event marks its call id in flight
// synchronously before Emit returns, so the tool goroutine's diff callback
// sees the call active without racing the sender goroutine.
func (s *updateSink) Emit(event output.Event) {
	if s == nil {
		return
	}
	if !s.enqueue(updateQueueItem{event: event}) {
		return
	}
	s.trackActiveCall(event)
}

// emitUpdate queues one protocol-owned session update behind the events
// accepted so far, preserving order with translated updates. A tool_call_update
// carrying diff content is queued only while its call id is in flight; the
// sender then routes it to the session of the agent that owns the call.
func (s *updateSink) emitUpdate(update sdk.SessionUpdate) {
	if s == nil {
		return
	}
	agentID, ok := s.diffOwner(&update)
	if !ok {
		return
	}
	s.enqueue(updateQueueItem{update: &update, agentID: agentID})
}

func (s *updateSink) enqueue(item updateQueueItem) bool {
	if s.ctx.Err() != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return false
	}
	s.queue = append(s.queue, item)
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return true
}

// flush enqueues a barrier behind every event accepted so far and waits until
// the sender goroutine has delivered their updates, including title
// notifications. It returns nil at the barrier, or the sink stop cause or ctx
// cause if either finishes first.
func (s *updateSink) flush(ctx context.Context) error {
	barrier := make(chan struct{})
	if !s.enqueue(updateQueueItem{barrier: barrier}) {
		return s.stopCause()
	}
	select {
	case <-barrier:
		return nil
	case <-s.ctx.Done():
		return s.flushStopped(barrier)
	case <-s.done:
		return s.flushStopped(barrier)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (s *updateSink) flushStopped(barrier <-chan struct{}) error {
	select {
	case <-barrier:
		return nil
	default:
		return s.stopCause()
	}
}

func (s *updateSink) stopCause() error {
	if cause := context.Cause(s.ctx); cause != nil {
		return cause
	}
	return errUpdateSinkClosed
}

// cancel stops accepting events and cancels in-flight client calls. It does
// not wait for the sender goroutine; call join or close to wait.
func (s *updateSink) cancel() {
	s.cancelFn(errUpdateSinkClosed)
}

// join waits for the sender goroutine to stop. It returns nil once stopped, or
// ctx's cause if ctx finishes first.
func (s *updateSink) join(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// close cancels the sink and waits for its sender goroutine to stop. It does
// not flush queued updates; call flush before close when earlier updates must
// reach the client.
func (s *updateSink) close(ctx context.Context) error {
	s.cancel()
	err := s.join(ctx)
	s.clearDiffTracking()
	return err
}

func (s *updateSink) run() {
	defer close(s.done)
	for {
		batch := s.takeQueue()
		if len(batch) == 0 {
			select {
			case <-s.ctx.Done():
				return
			case <-s.wake:
				continue
			}
		}
		for _, item := range batch {
			if s.ctx.Err() != nil {
				return
			}
			s.processItem(item)
		}
	}
}

func (s *updateSink) takeQueue() []updateQueueItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return nil
	}
	batch := s.queue
	s.queue = nil
	return batch
}

func (s *updateSink) processItem(item updateQueueItem) {
	if item.barrier != nil {
		close(item.barrier)
		return
	}
	if item.update != nil {
		s.sendQueuedUpdate(*item.update, item.agentID)
		return
	}
	s.processEvent(item.event)
}

func (s *updateSink) processEvent(event output.Event) {
	if event.Scope.AgentID != "" {
		s.processScopedEvent(event)
		return
	}
	if s.suppressReplay {
		switch event.Type {
		case output.EventTypeReplayStarted:
			s.droppingReplay = true
			return
		case output.EventTypeReplayFinished:
			s.droppingReplay = false
			return
		}
		if s.droppingReplay {
			s.releaseActiveCall(event)
			return
		}
	}
	s.releaseActiveCall(event)
	s.sendSubagentUpdates(s.delegations.Handle(event))
	if update, ok := translateToolEvent(event); ok && !s.toolFinishSuppressed(event) {
		s.sendUpdate(s.attachDiffContent(s.sessionID, update))
	}
	for _, update := range s.translator.translate(event, s.caps) {
		s.sendUpdate(update)
	}
	if submissionAcknowledged(event) {
		s.notifyTitle()
	}
	if s.onEvent != nil {
		s.onEvent(event)
	}
}

func (s *updateSink) notifyTitle() {
	if s.title == nil || s.ctx.Err() != nil {
		return
	}
	title := strings.TrimSpace(s.title())
	if title == "" || title == s.lastTitle || s.ctx.Err() != nil {
		return
	}
	s.lastTitle = title
	info := &sdk.SessionSessionInfoUpdate{SessionUpdate: "session_info_update"}
	info.SetTitle(title)
	s.sendUpdate(sdk.SessionUpdate{SessionInfoUpdate: info})
}

func (s *updateSink) sendUpdate(update sdk.SessionUpdate) {
	s.sendUpdateTo(s.sessionID, update)
}

// sendUpdateTo sends update on sessionID, the parent or one of its child sessions.
func (s *updateSink) sendUpdateTo(sessionID sdk.SessionId, update sdk.SessionUpdate) {
	if s.ctx.Err() != nil {
		return
	}
	// Session updates are best-effort; connection failure stops the sink via
	// s.ctx rather than surfacing here.
	_ = s.client.SessionUpdate(s.ctx, sdk.SessionNotification{
		SessionId: sessionID,
		Update:    update,
	})
}

func submissionAcknowledged(event output.Event) bool {
	switch event.Type {
	case output.EventTypeUserInput:
		input, ok := event.Payload.(output.UserInputEvent)
		return ok && input.SubmissionID != ""
	case output.EventTypeSteerReceived:
		steer, ok := event.Payload.(output.SteerReceivedEvent)
		if !ok {
			return false
		}
		for _, id := range steer.SubmissionIDs {
			if id != "" {
				return true
			}
		}
	}
	return false
}
