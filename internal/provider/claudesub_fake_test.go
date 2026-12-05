package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// claudeSubFakeConn is an in-memory claudeSubConn for tests. Send records lines
// and, when responder is set, pushes scripted events for the router to read.
// Close models the production contract: it is bounded (closeDelay) and closes
// Events. Pushes are serialized with that close, and one blocked on a full
// buffer is released instead of left sending on a closed channel.
type claudeSubFakeConn struct {
	mu         sync.Mutex
	sent       [][]byte
	events     chan claudeSubEvent
	err        error
	closed     bool
	forceClose bool
	sendErr    error
	sendBlock  chan struct{} // when non-nil, Send waits for it before recording
	closeDelay time.Duration // models a bounded Close; Events closes afterwards
	closeErr   error         // when set, Close reports local shutdown did not complete
	responder  func(line []byte) []claudeSubEvent
	// exitAfterSend makes Send close the process right after it pushes the
	// responder's events. It models a CLI that exits just after it answered.
	exitAfterSend bool

	releaseOnce sync.Once
	releaseSend chan struct{} // closed by Close/ForceClose to release a blocked Send
	stopOnce    sync.Once
	stopPushes  chan struct{} // closed by Close/ForceClose to release a blocked push
	pushMu      sync.Mutex    // serializes pushes with the Events close
	drainOnce   sync.Once
	drained     chan struct{} // closed on the first Err call (the router's control.close)

	shutdownMu    sync.Mutex
	shutdownCalls []error // causes passed to RequestShutdown
}

func newClaudeSubFakeConn() *claudeSubFakeConn {
	return &claudeSubFakeConn{
		events:      make(chan claudeSubEvent, claudeSubEventBuffer),
		releaseSend: make(chan struct{}),
		stopPushes:  make(chan struct{}),
		drained:     make(chan struct{}),
	}
}

func (f *claudeSubFakeConn) Send(line []byte) error {
	f.mu.Lock()
	block := f.sendBlock
	sendErr := f.sendErr
	f.mu.Unlock()

	if block != nil {
		select {
		case <-block:
		case <-f.releaseSend:
			return errors.New("fake connection closed during send")
		}
	}
	if sendErr != nil {
		return sendErr
	}

	cp := make([]byte, len(line))
	copy(cp, line)
	f.mu.Lock()
	f.sent = append(f.sent, cp)
	responder := f.responder
	f.mu.Unlock()

	if responder != nil {
		for _, ev := range responder(cp) {
			f.push(ev)
		}
	}
	f.mu.Lock()
	exit := f.exitAfterSend
	f.exitAfterSend = false
	f.mu.Unlock()
	if exit {
		return f.shutdown(context.Background())
	}
	return nil
}

func (f *claudeSubFakeConn) Events() <-chan claudeSubEvent { return f.events }

func (f *claudeSubFakeConn) Err() error {
	// In discovery the only caller is the router's control.close, so observing
	// this proves the router drained its control and returned.
	f.drainOnce.Do(func() { close(f.drained) })
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *claudeSubFakeConn) Close(ctx context.Context) error {
	return f.shutdown(ctx)
}

func (f *claudeSubFakeConn) ForceClose(ctx context.Context) error {
	f.mu.Lock()
	f.forceClose = true
	f.mu.Unlock()
	return f.shutdown(ctx)
}

// RequestShutdown records the non-blocking fatal handoff. It never blocks.
func (f *claudeSubFakeConn) RequestShutdown(cause error) {
	f.shutdownMu.Lock()
	f.shutdownCalls = append(f.shutdownCalls, cause)
	f.shutdownMu.Unlock()
}

func (f *claudeSubFakeConn) shutdown(ctx context.Context) error {
	// Release a blocked Send first, exactly like a real forced stdin close.
	f.releaseOnce.Do(func() { close(f.releaseSend) })

	f.mu.Lock()
	delay := f.closeDelay
	cerr := f.closeErr
	f.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("fake close did not complete: %w", ctx.Err())
		}
	}
	if cerr != nil {
		return cerr
	}

	// Release a blocked push, then wait for any push already in flight, so the
	// close below can never race a send on Events.
	f.stopOnce.Do(func() { close(f.stopPushes) })
	f.pushMu.Lock()
	defer f.pushMu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.events)
	}
	return nil
}

func (f *claudeSubFakeConn) isForceClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forceClose
}

func (f *claudeSubFakeConn) shutdownRequests() []error {
	f.shutdownMu.Lock()
	defer f.shutdownMu.Unlock()
	return append([]error(nil), f.shutdownCalls...)
}

// push queues an event for the router. A push with no room to queue waits for
// space or for Close to release it, and a push after Close is dropped, so no
// push can send on the closed channel.
func (f *claudeSubFakeConn) push(ev claudeSubEvent) {
	f.pushMu.Lock()
	defer f.pushMu.Unlock()
	// Drop the event first: a send on an already closed Events panics even when
	// it sits in a select, and stopPushes is closed before Events is.
	select {
	case <-f.stopPushes:
		return
	default:
	}
	// Queue when there is room: a two-way select would also pick the closed
	// stopPushes case and drop an event that fits.
	select {
	case f.events <- ev:
		return
	default:
	}
	select {
	case f.events <- ev:
	case <-f.stopPushes:
	}
}

func (f *claudeSubFakeConn) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *claudeSubFakeConn) sentLines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.sent))
	for i, line := range f.sent {
		out[i] = string(line)
	}
	return out
}

// exitAfterNextSend makes the fake process exit right after the next Send has
// pushed its responder's events, so a closing event channel never races a push.
func (f *claudeSubFakeConn) exitAfterNextSend() {
	f.mu.Lock()
	f.exitAfterSend = true
	f.mu.Unlock()
}

// waitSent blocks until at least n lines have been sent and returns them all.
func (f *claudeSubFakeConn) waitSent(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if lines := f.sentLines(); len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			t.Fatalf("conn sent %d lines, want at least %d", len(f.sentLines()), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// newClaudeSubTestControl creates a control and stops its writer goroutine when
// the test ends.
func newClaudeSubTestControl(t *testing.T, conn claudeSubConn) *claudeSubControl {
	t.Helper()
	control := newClaudeSubControl(conn)
	t.Cleanup(control.close)
	return control
}

// claudeSubSuccessEvent builds a successful control_response event.
func claudeSubSuccessEvent(requestID string, response json.RawMessage) claudeSubEvent {
	inner := map[string]any{"subtype": "success", "request_id": requestID}
	if response != nil {
		inner["response"] = response
	}
	raw, _ := json.Marshal(map[string]any{"type": "control_response", "response": inner})
	return claudeSubEvent{Type: "control_response", Raw: raw}
}

// claudeSubErrorEvent builds an error control_response event.
func claudeSubErrorEvent(requestID, msg string) claudeSubEvent {
	raw, _ := json.Marshal(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "error",
			"request_id": requestID,
			"error":      msg,
		},
	})
	return claudeSubEvent{Type: "control_response", Raw: raw}
}

// claudeSubSubtypeEvent builds a control_response event with an arbitrary
// subtype and no payload.
func claudeSubSubtypeEvent(requestID, subtype string) claudeSubEvent {
	raw, _ := json.Marshal(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    subtype,
			"request_id": requestID,
		},
	})
	return claudeSubEvent{Type: "control_response", Raw: raw}
}

// claudeSubSentControlRequest decodes a sent control_request line into its id
// and request object. It must run on the test goroutine.
func claudeSubSentControlRequest(t *testing.T, line string) (string, map[string]any) {
	t.Helper()
	var envelope struct {
		RequestID string         `json:"request_id"`
		Request   map[string]any `json:"request"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &envelope); err != nil {
		t.Fatalf("decode sent line %q: %v", line, err)
	}
	return envelope.RequestID, envelope.Request
}
