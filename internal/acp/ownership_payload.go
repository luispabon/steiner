package acp

import (
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
)

// These match the internal/agent.StopReason values carried by
// output.StopReasonEvent.
const (
	stopReasonCancelled = string(agent.StopReasonCancelled)
	stopReasonMaxTurns  = string(agent.StopReasonMaxTurns)
	stopReasonMaxTokens = string(agent.StopReasonMaxTokens)
)

// promptOutcomeStopReasons maps each terminal prompt outcome to the ACP
// PromptResponse stop reason returned to the client.
var promptOutcomeStopReasons = map[promptOutcome]sdk.StopReason{
	outcomeEndTurn:   sdk.StopReasonEndTurn,
	outcomeMaxTurns:  sdk.StopReasonMaxTurnRequests,
	outcomeMaxTokens: sdk.StopReasonMaxTokens,
	outcomeCancelled: sdk.StopReasonCancelled,
}

func outcomeForStopReason(reason string, budgetExhausted bool) promptOutcome {
	switch strings.TrimSpace(reason) {
	case stopReasonCancelled:
		return outcomeCancelled
	case stopReasonMaxTurns:
		return outcomeMaxTurns
	case stopReasonMaxTokens:
		return outcomeMaxTokens
	case "":
		if budgetExhausted {
			return outcomeMaxTokens
		}
		return outcomeEndTurn
	default:
		return outcomeEndTurn
	}
}
