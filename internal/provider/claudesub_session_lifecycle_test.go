package provider

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// claudeSubLogRecord is one captured structured log record.
type claudeSubLogRecord struct {
	level   slog.Level
	message string
	attrs   []slog.Attr
}

// claudeSubLogCapture collects slog records for a test.
type claudeSubLogCapture struct {
	mu      sync.Mutex
	records []claudeSubLogRecord
}

func (c *claudeSubLogCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *claudeSubLogCapture) Handle(_ context.Context, r slog.Record) error {
	rec := claudeSubLogRecord{level: r.Level, message: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs = append(rec.attrs, a)
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, rec)
	c.mu.Unlock()
	return nil
}

func (c *claudeSubLogCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *claudeSubLogCapture) WithGroup(string) slog.Handler      { return c }

func (c *claudeSubLogCapture) errorRecordCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, rec := range c.records {
		if rec.level == slog.LevelError {
			n++
		}
	}
	return n
}

func (c *claudeSubLogCapture) hasError(err error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rec := range c.records {
		if rec.level != slog.LevelError {
			continue
		}
		for _, attr := range rec.attrs {
			if attr.Key != "error" {
				continue
			}
			if got, ok := attr.Value.Any().(error); ok && errors.Is(got, err) {
				return true
			}
		}
	}
	return false
}

// captureClaudeSubSlog redirects the default slog logger to a capture for the
// duration of the test.
func captureClaudeSubSlog(t *testing.T) *claudeSubLogCapture {
	t.Helper()
	capture := &claudeSubLogCapture{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return capture
}

// newClaudeSubTestBareSession builds a session with initialized cleanup jobs
// and no router, for direct lifecycle helper tests.
func newClaudeSubTestBareSession(p *ClaudeSubscriptionPool, conn claudeSubConn) *claudeSubSession {
	return &claudeSubSession{
		pool:        p,
		conn:        conn,
		removeJob:   p.newCleanupJob(),
		hostJob:     p.newCleanupJob(),
		teardownJob: p.newCleanupJob(),
	}
}

// TestClaudeSubSessionOverageReporterDoesNotBlock proves the overage observer
// returns without waiting for its cleanup reporter: the reporter runs on the
// observer's own goroutine and may block without holding the event router.
func TestClaudeSubSessionOverageReporterDoesNotBlock(t *testing.T) {
	closeErr := errors.New("overage close failed")
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	s, err := pool.acquire(context.Background(), "overage", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(s)
	spawner.call(t, 0).Conn.closeErr = closeErr

	entered := make(chan struct{})
	reporterDone := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseReporter := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseReporter)
	reported := make(chan error, 1)
	s.reportCleanup = func(err error) {
		reported <- err
		close(entered)
		<-release
		close(reporterDone)
	}

	overage := claudeSubDecodeEvents(t, "rate_limit_overage.jsonl")[0]
	returned := make(chan struct{})
	go func() {
		s.observeEvent(overage)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("observeEvent blocked on the cleanup reporter")
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup reporter was never called")
	}
	if got := <-reported; !errors.Is(got, closeErr) {
		t.Fatalf("reported error = %v, want %v", got, closeErr)
	}
	// The reporter is still blocked; Close must still return its published
	// result because the reporter runs after the overage goroutine joined Close.
	if got := pool.Close(); !errors.Is(got, closeErr) {
		t.Fatalf("pool Close = %v, want %v", got, closeErr)
	}
	releaseReporter()
	select {
	case <-reporterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup reporter did not finish after release")
	}
}

// TestClaudeSubSessionReportOverageClose covers the reporter's nil-result skip,
// nil-reporter skip, and non-nil forwarding branches.
func TestClaudeSubSessionReportOverageClose(t *testing.T) {
	closeErr := errors.New("close failed")

	t.Run("nil result is skipped", func(t *testing.T) {
		calls := 0
		s := &claudeSubSession{reportCleanup: func(error) { calls++ }}
		s.reportOverageClose(nil)
		if calls != 0 {
			t.Fatalf("reporter called %d times for a nil result, want 0", calls)
		}
	})

	t.Run("nil reporter is skipped", func(t *testing.T) {
		capture := captureClaudeSubSlog(t)
		s := &claudeSubSession{}
		s.reportOverageClose(closeErr)
		if got := capture.errorRecordCount(); got != 0 {
			t.Fatalf("error records = %d, want 0 for a nil reporter", got)
		}
	})

	t.Run("non-nil result reaches reporter", func(t *testing.T) {
		var got []error
		s := &claudeSubSession{reportCleanup: func(err error) { got = append(got, err) }}
		s.reportOverageClose(closeErr)
		if len(got) != 1 || !errors.Is(got[0], closeErr) {
			t.Fatalf("reported errors = %v, want one %v", got, closeErr)
		}
	})
}

// TestClaudeSubSessionStopSessionTransport proves the helper chooses Close or
// ForceClose, reports a transport error, and skips a nil connection.
func TestClaudeSubSessionStopSessionTransport(t *testing.T) {
	t.Run("nil conn", func(t *testing.T) {
		s := &claudeSubSession{}
		if errs := s.stopSessionTransport(context.Background(), true); len(errs) != 0 {
			t.Fatalf("stopSessionTransport() = %v, want nil", errs)
		}
	})

	closeErr := errors.New("transport close failed")
	cases := []struct {
		name     string
		force    bool
		closeErr error
	}{
		{name: "close", force: false},
		{name: "force close", force: true},
		{name: "close error", force: false, closeErr: closeErr},
		{name: "force close error", force: true, closeErr: closeErr},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := newClaudeSubFakeConn()
			conn.closeErr = tc.closeErr
			s := &claudeSubSession{conn: conn}
			errs := s.stopSessionTransport(context.Background(), tc.force)
			if tc.closeErr == nil {
				if len(errs) != 0 {
					t.Fatalf("stopSessionTransport() = %v, want nil", errs)
				}
				if !conn.isClosed() {
					t.Fatal("transport was not closed")
				}
			} else {
				if len(errs) != 1 || !errors.Is(errs[0], tc.closeErr) {
					t.Fatalf("stopSessionTransport() = %v, want [%v]", errs, tc.closeErr)
				}
			}
			if got := conn.isForceClosed(); got != tc.force {
				t.Fatalf("ForceClose called = %v, want %v", got, tc.force)
			}
		})
	}
}

// TestClaudeSubSessionJoinSessionJobs covers the helper's router, control
// writer, queue and MCP host joins, including deadline failures.
func TestClaudeSubSessionJoinSessionJobs(t *testing.T) {
	t.Run("joins stopped router and writer and closes queue", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		routerDone := make(chan struct{})
		close(routerDone)
		writerDone := make(chan struct{})
		close(writerDone)
		q := newClaudeSubQueue()
		hostJob := pool.newCleanupJob()
		s := &claudeSubSession{
			pool:       pool,
			routerDone: routerDone,
			queue:      q,
			control:    &claudeSubControl{writerDone: writerDone},
			host:       &claudeSubMCPHost{},
			hostJob:    hostJob,
		}
		hostCalled := false
		s.closeHost = func(h *claudeSubMCPHost) error {
			hostCalled = h == s.host
			return nil
		}
		if errs := s.joinSessionJobs(context.Background()); len(errs) != 0 {
			t.Fatalf("joinSessionJobs() = %v, want nil", errs)
		}
		q.mu.Lock()
		closed := q.closed
		q.mu.Unlock()
		if !closed {
			t.Fatal("joinSessionJobs did not close the event queue")
		}
		if !hostCalled {
			t.Fatal("joinSessionJobs did not close the MCP host")
		}
		if !claudeSubJobDone(hostJob) || hostJob.err != nil {
			t.Fatalf("host job done = %v, err = %v; want done with nil", claudeSubJobDone(hostJob), hostJob.err)
		}
	})

	t.Run("reports router and control writer that miss the deadline", func(t *testing.T) {
		q := newClaudeSubQueue()
		s := &claudeSubSession{
			routerDone: make(chan struct{}),
			queue:      q,
			control:    &claudeSubControl{writerDone: make(chan struct{})},
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		errs := s.joinSessionJobs(ctx)
		if len(errs) != 2 {
			t.Fatalf("joinSessionJobs() = %v, want two deadline errors", errs)
		}
		for _, err := range errs {
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want context.Canceled", err)
			}
		}
		joined := errors.Join(errs...).Error()
		if !strings.Contains(joined, "stop claude_subscription router") {
			t.Errorf("errors %q lack the router message", joined)
		}
		if !strings.Contains(joined, "stop claude_subscription control writer") {
			t.Errorf("errors %q lack the control writer message", joined)
		}
		q.mu.Lock()
		closed := q.closed
		q.mu.Unlock()
		if !closed {
			t.Fatal("joinSessionJobs did not close the event queue after a timeout")
		}
	})

	t.Run("reports MCP host close failure", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		hostErr := errors.New("host close failed")
		job := pool.newCleanupJob()
		s := &claudeSubSession{pool: pool, host: &claudeSubMCPHost{}, hostJob: job}
		s.closeHost = func(*claudeSubMCPHost) error { return hostErr }
		errs := s.joinSessionJobs(context.Background())
		if len(errs) != 1 || !errors.Is(errs[0], hostErr) {
			t.Fatalf("joinSessionJobs() = %v, want the host failure", errs)
		}
		if !strings.Contains(errs[0].Error(), "stop claude_subscription mcp host") {
			t.Fatalf("error = %q, want the MCP host message", errs[0])
		}
	})

	t.Run("reports MCP host close that misses the deadline", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseHost := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseHost)
		job := pool.newCleanupJob()
		s := &claudeSubSession{pool: pool, host: &claudeSubMCPHost{}, hostJob: job}
		s.closeHost = func(*claudeSubMCPHost) error {
			close(entered)
			<-release
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		errs := s.joinSessionJobs(ctx)
		if len(errs) != 1 || !errors.Is(errs[0], errClaudeSubTeardownIncomplete) {
			t.Fatalf("joinSessionJobs() = %v, want the incomplete-teardown error", errs)
		}
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("MCP host close never entered")
		}
		releaseHost()
		select {
		case <-job.done:
		case <-time.After(2 * time.Second):
			t.Fatal("MCP host close job did not complete after release")
		}
	})
}

// claudeSubOrderConn records the ForceClose call before delegating, so a test
// can make the router's completion depend on the transport being stopped first.
type claudeSubOrderConn struct {
	*claudeSubFakeConn
	beforeForceClose func()
}

func (c *claudeSubOrderConn) ForceClose(ctx context.Context) error {
	if c.beforeForceClose != nil {
		c.beforeForceClose()
	}
	return c.claudeSubFakeConn.ForceClose(ctx)
}

// TestClaudeSubSessionTeardownStopsTransportBeforeJoiningRouter pins teardown's
// ordering: the router only completes after the transport is stopped, so joining
// the router first would hit the deadline and fail teardown.
func TestClaudeSubSessionTeardownStopsTransportBeforeJoiningRouter(t *testing.T) {
	pool := newClaudeSubTestShutdownPool(t)
	routerDone := make(chan struct{})
	conn := &claudeSubOrderConn{
		claudeSubFakeConn: newClaudeSubFakeConn(),
		beforeForceClose:  func() { close(routerDone) },
	}
	s := newClaudeSubTestBareSession(pool, conn)
	s.gone = make(chan struct{})
	s.stop = make(chan struct{})
	s.routerDone = routerDone

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if err := s.forceClose(ctx); err != nil {
		t.Fatalf("forceClose = %v; teardown must stop the transport before joining the router", err)
	}
	if !conn.isForceClosed() {
		t.Fatal("teardown did not force-close the transport")
	}
	select {
	case <-routerDone:
	default:
		t.Fatal("router had not completed when teardown returned")
	}
}

// TestClaudeSubSessionTeardownRecordsProcErrBeforeRemoval pins that the
// process-level teardown result is recorded before directory removal starts, so
// removal observes the real procErr rather than its zero value.
func TestClaudeSubSessionTeardownRecordsProcErrBeforeRemoval(t *testing.T) {
	pool := newClaudeSubTestShutdownPool(t)
	transportErr := errors.New("transport close failed")
	conn := newClaudeSubFakeConn()
	conn.closeErr = transportErr
	s := newClaudeSubTestBareSession(pool, conn)
	s.gone = make(chan struct{})
	s.stop = make(chan struct{})
	s.dir = "claude-sub-test-dir"
	observed := make(chan error, 1)
	s.removeAll = func(string) error {
		observed <- s.procErr
		return nil
	}

	err := s.forceClose(context.Background())
	if !errors.Is(err, transportErr) {
		t.Fatalf("forceClose = %v, want the transport failure", err)
	}
	select {
	case got := <-observed:
		if !errors.Is(got, transportErr) {
			t.Fatalf("removeAll observed procErr = %v, want the transport failure", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("directory removal was never called")
	}
}
