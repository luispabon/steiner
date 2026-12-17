package provider

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// newClaudeSubTestShutdownPool builds a pool without a reaper goroutine, in
// the closing state that shutdown helpers run in. Its reaperDone is already
// closed, so joinShutdownJobs can join it without a running reaper.
func newClaudeSubTestShutdownPool(t *testing.T) *ClaudeSubscriptionPool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	p := &ClaudeSubscriptionPool{
		sessions:   map[string]*claudeSubSession{},
		startups:   map[*claudeSubStartup]struct{}{},
		state:      claudeSubPoolClosing,
		ctx:        ctx,
		cancel:     cancel,
		done:       make(chan struct{}),
		stopReaper: make(chan struct{}),
		reaperDone: make(chan struct{}),
	}
	close(p.reaperDone)
	t.Cleanup(cancel)
	return p
}

// TestClaudeSubPoolLogOverageCloseError proves the overage close reporter skips
// a nil result and logs a non-nil result as one structured error record.
func TestClaudeSubPoolLogOverageCloseError(t *testing.T) {
	capture := captureClaudeSubSlog(t)
	pool := newClaudeSubTestShutdownPool(t)

	pool.logOverageCloseError(nil)
	if got := capture.errorRecordCount(); got != 0 {
		t.Fatalf("error records after nil = %d, want 0", got)
	}

	closeErr := errors.New("overage close failed")
	pool.logOverageCloseError(closeErr)
	if got := capture.errorRecordCount(); got != 1 {
		t.Fatalf("error records = %d, want 1", got)
	}
	if !capture.hasError(closeErr) {
		t.Fatalf("logged error records do not carry %v", closeErr)
	}
}

// TestClaudeSubPoolJoinShutdownJobs covers the shutdown join helper directly:
// force-closing sessions, joining startups and tracked jobs, retaining failed
// teardown ownership, and marking the shutdown incomplete when a wait misses its
// deadline.
func TestClaudeSubPoolJoinShutdownJobs(t *testing.T) {
	t.Run("joins sessions startups and jobs", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		conn := newClaudeSubFakeConn()
		s := newClaudeSubTestBareSession(pool, conn)
		st := &claudeSubStartup{stop: func() {}, done: make(chan struct{})}
		close(st.done)
		cliJob := pool.newCleanupJob()
		pool.trackJob(cliJob)
		cliJob.finish(nil)
		authJob := pool.newCleanupJob()
		pool.trackJob(authJob)
		authJob.finish(nil)

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		pool.joinShutdownJobs(ctx, []*claudeSubSession{s}, []*claudeSubStartup{st}, cliJob, authJob)

		if !conn.isForceClosed() {
			t.Fatal("joinShutdownJobs did not force-close the session transport")
		}
		pool.mu.Lock()
		unresolved := len(pool.unresolved)
		incomplete := pool.cleanupIncomplete
		pool.mu.Unlock()
		if unresolved != 0 {
			t.Fatalf("pool retained %d unresolved sessions, want 0", unresolved)
		}
		if incomplete {
			t.Fatal("joinShutdownJobs marked a settled shutdown incomplete")
		}
	})

	t.Run("session teardown errors retain ownership", func(t *testing.T) {
		cases := []struct {
			name           string
			closeErr       error
			wantIncomplete bool
		}{
			{name: "settled error", closeErr: errors.New("session teardown failed"), wantIncomplete: false},
			{name: "uncertain error", closeErr: context.DeadlineExceeded, wantIncomplete: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pool := newClaudeSubTestShutdownPool(t)
				conn := newClaudeSubFakeConn()
				conn.closeErr = tc.closeErr
				s := newClaudeSubTestBareSession(pool, conn)

				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				pool.joinShutdownJobs(ctx, []*claudeSubSession{s}, nil, nil, nil)

				pool.mu.Lock()
				unresolved := append([]claudeSubUnresolved(nil), pool.unresolved...)
				incomplete := pool.cleanupIncomplete
				pool.mu.Unlock()
				if len(unresolved) != 1 {
					t.Fatalf("pool retained %d unresolved sessions, want 1", len(unresolved))
				}
				if unresolved[0].session != s || !errors.Is(unresolved[0].err, tc.closeErr) {
					t.Fatalf("unresolved = {%v, %v}, want session and %v", unresolved[0].session, unresolved[0].err, tc.closeErr)
				}
				if incomplete != tc.wantIncomplete {
					t.Fatalf("cleanupIncomplete = %v, want %v", incomplete, tc.wantIncomplete)
				}
			})
		}
	})

	t.Run("unsettled waits mark shutdown incomplete", func(t *testing.T) {
		cases := []struct {
			name  string
			setup func(*ClaudeSubscriptionPool) ([]*claudeSubStartup, *claudeSubJob, *claudeSubJob)
		}{
			{
				name: "startup",
				setup: func(*ClaudeSubscriptionPool) ([]*claudeSubStartup, *claudeSubJob, *claudeSubJob) {
					st := &claudeSubStartup{stop: func() {}, done: make(chan struct{})}
					return []*claudeSubStartup{st}, nil, nil
				},
			},
			{
				name: "cli job",
				setup: func(p *ClaudeSubscriptionPool) ([]*claudeSubStartup, *claudeSubJob, *claudeSubJob) {
					job := p.newCleanupJob()
					p.trackJob(job)
					return nil, job, nil
				},
			},
			{
				name: "auth job",
				setup: func(p *ClaudeSubscriptionPool) ([]*claudeSubStartup, *claudeSubJob, *claudeSubJob) {
					job := p.newCleanupJob()
					p.trackJob(job)
					return nil, nil, job
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pool := newClaudeSubTestShutdownPool(t)
				startups, cliJob, authJob := tc.setup(pool)
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				pool.joinShutdownJobs(ctx, nil, startups, cliJob, authJob)

				pool.mu.Lock()
				incomplete := pool.cleanupIncomplete
				pool.mu.Unlock()
				if !incomplete {
					t.Fatal("joinShutdownJobs did not mark an unsettled wait incomplete")
				}
			})
		}
	})
}

// TestClaudeSubPoolFinalizeShutdownResult covers result assembly directly: the
// ledger is joined, an unsettled job or retained removal job marks the shutdown
// incomplete, and the result is published with done and the closed state.
func TestClaudeSubPoolFinalizeShutdownResult(t *testing.T) {
	t.Run("joins settled cleanup job errors", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		cleanupErr := errors.New("cleanup failed")
		job := pool.newCleanupJob()
		pool.trackJob(job)
		job.finish(cleanupErr)

		pool.finalizeShutdownResult(context.Background())
		if !errors.Is(pool.closeErr, cleanupErr) {
			t.Fatalf("closeErr = %v, want the settled cleanup error", pool.closeErr)
		}
		if errors.Is(pool.closeErr, errClaudeSubPoolShutdownIncomplete) {
			t.Fatalf("closeErr = %v, want no incomplete-shutdown error", pool.closeErr)
		}
		if pool.state != claudeSubPoolClosed {
			t.Fatalf("pool state = %d, want closed", pool.state)
		}
		select {
		case <-pool.done:
		default:
			t.Fatal("finalizeShutdownResult did not close done")
		}
	})

	t.Run("unsettled cleanup job marks shutdown incomplete", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		job := pool.newCleanupJob()
		pool.trackJob(job)

		pool.finalizeShutdownResult(context.Background())
		if !errors.Is(pool.closeErr, errClaudeSubPoolShutdownIncomplete) {
			t.Fatalf("closeErr = %v, want the incomplete-shutdown error", pool.closeErr)
		}
		if !pool.cleanupIncomplete {
			t.Fatal("finalizeShutdownResult did not record the incomplete cleanup")
		}
	})

	t.Run("unsettled removal job of retained session marks shutdown incomplete", func(t *testing.T) {
		pool := newClaudeSubTestShutdownPool(t)
		teardownErr := errors.New("session teardown failed")
		removeErr := errors.New("session dir removal failed")
		conn := newClaudeSubFakeConn()
		conn.closeErr = teardownErr
		s := newClaudeSubTestBareSession(pool, conn)
		s.dir = t.TempDir()
		removeStarted := make(chan struct{})
		releaseRemove := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseRemove) }) }
		t.Cleanup(release)
		s.removeAll = func(string) error {
			close(removeStarted)
			<-releaseRemove
			return removeErr
		}

		// Start teardown with a context canceled once removal is in flight, then
		// retain the session unresolved as shutdown does after its deadline.
		teardownCtx, cancelTeardown := context.WithCancel(context.Background())
		teardownDone := make(chan error, 1)
		go func() { teardownDone <- s.forceClose(teardownCtx) }()
		select {
		case <-removeStarted:
		case <-time.After(2 * time.Second):
			cancelTeardown()
			t.Fatal("directory removal was never started")
		}
		cancelTeardown()
		var forceErr error
		select {
		case forceErr = <-teardownDone:
		case <-time.After(2 * time.Second):
			t.Fatal("forceClose did not return after teardown cancellation")
		}
		if !errors.Is(forceErr, teardownErr) || !errors.Is(forceErr, errClaudeSubDirCleanupIncomplete) {
			t.Fatalf("forceClose = %v, want the transport failure and incomplete directory cleanup", forceErr)
		}
		select {
		case <-s.removeJob.done:
			t.Fatal("removal job settled before the shutdown deadline")
		default:
		}
		pool.unresolved = append(pool.unresolved, claudeSubUnresolved{session: s, err: forceErr})

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		pool.finalizeShutdownResult(ctx)
		if !errors.Is(pool.closeErr, teardownErr) {
			t.Fatalf("closeErr = %v, want the retained teardown error joined", pool.closeErr)
		}
		if !errors.Is(pool.closeErr, errClaudeSubPoolShutdownIncomplete) {
			t.Fatalf("closeErr = %v, want the incomplete-shutdown error", pool.closeErr)
		}
		if errors.Is(pool.closeErr, removeErr) {
			t.Fatalf("closeErr = %v reports the unsettled removal error before it settled", pool.closeErr)
		}

		// Releasing removal after publication records its error durably without
		// changing the already-published close result.
		release()
		select {
		case <-s.removeJob.done:
		case <-time.After(2 * time.Second):
			t.Fatal("removal job did not settle after release")
		}
		if !errors.Is(s.removeJob.err, removeErr) {
			t.Fatalf("removal job err = %v, want %v", s.removeJob.err, removeErr)
		}
		if errors.Is(pool.closeErr, removeErr) {
			t.Fatalf("closeErr = %v changed to include the late removal error", pool.closeErr)
		}
	})
}
