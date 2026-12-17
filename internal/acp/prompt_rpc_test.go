package acp

import (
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
