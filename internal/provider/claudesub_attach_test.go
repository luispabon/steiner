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

// TestClaudeSubAttachLiveRejectForkOnly proves the extracted rejection helper
// refuses fork-only attaches after retiring the rejected process. The primed
// guard in claudeSubAttachLiveSession returns before this helper for a
// fork-only attach, so the branch is exercised directly.
func TestClaudeSubAttachLiveRejectForkOnly(t *testing.T) {
	tests := []struct {
		name       string
		restorable bool
		confirm    bool
		wantReseed bool
	}{
		{name: "non-restorable", confirm: true},
		{name: "restorable unconfirmed", restorable: true, confirm: false, wantReseed: true},
		{name: "restorable confirmed", restorable: true, confirm: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, spawner := claudeSubPrimedPool(t)
			ctx := context.Background()
			s, err := pool.acquireLive(ctx, "parent")
			if err != nil || s == nil {
				t.Fatalf("acquireLive = %v, %v, want the pooled process", s, err)
			}
			pool.confirmRetire = func(*claudeSubSession) bool { return tt.confirm }
			a := claudeSubAttach{
				key:         "parent",
				spec:        claudeSubTestSpec(),
				fingerprint: "current",
				restorable:  tt.restorable,
				partial:     -1,
			}
			res, err := claudeSubAttachLiveReject(ctx, pool, ChatRequest{
				TransportSession: "parent",
				Model:            claudeSubTestSpec().Model,
			}, a, s, true)
			if !errors.Is(err, errClaudeSubRetryNeedsReseed) {
				t.Fatalf("reject error = %v, want errClaudeSubRetryNeedsReseed", err)
			}
			if res.session != nil {
				t.Error("refused attach returned a process")
			}
			if got := pool.reseedPending("parent"); got != tt.wantReseed {
				t.Errorf("reseed pending = %v, want %v", got, tt.wantReseed)
			}
			if !spawner.call(t, 0).Conn.isClosed() {
				t.Error("the rejected process was not retired")
			}
			if live := claudeSubLiveSession(pool, "parent"); live != nil {
				t.Error("the rejected process stayed pooled")
			}
			if n := spawner.callCount(); n != 1 {
				t.Errorf("spawn count = %d, want 1 (a fork-only attach starts no process)", n)
			}
		})
	}
}

// TestClaudeSubAttachStalePendingForkOnly proves the stale-pending helper
// refuses a fork-only attach after retiring a process whose stale-call drain
// failed. Like the live rejection helper, claudeSubAttachLiveSession cannot
// reach this branch because its primed fork-only guard returns first.
func TestClaudeSubAttachStalePendingForkOnly(t *testing.T) {
	sc := &claudeSubScript{interrupt: &claudeSubInterruptReply{err: "interrupt unavailable"}}
	pool, spawner := claudeSubPoolWithScripts(t, sc)
	ctx := context.Background()
	spec := claudeSubTestSpec()
	spec.Tools = []ToolSpec{{Type: "function", Function: ToolFunctionSpec{Name: "read"}}}
	s, err := pool.acquire(ctx, "parent", spec)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if s.beginPendingCall("toolu-stale") == nil {
		t.Fatal("beginPendingCall returned nil")
	}
	a := claudeSubAttach{key: "parent", spec: spec, partial: -1}
	res, handled, err := claudeSubAttachStalePending(ctx, pool, ChatRequest{
		TransportSession: "parent",
		Model:            spec.Model,
		Messages:         []Message{claudeSubUserText("next")},
	}, a, s, true)
	if !handled {
		t.Error("failed stale-pending drain did not settle the attach")
	}
	if !errors.Is(err, errClaudeSubRetryNeedsReseed) {
		t.Fatalf("stale-pending error = %v, want errClaudeSubRetryNeedsReseed", err)
	}
	if res.session != nil {
		t.Error("refused attach returned a process")
	}
	if !spawner.call(t, 0).Conn.isClosed() {
		t.Error("the abandoned process was not retired")
	}
	if live := claudeSubLiveSession(pool, "parent"); live != nil {
		t.Error("the abandoned process stayed pooled")
	}
	if n := spawner.callCount(); n != 1 {
		t.Errorf("spawn count = %d, want 1 (a fork-only attach starts no process)", n)
	}
}
