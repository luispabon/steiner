package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestClaudeSubUsageGateAuthError covers the independent advisor auth check:
// a confirmed logout retires the leased process, and an auth check aborted by
// cancellation, a deadline, or pool shutdown returns its own error.
func TestClaudeSubUsageGateAuthError(t *testing.T) {
	t.Run("signed-out unconfirmed retire", func(t *testing.T) {
		pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		s, err := pool.acquire(context.Background(), "advisor", claudeSubTestSpec())
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		pool.release(s)
		pool.confirmRetire = func(*claudeSubSession) bool { return false }
		pool.run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) == 2 && args[0] == "auth" && args[1] == "status" {
				return []byte(`{"loggedIn":false}`), claudeSubTestExitError{code: 1}
			}
			return nil, errors.New("unexpected claude args")
		}
		err = claudeSubUsageGateAuthError(context.Background(), s, ChatRequest{AdvisorCacheProfile: true}, errClaudeSubUsageNotReady, errClaudeSubUsageNotReady)
		if !errors.Is(err, errClaudeSubSignedOut) {
			t.Fatalf("auth error = %v, want errClaudeSubSignedOut", err)
		}
		var gateErr *claudeSubUsageGateError
		if !errors.As(err, &gateErr) {
			t.Fatalf("auth error = %T, want claudeSubUsageGateError wrapper", err)
		}
		if !pool.reseedPending("advisor") {
			t.Error("unconfirmed signed-out retire recorded no reseed requirement")
		}
		pool.mu.Lock()
		retry := pool.cliNeedsRetry
		pool.mu.Unlock()
		if !retry {
			t.Error("signed-out confirmation did not mark the locator for retry")
		}
		if live := claudeSubLiveSession(pool, "advisor"); live != nil {
			t.Error("signed-out advisor session stayed pooled")
		}
		if !spawner.call(t, 0).Conn.isClosed() {
			t.Error("signed-out advisor process was not retired")
		}
	})

	t.Run("auth abort returns its own error", func(t *testing.T) {
		tests := []struct {
			name string
		}{
			{name: "canceled"},
			{name: "deadline"},
			{name: "pool closed"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				pool, _ := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
				s, err := pool.acquire(context.Background(), "advisor", claudeSubTestSpec())
				if err != nil {
					t.Fatalf("acquire: %v", err)
				}
				pool.release(s)
				var ctx context.Context
				var cancel context.CancelFunc
				var want error
				switch tt.name {
				case "canceled":
					ctx, cancel = context.WithCancel(context.Background())
					cancel()
					want = context.Canceled
				case "deadline":
					ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
					want = context.DeadlineExceeded
				case "pool closed":
					ctx, cancel = context.WithCancel(context.Background())
					defer cancel()
					want = errClaudeSubPoolClosed
					if err := pool.Close(); err != nil {
						t.Fatalf("pool Close: %v", err)
					}
				}
				pool.run = func(authCtx context.Context, _ string, args ...string) ([]byte, error) {
					if len(args) == 2 && args[0] == "auth" && args[1] == "status" {
						<-authCtx.Done()
						return nil, authCtx.Err()
					}
					return nil, errors.New("unexpected claude args")
				}
				err = claudeSubUsageGateAuthError(ctx, s, ChatRequest{AdvisorCacheProfile: true}, errClaudeSubUsageNotReady, errClaudeSubUsageNotReady)
				if !errors.Is(err, want) {
					t.Fatalf("auth error = %v, want %v", err, want)
				}
			})
		}
	})

	t.Run("signed-in returns nil", func(t *testing.T) {
		pool, _ := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
		s, err := pool.acquire(context.Background(), "advisor", claudeSubTestSpec())
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		pool.release(s)
		authChecks := 0
		pool.run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) == 2 && args[0] == "auth" && args[1] == "status" {
				authChecks++
				return []byte(`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}`), nil
			}
			return nil, errors.New("unexpected claude args")
		}
		err = claudeSubUsageGateAuthError(context.Background(), s, ChatRequest{AdvisorCacheProfile: true}, errClaudeSubUsageNotReady, errClaudeSubUsageNotReady)
		if err != nil {
			t.Fatalf("signed-in auth error = %v, want nil", err)
		}
		if authChecks != 1 {
			t.Errorf("fresh auth status checks = %d, want 1", authChecks)
		}
		if live := claudeSubLiveSession(pool, "advisor"); live != s {
			t.Error("signed-in check retired the advisor session")
		}
		if pool.reseedPending("advisor") {
			t.Error("signed-in check recorded a reseed requirement")
		}
	})
}

// TestClaudeSubApplyDeliverySettings covers the model, effort and tools
// updates a delivery applies before writing, including each failure path.
func TestClaudeSubApplyDeliverySettings(t *testing.T) {
	t.Run("effort change succeeds", func(t *testing.T) {
		sc := &claudeSubScript{}
		pool, spec := claudeSubScriptedPool(t, "key", sc)
		s := claudeSubLiveSession(pool, "key")
		if s == nil {
			t.Fatal("scripted pool has no live session")
		}
		req := ChatRequest{Model: spec.Model, Reasoning: &ReasoningRequest{Effort: "low"}}
		if err := claudeSubApplyDeliverySettings(context.Background(), s, req); err != nil {
			t.Fatalf("apply settings: %v", err)
		}
		if s.effort != "low" {
			t.Errorf("session effort = %q, want low", s.effort)
		}
	})

	t.Run("effort change error", func(t *testing.T) {
		sc := &claudeSubScript{effortErr: true}
		pool, spec := claudeSubScriptedPool(t, "key", sc)
		s := claudeSubLiveSession(pool, "key")
		if s == nil {
			t.Fatal("scripted pool has no live session")
		}
		before := s.effort
		req := ChatRequest{Model: spec.Model, Reasoning: &ReasoningRequest{Effort: "low"}}
		err := claudeSubApplyDeliverySettings(context.Background(), s, req)
		if err == nil || !strings.Contains(err.Error(), "apply_flag_settings: effort unavailable") {
			t.Fatalf("apply settings error = %v, want the apply_flag_settings failure", err)
		}
		if s.effort != before {
			t.Errorf("session effort = %q after a failed change, want %q", s.effort, before)
		}
	})

	t.Run("setTools error", func(t *testing.T) {
		sc := &claudeSubScript{}
		pool, spec := claudeSubScriptedPool(t, "key", sc)
		s := claudeSubLiveSession(pool, "key")
		if s == nil {
			t.Fatal("scripted pool has no live session")
		}
		req := ChatRequest{Model: spec.Model, Tools: []ToolSpec{{
			Function: ToolFunctionSpec{Name: "write", Parameters: map[string]any{"type": "string"}},
		}}}
		err := claudeSubApplyDeliverySettings(context.Background(), s, req)
		if err == nil || !strings.Contains(err.Error(), "input schema type") {
			t.Fatalf("apply settings error = %v, want the tool schema failure", err)
		}
	})
}

// TestClaudeSubDeliverNormalPlanError proves a normal delivery propagates the
// sync plan refusal before anything reaches the CLI.
func TestClaudeSubDeliverNormalPlanError(t *testing.T) {
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	s, err := pool.acquire(context.Background(), "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	s.sync.tainted = true
	err = claudeSubDeliverNormal(context.Background(), s, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
	}, claudeSubAttachResult{}, func(ChatChunk) error { return nil })
	if !errors.Is(err, errClaudeSubHistoryChanged) {
		t.Fatalf("deliver normal error = %v, want %v", err, errClaudeSubHistoryChanged)
	}
	if lines := claudeSubUserLines(spawner.call(t, 0).Conn); len(lines) != 0 {
		t.Errorf("user lines = %q, want none after a plan failure", lines)
	}
	pool.release(s)
}

// TestClaudeSubResolveToolResultsUnknownResult proves an unknown tool result is
// refused before the planned record is adopted or any result is resolved.
func TestClaudeSubResolveToolResultsUnknownResult(t *testing.T) {
	pool, _ := claudeSubScriptedPool(t, "key", &claudeSubScript{})
	s := claudeSubLiveSession(pool, "key")
	if s == nil {
		t.Fatal("scripted pool has no live session")
	}
	delta := claudeSubDelta{ToolResults: []Message{{Role: MessageRoleTool, ToolCallID: "toolu_unknown", Content: "result"}}}
	err := claudeSubResolveToolResults(s, ChatRequest{}, delta)
	const want = `claude_subscription tool result "toolu_unknown" has no pending call`
	if err == nil || err.Error() != want {
		t.Fatalf("resolve error = %v, want %q", err, want)
	}
	if len(s.sync.entries) != 0 {
		t.Errorf("sync entries = %d after an unknown result, want 0", len(s.sync.entries))
	}
	if s.delivery != (claudeSubDelivery{}) {
		t.Errorf("delivery = %+v after an unknown result, want zero", s.delivery)
	}
}

// TestClaudeSubDeliverResolveErrorPropagates proves a tool result resolution
// failure ends the delivery before any user line reaches the CLI.
func TestClaudeSubDeliverResolveErrorPropagates(t *testing.T) {
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	s, err := pool.acquire(context.Background(), "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	delta := claudeSubDelta{ToolResults: []Message{{Role: MessageRoleTool, ToolCallID: "toolu_missing", Content: "result"}}}
	err = claudeSubDeliver(context.Background(), s, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
	}, delta, func(ChatChunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), `tool result "toolu_missing" has no pending call`) {
		t.Fatalf("deliver error = %v, want the missing pending call error", err)
	}
	conn := spawner.call(t, 0).Conn
	if lines := claudeSubUserLines(conn); len(lines) != 0 {
		t.Errorf("user lines = %q, want none after a resolve failure", lines)
	}
	if len(s.sync.entries) != 0 {
		t.Errorf("sync entries = %d after a resolve failure, want 0", len(s.sync.entries))
	}
	pool.release(s)
}

// TestClaudeSubDeliverUnsafeBackstopUnconfirmedRetire proves the unsafe-process
// backstop records a reseed requirement when its teardown cannot be confirmed.
func TestClaudeSubDeliverUnsafeBackstopUnconfirmedRetire(t *testing.T) {
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	s, err := pool.acquire(context.Background(), "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	s.markUnsafe()
	pool.confirmRetire = func(*claudeSubSession) bool { return false }
	err = claudeSubDeliver(context.Background(), s, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
	}, claudeSubDelta{User: []Message{claudeSubUserText("first")}}, func(ChatChunk) error { return nil })
	if !errors.Is(err, errClaudeSubSessionUnsafe) {
		t.Fatalf("deliver error = %v, want %v", err, errClaudeSubSessionUnsafe)
	}
	if !pool.reseedPending("parent") {
		t.Error("an unconfirmed unsafe retire recorded no reseed requirement")
	}
	if live := claudeSubLiveSession(pool, "parent"); live != nil {
		t.Error("the unsafe session stayed pooled")
	}
	conn := spawner.call(t, 0).Conn
	if !conn.isClosed() {
		t.Error("the refused process was left running")
	}
	if lines := conn.sentLines(); len(lines) != 0 {
		t.Errorf("the refused process received %q, want nothing", lines)
	}
	pool.release(s)
}
