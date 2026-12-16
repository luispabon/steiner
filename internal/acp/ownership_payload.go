package acp

import (
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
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

func userInputPayload(payload any) (output.UserInputEvent, bool) {
	switch v := payload.(type) {
	case output.UserInputEvent:
		return v, true
	case *output.UserInputEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.UserInputEvent{}, false
}

func steerReceivedPayload(payload any) (output.SteerReceivedEvent, bool) {
	switch v := payload.(type) {
	case output.SteerReceivedEvent:
		return v, true
	case *output.SteerReceivedEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.SteerReceivedEvent{}, false
}

func stopReasonPayload(payload any) (output.StopReasonEvent, bool) {
	switch v := payload.(type) {
	case output.StopReasonEvent:
		return v, true
	case *output.StopReasonEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.StopReasonEvent{}, false
}

func conversationStatePayload(payload any) (output.ConversationStateEvent, bool) {
	switch v := payload.(type) {
	case output.ConversationStateEvent:
		return v, true
	case *output.ConversationStateEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.ConversationStateEvent{}, false
}
