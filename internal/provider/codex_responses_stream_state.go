package provider

import (
	"encoding/json"
	"errors"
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
		if responsesIdentityConflicts(e, kind, id, outputIndex, callID) {
			return nil, errors.New("conflicting Codex item kind or identity")
		}
		applyResponsesLedgerIdentity(e, id, outputIndex, callID)
		state.setCurrent(idx, closeBoundary)
		return e, nil
	}
	state.ledger = append(state.ledger, responsesLedgerEntry{kind: kind})
	idx = len(state.ledger) - 1
	applyResponsesLedgerIdentity(&state.ledger[idx], id, outputIndex, callID)
	state.setCurrent(idx, closeBoundary)
	return &state.ledger[idx], nil
}

// responsesIdentityConflicts reports whether an existing ledger entry holds a
// different kind or a different non-empty identity value than the incoming one.
func responsesIdentityConflicts(e *responsesLedgerEntry, kind, id string, outputIndex *int, callID string) bool {
	if e.kind != kind {
		return true
	}
	if id != "" && e.itemID != "" && e.itemID != id {
		return true
	}
	if outputIndex != nil && e.outputIndex != nil && *e.outputIndex != *outputIndex {
		return true
	}
	return callID != "" && e.callID != "" && e.callID != callID
}

func applyResponsesLedgerIdentity(e *responsesLedgerEntry, id string, outputIndex *int, callID string) {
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
}

// setCurrent binds the ledger entry as the cursor for later deltas;
// closeBoundary leaves no open cursor for entries that take no deltas.
func (state *responsesStreamState) setCurrent(idx int, closeBoundary bool) {
	if closeBoundary {
		state.current = nil
		return
	}
	v := idx
	state.current = &v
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
