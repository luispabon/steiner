package provider

import (
	"context"
	"errors"
	"testing"
)

// claudeSubPrimedPool returns a pool with one primed parent process pooled.
func claudeSubPrimedPool(t *testing.T) (*ClaudeSubscriptionPool, *claudeSubTestSpawner) {
	t.Helper()
	pool, spawner := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
	claudeSubRunTurn(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("read notes")},
	})
	return pool, spawner
}

// TestClaudeSubAttachPrepareUnconfirmedEviction proves an exited process whose
// teardown cannot be confirmed forces a reseed and drops the compaction flag.
func TestClaudeSubAttachPrepareUnconfirmedEviction(t *testing.T) {
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	ctx := context.Background()
	s, err := pool.acquire(ctx, "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(s)
	conn := spawner.call(t, 0).Conn
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close fake CLI: %v", err)
	}
	claudeSubWaitExited(t, pool, "parent")
	conn.mu.Lock()
	conn.closeErr = errors.New("teardown failed")
	conn.mu.Unlock()

	metrics := &claudeSubCallMetrics{}
	a := claudeSubAttach{key: "parent", compaction: true, partial: -1}
	prepared, forceReseed, err := claudeSubAttachPrepare(withClaudeSubMetrics(ctx, metrics), pool, a, false, false, false)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !forceReseed {
		t.Error("unconfirmed eviction did not force a reseed")
	}
	if prepared.compaction {
		t.Error("unconfirmed eviction kept the compaction flag")
	}
	if metrics.reseedReason != claudeSubReseedUnconfirmed {
		t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedUnconfirmed)
	}
	if live := claudeSubLiveSession(pool, "parent"); live != nil {
		t.Error("the exited process stayed pooled")
	}
}

// TestClaudeSubAttachSettleSessionMismatchRetires proves an unprimed process
// started for a different resume target or prompt is retired and the request
// reseeds, and a fork-only attach then refuses without starting a process.
func TestClaudeSubAttachSettleSessionMismatchRetires(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*claudeSubSession, *claudeSubStartSpec)
	}{
		{
			name: "resume target mismatch",
			mutate: func(s *claudeSubSession, spawn *claudeSubStartSpec) {
				s.resume = claudeSubResume{SessionID: "stored"}
				spawn.Resume = claudeSubResume{SessionID: "other"}
			},
		},
		{
			name: "fingerprint mismatch",
			mutate: func(s *claudeSubSession, _ *claudeSubStartSpec) {
				s.sync.fingerprint = "stale"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
			ctx := context.Background()
			s, err := pool.acquire(ctx, "parent", claudeSubTestSpec())
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			spawn := claudeSubStartSpec{Model: claudeSubTestSpec().Model}
			tt.mutate(s, &spawn)
			metrics := &claudeSubCallMetrics{}
			a := claudeSubAttach{key: "parent", fingerprint: "current", partial: -1}
			_, err = claudeSubAttachSettleSession(withClaudeSubMetrics(ctx, metrics), pool, ChatRequest{}, a, s, spawn, true)
			if !errors.Is(err, errClaudeSubRetryNeedsReseed) {
				t.Fatalf("settle error = %v, want errClaudeSubRetryNeedsReseed", err)
			}
			if metrics.reseedReason != claudeSubReseedRetry {
				t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedRetry)
			}
			if !spawner.call(t, 0).Conn.isClosed() {
				t.Error("the mismatched process was not retired")
			}
			if live := claudeSubLiveSession(pool, "parent"); live != nil {
				t.Error("the mismatched process stayed pooled")
			}
			if n := spawner.callCount(); n != 1 {
				t.Errorf("spawn count = %d, want 1 (a fork-only attach starts no process)", n)
			}
		})
	}
}

// TestClaudeSubAttachLiveSessionRejections proves each live rejection branch
// retires the primed process and records the reseed outcome it chose.
func TestClaudeSubAttachLiveSessionRejections(t *testing.T) {
	model := claudeSubTestSpec().Model
	mismatchReq := ChatRequest{
		TransportSession: "parent",
		Model:            model,
		Messages:         []Message{claudeSubUserText("different")},
	}

	t.Run("owner unconfirmed", func(t *testing.T) {
		pool, spawner := claudeSubPrimedPool(t)
		ctx := context.Background()
		s, err := pool.acquireLive(ctx, "parent")
		if err != nil || s == nil {
			t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
		}
		pool.confirmRetire = func(*claudeSubSession) bool { return false }
		metrics := &claudeSubCallMetrics{}
		a := claudeSubAttach{
			key:         "parent",
			spec:        claudeSubTestSpec(),
			fingerprint: "current",
			hasState:    true,
			stored:      claudeSubBackendState{TransportSession: "other"},
			partial:     -1,
		}
		res, handled, err := claudeSubAttachLiveSession(withClaudeSubMetrics(ctx, metrics), pool, mismatchReq, a, s, false)
		if err != nil {
			t.Fatalf("attach: %v", err)
		}
		if !handled {
			t.Error("owner rejection did not settle the attach")
		}
		if res.session == nil {
			t.Fatal("owner attach returned no process")
		}
		if res.session == s {
			t.Error("unconfirmed owner retire reused the rejected process")
		}
		pool.release(res.session)
		if metrics.reseedReason != claudeSubReseedUnconfirmed {
			t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedUnconfirmed)
		}
		if n := spawner.callCount(); n != 2 {
			t.Errorf("spawn count = %d, want 2 (the rejected process and its reseed)", n)
		}
		if resume, ok := claudeSubArgValue(spawner.call(t, 1).Args, "--resume"); ok {
			t.Errorf("reseed spawn --resume = %q, want a fresh session", resume)
		}
		if pool.reseedPending("parent") {
			t.Error("the reseed requirement survived the process it forced")
		}
		if !spawner.call(t, 0).Conn.isClosed() {
			t.Error("the rejected process was not retired")
		}
	})

	t.Run("restorable unconfirmed", func(t *testing.T) {
		pool, spawner := claudeSubPrimedPool(t)
		ctx := context.Background()
		s, err := pool.acquireLive(ctx, "parent")
		if err != nil || s == nil {
			t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
		}
		pool.confirmRetire = func(*claudeSubSession) bool { return false }
		metrics := &claudeSubCallMetrics{}
		a := claudeSubAttach{
			key:         "parent",
			spec:        claudeSubTestSpec(),
			fingerprint: "current",
			resume:      claudeSubResume{SessionID: "stored-session"},
			restorable:  true,
			partial:     -1,
		}
		res, handled, err := claudeSubAttachLiveSession(withClaudeSubMetrics(ctx, metrics), pool, mismatchReq, a, s, false)
		if err != nil {
			t.Fatalf("attach: %v", err)
		}
		if !handled {
			t.Error("live rejection did not settle the attach")
		}
		if res.session == nil {
			t.Fatal("restorable attach returned no process")
		}
		if res.session == s {
			t.Error("unconfirmed retire reused the rejected process")
		}
		pool.release(res.session)
		if n := spawner.callCount(); n != 2 {
			t.Errorf("spawn count = %d, want 2 (the rejected process and its reseed)", n)
		}
		if resume, ok := claudeSubArgValue(spawner.call(t, 1).Args, "--resume"); ok {
			t.Errorf("reseed spawn --resume = %q, want a fresh session", resume)
		}
		if pool.reseedPending("parent") {
			t.Error("the reseed requirement survived the process it forced")
		}
		if !pool.replacementPending("parent") {
			t.Error("an unexpected live-process discard recorded no replacement notice")
		}
		if metrics.reseedReason != claudeSubReseedUnconfirmed {
			t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedUnconfirmed)
		}
		if !spawner.call(t, 0).Conn.isClosed() {
			t.Error("the rejected process was not retired")
		}
	})

	t.Run("non-restorable reseeds", func(t *testing.T) {
		pool, spawner := claudeSubPrimedPool(t)
		ctx := context.Background()
		s, err := pool.acquireLive(ctx, "parent")
		if err != nil || s == nil {
			t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
		}
		metrics := &claudeSubCallMetrics{}
		a := claudeSubAttach{
			key:         "parent",
			spec:        claudeSubTestSpec(),
			fingerprint: "current",
			partial:     -1,
		}
		res, handled, err := claudeSubAttachLiveSession(withClaudeSubMetrics(ctx, metrics), pool, mismatchReq, a, s, false)
		if err != nil {
			t.Fatalf("attach: %v", err)
		}
		if !handled {
			t.Error("non-restorable rejection did not settle the attach")
		}
		if res.session == nil {
			t.Fatal("non-restorable attach returned no process")
		}
		if res.session == s {
			t.Error("non-restorable rejection reused the rejected process")
		}
		pool.release(res.session)
		if metrics.reseedReason != claudeSubReseedPlan {
			t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedPlan)
		}
		if n := spawner.callCount(); n != 2 {
			t.Errorf("spawn count = %d, want 2 (the rejected process and its reseed)", n)
		}
		if resume, ok := claudeSubArgValue(spawner.call(t, 1).Args, "--resume"); ok {
			t.Errorf("reseed spawn --resume = %q, want a fresh session", resume)
		}
		if !spawner.call(t, 0).Conn.isClosed() {
			t.Error("the rejected process was not retired")
		}
	})

	t.Run("forkOnly leaves primed process pooled", func(t *testing.T) {
		pool, spawner := claudeSubPrimedPool(t)
		ctx := context.Background()
		s, err := pool.acquireLive(ctx, "parent")
		if err != nil || s == nil {
			t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
		}
		a := claudeSubAttach{
			key:         "parent",
			spec:        claudeSubTestSpec(),
			fingerprint: "current",
			partial:     -1,
		}
		res, handled, err := claudeSubAttachLiveSession(ctx, pool, mismatchReq, a, s, true)
		if !handled {
			t.Error("fork-only refusal did not settle the attach")
		}
		if !errors.Is(err, errClaudeSubRetryNeedsReseed) {
			t.Fatalf("attach error = %v, want errClaudeSubRetryNeedsReseed", err)
		}
		if res.session != nil {
			t.Error("refused attach returned a process")
		}
		if spawner.call(t, 0).Conn.isClosed() {
			t.Error("fork-only refusal retired the pooled process")
		}
		if live := claudeSubLiveSession(pool, "parent"); live != s {
			t.Error("fork-only refusal removed the pooled process")
		}
		if n := spawner.callCount(); n != 1 {
			t.Errorf("spawn count = %d, want 1 (a fork-only attach starts no process)", n)
		}
	})
}

// TestClaudeSubAttachLiveRejectRestorableResumes proves a live process that
// refused a restorable request is retired and replaced by a fork resume of the
// stored checkpoint, reported as a replacement.
func TestClaudeSubAttachLiveRejectRestorableResumes(t *testing.T) {
	model := claudeSubTestSpec().Model
	openPool, _ := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
	opened := claudeSubRunTurn(t, openPool, ChatRequest{
		TransportSession: "parent",
		Model:            model,
		Messages:         []Message{claudeSubUserText("original notes")},
	})
	st := claudeSubDecodeState(t, opened.BackendState)
	msgs := []Message{claudeSubUserText("original notes"), opened.Delta, claudeSubUserText("more")}
	a := claudeSubForkOnlyAttach(t, msgs, st)
	pool, spawner := claudeSubPrimedPool(t)
	ctx := context.Background()
	s, err := pool.acquireLive(ctx, "parent")
	if err != nil || s == nil {
		t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
	}
	metrics := &claudeSubCallMetrics{}
	req := ChatRequest{
		TransportSession: "parent",
		Model:            model,
		Messages:         msgs,
		BackendState:     claudeSubEncodeState(t, st),
	}
	res, handled, err := claudeSubAttachLiveSession(withClaudeSubMetrics(ctx, metrics), pool, req, a, s, false)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if !handled {
		t.Error("restorable rejection did not settle the attach")
	}
	if res.session == nil {
		t.Fatal("restorable attach returned no process")
	}
	if res.session == s {
		t.Error("restorable rejection reused the rejected process")
	}
	if !res.session.primed {
		t.Error("the fork-resumed process was not settled as primed")
	}
	pool.release(res.session)
	if !spawner.call(t, 0).Conn.isClosed() {
		t.Error("the rejected process was not retired")
	}
	if n := spawner.callCount(); n != 2 {
		t.Errorf("spawn count = %d, want 2 (the rejected process and its fork resume)", n)
	}
	args := spawner.call(t, 1).Args
	if resume, ok := claudeSubArgValue(args, "--resume"); !ok || resume != st.CLISessionID {
		t.Errorf("resume spawn --resume = %q (present %v), want %q", resume, ok, st.CLISessionID)
	}
	if !claudeSubHasArg(args, "--fork-session") {
		t.Errorf("resume spawn args lack --fork-session: %v", args)
	}
	if !pool.replacementPending("parent") {
		t.Error("a rejected live process recorded no replacement notice")
	}
	if metrics.reseedReason != claudeSubReseedCheckpoint {
		t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedCheckpoint)
	}
}

// TestClaudeSubAttachSettleSessionMismatchReseeds proves an unprimed process
// started for a different resume target or prompt is retired and the request
// reseeds on a fresh one.
func TestClaudeSubAttachSettleSessionMismatchReseeds(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*claudeSubSession, *claudeSubStartSpec)
	}{
		{
			name: "resume target mismatch",
			mutate: func(s *claudeSubSession, spawn *claudeSubStartSpec) {
				s.resume = claudeSubResume{SessionID: "stored"}
				spawn.Resume = claudeSubResume{SessionID: "other"}
			},
		},
		{
			name: "fingerprint mismatch",
			mutate: func(s *claudeSubSession, _ *claudeSubStartSpec) {
				s.sync.fingerprint = "stale"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
			ctx := context.Background()
			s, err := pool.acquire(ctx, "parent", claudeSubTestSpec())
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			spawn := claudeSubStartSpec{Model: claudeSubTestSpec().Model}
			tt.mutate(s, &spawn)
			metrics := &claudeSubCallMetrics{}
			a := claudeSubAttach{key: "parent", spec: claudeSubTestSpec(), fingerprint: "current", partial: -1}
			res, err := claudeSubAttachSettleSession(withClaudeSubMetrics(ctx, metrics), pool, ChatRequest{}, a, s, spawn, false)
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if res.session == nil {
				t.Fatal("mismatched settle returned no process")
			}
			if res.session == s {
				t.Error("mismatched settle reused the rejected process")
			}
			pool.release(res.session)
			if metrics.reseedReason != claudeSubReseedRetry {
				t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedRetry)
			}
			if !spawner.call(t, 0).Conn.isClosed() {
				t.Error("the mismatched process was not retired")
			}
			if n := spawner.callCount(); n != 2 {
				t.Errorf("spawn count = %d, want 2 (the mismatched process and its reseed)", n)
			}
		})
	}
}

// TestClaudeSubAttachSettleSessionResumeEntriesMismatch proves a resume whose
// request history does not rebuild the stored record fails without marking the
// process primed, and releases it.
func TestClaudeSubAttachSettleSessionResumeEntriesMismatch(t *testing.T) {
	pool, _ := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	ctx := context.Background()
	s, err := pool.acquire(ctx, "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	spawn := claudeSubStartSpec{Model: claudeSubTestSpec().Model, Resume: claudeSubResume{SessionID: "stored"}}
	s.resume = spawn.Resume
	a := claudeSubAttach{
		key:         "parent",
		spec:        claudeSubTestSpec(),
		fingerprint: "current",
		partial:     -1,
		msgs:        []Message{{Role: MessageRoleAssistant, Content: "reply"}},
		stored:      claudeSubBackendState{SyncEntries: 1, FinalUUID: "uuid", FinalMessageDigest: "other"},
	}
	_, err = claudeSubAttachSettleSession(ctx, pool, ChatRequest{}, a, s, spawn, false)
	const want = "claude_subscription resume record does not match the stored state"
	if err == nil || err.Error() != want {
		t.Fatalf("settle error = %v, want %q", err, want)
	}
	if s.primed {
		t.Error("a mismatched resume record marked the session primed")
	}
	if len(s.sync.entries) != 0 {
		t.Errorf("sync entries = %d after a mismatched resume, want 0", len(s.sync.entries))
	}
}

// TestClaudeSubAttachPrepareForkOnlyUnconfirmedEviction proves a fork-only
// prepare refuses when the evicted process's teardown was not confirmed, since
// a retry may not reseed and may not resume past a process that may still run.
func TestClaudeSubAttachPrepareForkOnlyUnconfirmedEviction(t *testing.T) {
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	ctx := context.Background()
	s, err := pool.acquire(ctx, "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pool.release(s)
	conn := spawner.call(t, 0).Conn
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close fake CLI: %v", err)
	}
	claudeSubWaitExited(t, pool, "parent")
	conn.mu.Lock()
	conn.closeErr = errors.New("teardown failed")
	conn.mu.Unlock()

	metrics := &claudeSubCallMetrics{}
	a := claudeSubAttach{key: "parent", compaction: true, partial: -1}
	_, _, err = claudeSubAttachPrepare(withClaudeSubMetrics(ctx, metrics), pool, a, false, true, false)
	if !errors.Is(err, errClaudeSubRetryNeedsReseed) {
		t.Fatalf("prepare error = %v, want errClaudeSubRetryNeedsReseed", err)
	}
	if metrics.reseedReason != claudeSubReseedExited {
		t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedExited)
	}
	if live := claudeSubLiveSession(pool, "parent"); live != nil {
		t.Error("the unconfirmed dead process stayed pooled")
	}
}

// TestClaudeSubAttachUnsafeSessionForkOnlyUnconfirmed proves a fork-only attach
// whose pooled unsafe process cannot be confirmed gone refuses with the reseed
// marker set, rather than reseeding or resuming past it.
func TestClaudeSubAttachUnsafeSessionForkOnlyUnconfirmed(t *testing.T) {
	assistant, st := claudeSubOpeningTurn(t)
	msgs := []Message{claudeSubUserText("read notes"), assistant, claudeSubUserText("more")}
	a := claudeSubForkOnlyAttach(t, msgs, st)
	pool, spawner := claudeSubPrimedPool(t)
	ctx := context.Background()
	s, err := pool.acquireLive(ctx, "parent")
	if err != nil || s == nil {
		t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
	}
	s.markUnsafe()
	pool.release(s)
	pool.confirmRetire = func(*claudeSubSession) bool { return false }
	metrics := &claudeSubCallMetrics{}
	req := ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         msgs,
		BackendState:     claudeSubEncodeState(t, st),
	}
	_, err = claudeSubAttachSession(withClaudeSubMetrics(ctx, metrics), pool, req, a, false, true)
	if !errors.Is(err, errClaudeSubRetryNeedsReseed) {
		t.Fatalf("attach error = %v, want errClaudeSubRetryNeedsReseed", err)
	}
	if metrics.reseedReason != claudeSubReseedUnconfirmed {
		t.Errorf("reseed reason = %q, want %q", metrics.reseedReason, claudeSubReseedUnconfirmed)
	}
	if !pool.reseedPending("parent") {
		t.Error("an unconfirmed unsafe retire recorded no reseed requirement")
	}
	if !spawner.call(t, 0).Conn.isClosed() {
		t.Error("the unsafe process was not retired")
	}
	if n := spawner.callCount(); n != 1 {
		t.Errorf("spawn count = %d, want 1 (a refused fork-only attach starts no process)", n)
	}
}
