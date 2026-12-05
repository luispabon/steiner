package provider

// Regression tests for the fake connection's send/close synchronization: a push
// blocked on a full buffer is released by Close, Close is idempotent under
// concurrency, and the Events channel never receives a send after its close.

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// claudeSubFakeWaitPushBlocked waits until a push goroutine holds pushMu with a
// full buffer. push holds pushMu across its send, so a held lock means the
// sender is blocked or about to block, never that it queued and returned.
func claudeSubFakeWaitPushBlocked(t *testing.T, f *claudeSubFakeConn) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if !f.pushMu.TryLock() {
			return
		}
		f.pushMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("push did not reach the blocked send")
		}
		runtime.Gosched()
	}
}

// claudeSubFakeWantEvents drains Events and asserts the events arrive in order,
// then that the channel is closed. Every receive is bounded.
func claudeSubFakeWantEvents(t *testing.T, f *claudeSubFakeConn, want []string) {
	t.Helper()
	for i, name := range want {
		select {
		case ev := <-f.Events():
			if ev.Type != name {
				t.Fatalf("event %d = %q, want %q", i, ev.Type, name)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("event %d (%q) missing", i, name)
		}
	}
	select {
	case ev, ok := <-f.Events():
		if ok {
			t.Fatalf("event %q after the expected ones, want a closed channel", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Events did not close")
	}
}

// TestClaudeSubFakeConnCloseReleasesBlockedPush proves Close releases a push
// blocked on a full buffer instead of closing Events under it, and that the
// buffered events still arrive in order afterwards.
func TestClaudeSubFakeConnCloseReleasesBlockedPush(t *testing.T) {
	f := newClaudeSubFakeConn()
	want := make([]string, 0, claudeSubEventBuffer)
	for i := range claudeSubEventBuffer {
		name := fmt.Sprintf("buffered-%d", i)
		f.push(claudeSubEvent{Type: name})
		want = append(want, name)
	}

	pushed := make(chan any, 1)
	go func() {
		defer func() { pushed <- recover() }()
		f.push(claudeSubEvent{Type: "overflow"})
	}()
	claudeSubFakeWaitPushBlocked(t, f)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := f.Close(ctx); err != nil {
		t.Fatalf("close with a blocked push: %v", err)
	}
	select {
	case panicked := <-pushed:
		if panicked != nil {
			t.Fatalf("blocked push panicked: %v", panicked)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close did not release the blocked push")
	}

	claudeSubFakeWantEvents(t, f, want)
}

// TestClaudeSubFakeConnConcurrentCloseIsIdempotent proves repeated and
// concurrent shutdowns complete without closing Events twice.
func TestClaudeSubFakeConnConcurrentCloseIsIdempotent(t *testing.T) {
	f := newClaudeSubFakeConn()
	f.push(claudeSubEvent{Type: "queued"})

	const closers = 8
	results := make(chan error, closers)
	for range closers {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			results <- f.Close(ctx)
		}()
	}
	for range closers {
		select {
		case err := <-results:
			if err != nil {
				t.Errorf("concurrent close: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent close did not return")
		}
	}

	claudeSubFakeWantEvents(t, f, []string{"queued"})
}

// TestClaudeSubFakeConnPushAndCloseConcurrentlyKeepsOrder races pushes against
// Close: no push may panic, every push must return, and the events that were
// queued must still arrive in per-sender order.
func TestClaudeSubFakeConnPushAndCloseConcurrentlyKeepsOrder(t *testing.T) {
	f := newClaudeSubFakeConn()
	const senders, perSender = 4, 32

	panics := make(chan any, senders)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for s := range senders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { panics <- recover() }()
			<-start
			for i := range perSender {
				f.push(claudeSubEvent{Type: fmt.Sprintf("%d:%d", s, i)})
			}
		}()
	}
	close(start)

	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		closed <- f.Close(ctx)
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pushes did not return after close")
	}
	close(panics)
	for panicked := range panics {
		if panicked != nil {
			t.Fatalf("push panicked: %v", panicked)
		}
	}
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close during pushes: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close did not return")
	}

	last := make([]int, senders)
	for i := range last {
		last[i] = -1
	}
	for {
		select {
		case ev, ok := <-f.Events():
			if !ok {
				return
			}
			sender, index := claudeSubFakeEventIndex(t, ev.Type)
			if index <= last[sender] {
				t.Fatalf("event %q arrived after %d from sender %d, want increasing order", ev.Type, last[sender], sender)
			}
			last[sender] = index
		case <-time.After(2 * time.Second):
			t.Fatal("Events did not close after the pushes")
		}
	}
}

// claudeSubFakeEventIndex decodes a "sender:index" event type.
func claudeSubFakeEventIndex(t *testing.T, name string) (int, int) {
	t.Helper()
	senderText, indexText, ok := strings.Cut(name, ":")
	if !ok {
		t.Fatalf("event type %q is not sender:index", name)
	}
	sender, err := strconv.Atoi(senderText)
	if err != nil {
		t.Fatalf("event type %q: %v", name, err)
	}
	index, err := strconv.Atoi(indexText)
	if err != nil {
		t.Fatalf("event type %q: %v", name, err)
	}
	return sender, index
}

// TestClaudeSubFakeConnExitAfterSendQueuesBatch pins the crash helper's
// semantics: a process that exits right after Send answers still leaves the
// whole scripted batch readable before Events closes.
func TestClaudeSubFakeConnExitAfterSendQueuesBatch(t *testing.T) {
	f := newClaudeSubFakeConn()
	f.mu.Lock()
	f.responder = func([]byte) []claudeSubEvent {
		return []claudeSubEvent{{Type: "one"}, {Type: "two"}, {Type: "three"}}
	}
	f.mu.Unlock()
	f.exitAfterNextSend()

	if err := f.Send([]byte(`{"type":"user"}`)); err != nil {
		t.Fatalf("send: %v", err)
	}
	if !f.isClosed() {
		t.Fatal("exit after send left the connection open")
	}
	claudeSubFakeWantEvents(t, f, []string{"one", "two", "three"})
}
