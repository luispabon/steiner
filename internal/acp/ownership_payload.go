package acp

import (
	"strings"

	"github.com/luispabon/steiner/internal/agent"
)

// These match the internal/agent.StopReason values carried by
// output.StopReasonEvent.
const (
	stopReasonCancelled = string(agent.StopReasonCancelled)
	stopReasonMaxTurns  = string(agent.StopReasonMaxTurns)
	stopReasonMaxTokens = string(agent.StopReasonMaxTokens)
)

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
