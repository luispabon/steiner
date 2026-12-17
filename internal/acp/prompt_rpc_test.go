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

	t.Run("unresolved entry returns bootstrap error", func(t *testing.T) {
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
}
