package acp

import (
	"context"
	"errors"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

func TestPromptStopReason(t *testing.T) {
	tests := []struct {
		name    string
		outcome promptOutcome
		want    sdk.StopReason
	}{
		{name: "end turn", outcome: outcomeEndTurn, want: sdk.StopReasonEndTurn},
		{name: "max turns", outcome: outcomeMaxTurns, want: sdk.StopReasonMaxTurnRequests},
		{name: "max tokens", outcome: outcomeMaxTokens, want: sdk.StopReasonMaxTokens},
		{name: "cancelled", outcome: outcomeCancelled, want: sdk.StopReasonCancelled},
		{name: "refusal falls back to end turn", outcome: promptOutcome(sdk.StopReasonRefusal), want: sdk.StopReasonEndTurn},
		{name: "unknown falls back to end turn", outcome: promptOutcome("unknown"), want: sdk.StopReasonEndTurn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := promptStopReason(tt.outcome); got != tt.want {
				t.Errorf("promptStopReason(%q) = %q, want %q", tt.outcome, got, tt.want)
			}
		})
	}
}

func TestResolvePromptBootstrapFailurePrecedence(t *testing.T) {
	t.Run("published result wins over bootstrap error", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		proto := &sessionProtocol{own: ctrl}
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, entry.id)
		observeOwnershipState(ctrl, "idle", false, 0)

		resp, err := resolvePromptBootstrapFailure(context.Background(), proto, entry, errors.New("bootstrap failed"))
		if err != nil {
			t.Fatalf("resolvePromptBootstrapFailure() error = %v, want resolved result", err)
		}
		if resp.StopReason != sdk.StopReasonEndTurn {
			t.Errorf("StopReason = %q, want %q", resp.StopReason, sdk.StopReasonEndTurn)
		}
	})

	t.Run("cancelled bootstrap error returns queued cancelled result", func(t *testing.T) {
		tests := []struct {
			name      string
			ensureErr error
		}{
			{name: "context canceled", ensureErr: context.Canceled},
			{name: "deadline exceeded", ensureErr: context.DeadlineExceeded},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				rec := &ownershipRecorder{}
				ctrl := newPromptOwnership(rec.deferredConfig())
				proto := &sessionProtocol{own: ctrl}
				entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

				resp, err := resolvePromptBootstrapFailure(context.Background(), proto, entry, tt.ensureErr)
				if err != nil {
					t.Fatalf("resolvePromptBootstrapFailure() error = %v, want queued cancelled result", err)
				}
				if resp.StopReason != sdk.StopReasonCancelled {
					t.Errorf("StopReason = %q, want %q", resp.StopReason, sdk.StopReasonCancelled)
				}
			})
		}
	})

	t.Run("cancelled bootstrap error with unwithdrawn owner returns bootstrap error", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		proto := &sessionProtocol{own: ctrl}
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		rec.setWithdrawResult(false)

		resp, err := resolvePromptBootstrapFailure(context.Background(), proto, entry, context.Canceled)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("resolvePromptBootstrapFailure() error = %v, want %v", err, context.Canceled)
		}
		if resp.StopReason != "" {
			t.Errorf("StopReason = %q, want empty response", resp.StopReason)
		}
		assertOwnershipPending(t, entry)
		assertOwnershipActions(t, rec, "submit:"+entry.id, "withdraw:"+entry.id, "interrupt")
	})

	t.Run("generic bootstrap error is returned regardless of dropEntry outcome", func(t *testing.T) {
		denied := errors.New("denied")
		tests := []struct {
			name         string
			deferred     bool
			wantResolved bool
		}{
			{name: "queued entry resolves cancelled", deferred: true, wantResolved: true},
			{name: "unwithdrawn owner stays pending", wantResolved: false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				rec := &ownershipRecorder{}
				cfg := rec.config()
				cfg.deferActivation = tt.deferred
				ctrl := newPromptOwnership(cfg)
				proto := &sessionProtocol{own: ctrl}
				entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
				rec.setWithdrawResult(false)

				resp, err := resolvePromptBootstrapFailure(context.Background(), proto, entry, denied)
				if !errors.Is(err, denied) {
					t.Fatalf("resolvePromptBootstrapFailure() error = %v, want %v", err, denied)
				}
				if resp.StopReason != "" {
					t.Errorf("StopReason = %q, want empty response", resp.StopReason)
				}
				if tt.wantResolved {
					requireOwnershipResult(t, entry, outcomeCancelled, nil)
					assertOwnershipActions(t, rec)
					return
				}
				assertOwnershipPending(t, entry)
				assertOwnershipActions(t, rec, "submit:"+entry.id, "withdraw:"+entry.id, "interrupt")
			})
		}
	})
}

func TestAwaitPromptSettlementContextCancelledDropsQueuedEntry(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.deferredConfig())
	proto := &sessionProtocol{own: ctrl}
	entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	assertOwnershipPending(t, entry)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	settled := make(chan promptResult, 1)
	go func() { settled <- awaitPromptSettlement(ctx, proto, entry) }()
	res := awaitPromptValue(t, settled, "queued entry settlement")
	if res.err != nil {
		t.Fatalf("awaitPromptSettlement() error = %v, want cancelled outcome", res.err)
	}
	if res.outcome != outcomeCancelled {
		t.Errorf("awaitPromptSettlement() outcome = %q, want %q", res.outcome, outcomeCancelled)
	}
	assertOwnershipActions(t, rec)
}

func TestAwaitPromptSettlementContextCancelledWaitsForOwnerSettlement(t *testing.T) {
	withdrawn := make(chan struct{})
	rec := &ownershipRecorder{}
	cfg := rec.config()
	cfg.withdraw = func(id string) bool {
		result := rec.withdrawAction(id)
		close(withdrawn)
		return result
	}
	ctrl := newPromptOwnership(cfg)
	proto := &sessionProtocol{own: ctrl}
	entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	rec.setWithdrawResult(false)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	settled := make(chan promptResult, 1)
	go func() { settled <- awaitPromptSettlement(ctx, proto, entry) }()
	awaitPromptValue(t, withdrawn, "owner withdraw on context cancel")
	assertOwnershipPending(t, entry)
	select {
	case res := <-settled:
		t.Fatalf("awaitPromptSettlement() returned before controller settlement: outcome=%q err=%v", res.outcome, res.err)
	default:
	}

	observeOwnershipUserInput(ctrl, entry.id)
	observeOwnershipState(ctrl, "idle", false, 0)
	res := awaitPromptValue(t, settled, "owner settlement after controller resolves entry")
	if res.err != nil {
		t.Fatalf("awaitPromptSettlement() error = %v, want cancelled outcome", res.err)
	}
	if res.outcome != outcomeCancelled {
		t.Errorf("awaitPromptSettlement() outcome = %q, want %q", res.outcome, outcomeCancelled)
	}
	assertOwnershipActions(t, rec, "submit:"+entry.id, "withdraw:"+entry.id, "interrupt")
}
