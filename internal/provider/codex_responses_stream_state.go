package provider

import (
	"encoding/json"
	"fmt"
	"strings"
)

type responsesStreamEvent struct {
	Type         string            `json:"type"`
	Delta        string            `json:"delta,omitempty"`
	Text         string            `json:"text,omitempty"`
	ItemID       string            `json:"item_id,omitempty"`
	OutputIndex  *int              `json:"output_index,omitempty"`
	ContentIndex *int              `json:"content_index,omitempty"`
	Response     responsesResponse `json:"response,omitempty"`
	Item         responsesItem     `json:"item,omitempty"`
	Error        *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
	Status     json.RawMessage            `json:"status,omitempty"`
	StatusCode json.RawMessage            `json:"status_code,omitempty"`
	Headers    map[string]json.RawMessage `json:"headers,omitempty"`
}

type responsesLedgerEntry struct {
	kind        string
	itemID      string
	outputIndex *int
	callID      string
	phase       string
	parts       map[int]string
	partOrder   []int
	call        *ToolCall
	completed   bool
}

type responsesStreamState struct {
	content                  strings.Builder
	thinking                 strings.Builder
	usage                    *UsageStats
	finishReason             string
	reasoningID              string
	sawDone                  bool
	sawThinking              bool
	pendingThinkingSeparator bool
	ledger                   []responsesLedgerEntry
	current                  *int
	textEntry                int
	textEntrySet             bool
	textBoundaryCommitted    bool
	pendingTextNewlines      string
}

func mergeResponsesToolCall(entry *responsesLedgerEntry, call ToolCall) {
	if entry.call == nil {
		entry.call = &ToolCall{}
	}
	if call.ID != "" {
		entry.call.ID = call.ID
	}
	if call.Name != "" {
		entry.call.Name = call.Name
	}
	if call.RawArguments != "" {
		entry.call.RawArguments = call.RawArguments
		entry.call.Arguments = call.Arguments
	}
	if call.ArgumentDecodeError != "" {
		entry.call.ArgumentDecodeError = call.ArgumentDecodeError
	}
	if entry.call.ID != "" {
		entry.callID = entry.call.ID
	}
}

func (entry *responsesLedgerEntry) appendPart(index int, text string) {
	if entry.parts == nil {
		entry.parts = make(map[int]string)
	}
	if _, ok := entry.parts[index]; !ok {
		entry.partOrder = append(entry.partOrder, index)
	}
	entry.parts[index] += text
}

//nolint:gocyclo // Resolve all aliases and validate every conflict before binding.
func (state *responsesStreamState) resolve(kind, id string, outputIndex *int, callID string, closeBoundary bool) (*responsesLedgerEntry, error) {
	matches, err := resolveAliasMatches(state, id, outputIndex, callID)
	if err != nil {
		return nil, err
	}
	idx := -1
	if len(matches) == 1 {
		idx = matches[0]
	}
	if idx < 0 {
		idx = state.currentCandidate(kind, id, outputIndex, callID)
	}
	if idx >= 0 {
		e := &state.ledger[idx]
		if e.kind != kind || (id != "" && e.itemID != "" && e.itemID != id) || (outputIndex != nil && e.outputIndex != nil && *e.outputIndex != *outputIndex) || (callID != "" && e.callID != "" && e.callID != callID) {
			return nil, fmt.Errorf("conflicting Codex item kind or identity")
		}
		if id != "" {
			e.itemID = id
		}
		if outputIndex != nil {
			v := *outputIndex
			e.outputIndex = &v
		}
		if callID != "" {
			e.callID = callID
		}
		v := idx
		state.current = &v
		if closeBoundary {
			state.current = nil
		}
		return e, nil
	}
	e := responsesLedgerEntry{kind: kind}
	if id != "" {
		e.itemID = id
	}
	if outputIndex != nil {
		v := *outputIndex
		e.outputIndex = &v
	}
	if callID != "" {
		e.callID = callID
	}
	state.ledger = append(state.ledger, e)
	idx = len(state.ledger) - 1
	v := idx
	state.current = &v
	if closeBoundary {
		state.current = nil
	}
	return &state.ledger[idx], nil
}

func responsesStreamStateToChatChunk(state responsesStreamState) ChatChunk {
	message := Message{Role: MessageRoleAssistant}
	blocks, calls, content := state.projected()
	if content != "" {
		message.Content = content
	}
	if state.sawThinking {
		message.ReasoningContent = state.thinking.String()
	}
	if state.reasoningID != "" || len(blocks) > 1 || hasCodexPhase(blocks) || len(calls) > 0 {
		message.ProviderMetadata = &MessageProviderMetadata{Codex: &CodexMessageMetadata{ReasoningID: state.reasoningID, Blocks: blocks}}
	}
	if len(calls) > 0 {
		message.ToolCalls = calls
	}
	return ChatChunk{
		Delta:           message,
		ContentSnapshot: true,
		Usage:           state.usage,
		Done:            true,
		FinishReason:    state.finishReason,
	}
}
