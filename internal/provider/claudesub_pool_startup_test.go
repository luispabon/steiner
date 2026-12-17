package provider

import (
	"context"
	"errors"
	"testing"
	"time"
)

// newClaudeSubUnpublishedSession starts a session through the production
// startup path without publishing or returning it from acquire, so helpers that
// settle a startup can be called directly.
func newClaudeSubUnpublishedSession(t *testing.T, pool *ClaudeSubscriptionPool, spawner *claudeSubTestSpawner, key string) (*claudeSubSession, *claudeSubFakeConn) {
	t.Helper()
	before := spawner.callCount()
	s, err := startClaudeSubSession(context.Background(), pool, key, claudeSubTestSpec(), claudeSubCLI{Path: "/fake/claude"})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	if got := spawner.callCount(); got != before+1 {
		t.Fatalf("spawn count = %d, want %d", got, before+1)
	}
	conn := spawner.call(t, before).Conn
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.forceClose(ctx)
	})
	return s, conn
}

// registerClaudeSubTestStartup registers an in-flight startup so the settlement
// helpers can deregister and observe it.
func registerClaudeSubTestStartup(pool *ClaudeSubscriptionPool) *claudeSubStartup {
	st := &claudeSubStartup{stop: func() {}, done: make(chan struct{})}
	pool.mu.Lock()
	pool.startups[st] = struct{}{}
	pool.mu.Unlock()
	return st
}

// TestClaudeSubPoolAbortStartup covers abortStartup directly: it tears down the
// unpublished session, deregisters the startup, returns the cause, and joins
// any cleanup failure into the result and the pool's unresolved ownership.
func TestClaudeSubPoolAbortStartup(t *testing.T) {
	t.Run("cleanup succeeds", func(t *testing.T) {
		pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		s, conn := newClaudeSubUnpublishedSession(t, pool, spawner, "parent")
		st := registerClaudeSubTestStartup(pool)
		cause := errors.New("startup failed")

		got, err := pool.abortStartup(st, s, cause)
		if got != nil {
			t.Fatalf("abortStartup session = %v, want nil", got)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("abortStartup error = %v, want %v", err, cause)
		}
		if !conn.isForceClosed() {
			t.Fatal("abortStartup did not force-close the session")
		}
		if !s.isGone() {
			t.Fatal("abortStartup did not tear the session down")
		}
		pool.mu.Lock()
		_, registered := pool.startups[st]
		stErr := st.err
		unresolved := len(pool.unresolved)
		state := pool.state
		pool.mu.Unlock()
		if registered {
			t.Fatal("abortStartup left the startup registered")
		}
		if stErr != nil {
			t.Fatalf("startup err = %v, want nil", stErr)
		}
		if unresolved != 0 {
			t.Fatalf("pool retained %d unresolved sessions, want 0", unresolved)
		}
		if state != claudeSubPoolRunning {
			t.Fatalf("pool state = %d, want running", state)
		}
		assertClaudeSubStartupDone(t, st)
	})

	t.Run("cleanup failure is joined and retained", func(t *testing.T) {
		pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		s, conn := newClaudeSubUnpublishedSession(t, pool, spawner, "parent")
		cleanupErr := errors.New("local teardown failed")
		conn.closeErr = cleanupErr
		st := registerClaudeSubTestStartup(pool)
		cause := errors.New("startup failed")

		got, err := pool.abortStartup(st, s, cause)
		if got != nil {
			t.Fatalf("abortStartup session = %v, want nil", got)
		}
		if !errors.Is(err, cause) || !errors.Is(err, cleanupErr) {
			t.Fatalf("abortStartup error = %v, want %v joined with %v", err, cause, cleanupErr)
		}
		pool.mu.Lock()
		_, registered := pool.startups[st]
		stErr := st.err
		unresolved := append([]claudeSubUnresolved(nil), pool.unresolved...)
		pool.mu.Unlock()
		if registered {
			t.Fatal("abortStartup left the startup registered")
		}
		if !errors.Is(stErr, cleanupErr) {
			t.Fatalf("startup err = %v, want %v", stErr, cleanupErr)
		}
		if len(unresolved) != 1 || unresolved[0].session != s || !errors.Is(unresolved[0].err, cleanupErr) {
			t.Fatalf("unresolved = %v, want the session retained with %v", unresolved, cleanupErr)
		}
		assertClaudeSubStartupDone(t, st)
		if err := pool.Close(); !errors.Is(err, cleanupErr) {
			t.Fatalf("pool Close = %v, want the cleanup failure", err)
		}
	})
}

// TestClaudeSubPoolAdmitStartup covers admitStartup directly: atomic
// publication, the caller-cancellation abort path, and leasing an existing
// session when another startup already published the key.
func TestClaudeSubPoolAdmitStartup(t *testing.T) {
	t.Run("publishes and reserves the session", func(t *testing.T) {
		pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		s, _ := newClaudeSubUnpublishedSession(t, pool, spawner, "parent")
		if err := s.lockCall(context.Background()); err != nil {
			t.Fatalf("lockCall: %v", err)
		}
		st := registerClaudeSubTestStartup(pool)

		got, err := pool.admitStartup(context.Background(), st, "parent", s)
		if err != nil {
			t.Fatalf("admitStartup: %v", err)
		}
		if got != s {
			t.Fatalf("admitStartup session = %v, want %v", got, s)
		}
		select {
		case <-s.call:
			t.Fatal("admitStartup returned without holding the session's call token")
		default:
		}
		pool.mu.Lock()
		published := pool.sessions["parent"] == s
		sActive, pActive := s.active, pool.active
		_, registered := pool.startups[st]
		stErr := st.err
		state := pool.state
		pool.mu.Unlock()
		if !published {
			t.Fatal("admitStartup did not publish the session under its key")
		}
		if sActive != 1 || pActive != 1 {
			t.Fatalf("active counts = session %d pool %d, want 1 and 1", sActive, pActive)
		}
		if registered {
			t.Fatal("admitStartup left the startup registered")
		}
		if stErr != nil {
			t.Fatalf("startup err = %v, want nil", stErr)
		}
		if state != claudeSubPoolRunning {
			t.Fatalf("pool state = %d, want running", state)
		}
		assertClaudeSubStartupDone(t, st)
		pool.release(s)
	})

	t.Run("caller cancellation aborts with the caller error", func(t *testing.T) {
		pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		s, conn := newClaudeSubUnpublishedSession(t, pool, spawner, "parent")
		if err := s.lockCall(context.Background()); err != nil {
			t.Fatalf("lockCall: %v", err)
		}
		st := registerClaudeSubTestStartup(pool)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		got, err := pool.admitStartup(ctx, st, "parent", s)
		if got != nil {
			t.Fatalf("admitStartup session = %v, want nil", got)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("admitStartup error = %v, want context.Canceled", err)
		}
		if errors.Is(err, errClaudeSubPoolClosed) {
			t.Fatalf("admitStartup error = %v, want the caller cancellation only", err)
		}
		if !conn.isForceClosed() {
			t.Fatal("admitStartup did not tear down the canceled session")
		}
		pool.mu.Lock()
		published := len(pool.sessions)
		unresolved := len(pool.unresolved)
		_, registered := pool.startups[st]
		stErr := st.err
		state := pool.state
		pool.mu.Unlock()
		if published != 0 {
			t.Fatalf("pool published %d sessions, want 0", published)
		}
		if unresolved != 0 {
			t.Fatalf("pool retained %d unresolved sessions, want 0", unresolved)
		}
		if registered {
			t.Fatal("admitStartup left the startup registered")
		}
		if stErr != nil {
			t.Fatalf("startup err = %v, want nil", stErr)
		}
		if state != claudeSubPoolRunning {
			t.Fatalf("pool state = %d, want running", state)
		}
		assertClaudeSubStartupDone(t, st)
	})

	t.Run("duplicate key tears down locally and leases existing", func(t *testing.T) {
		pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		existing, existingConn := newClaudeSubUnpublishedSession(t, pool, spawner, "parent")
		pool.mu.Lock()
		pool.sessions["parent"] = existing
		pool.mu.Unlock()
		s, conn := newClaudeSubUnpublishedSession(t, pool, spawner, "parent")
		if err := s.lockCall(context.Background()); err != nil {
			t.Fatalf("lockCall: %v", err)
		}
		st := registerClaudeSubTestStartup(pool)

		got, err := pool.admitStartup(context.Background(), st, "parent", s)
		if err != nil {
			t.Fatalf("admitStartup: %v", err)
		}
		if got != existing {
			t.Fatalf("admitStartup session = %v, want the existing session %v", got, existing)
		}
		if !conn.isForceClosed() {
			t.Fatal("admitStartup did not tear down the duplicate session")
		}
		if existingConn.isClosed() {
			t.Fatal("admitStartup closed the existing session's transport")
		}
		pool.mu.Lock()
		published := pool.sessions["parent"]
		existingActive, pActive := existing.active, pool.active
		_, registered := pool.startups[st]
		stErr := st.err
		unresolved := len(pool.unresolved)
		pool.mu.Unlock()
		if published != existing {
			t.Fatalf("published session = %v, want the existing session", published)
		}
		if existingActive != 1 || pActive != 1 {
			t.Fatalf("active counts = existing %d pool %d, want 1 and 1", existingActive, pActive)
		}
		if registered {
			t.Fatal("admitStartup left the startup registered")
		}
		if stErr != nil {
			t.Fatalf("startup err = %v, want nil", stErr)
		}
		if unresolved != 0 {
			t.Fatalf("pool retained %d unresolved sessions, want 0", unresolved)
		}
		assertClaudeSubStartupDone(t, st)
		pool.release(existing)
	})
}

func assertClaudeSubStartupDone(t *testing.T, st *claudeSubStartup) {
	t.Helper()
	select {
	case <-st.done:
	default:
		t.Fatal("startup done channel was not closed")
	}
}
