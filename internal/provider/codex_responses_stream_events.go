package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

func decodeResponsesStreamWithHandler(_ context.Context, body io.Reader, emit func(ChatChunk) error) error {
	reader := bufio.NewReader(body)
	state := responsesStreamState{}

	for {
		event, err := readSSEEvent(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if flushErr := flushPendingResponsesText(&state, emit); flushErr != nil {
				return flushErr
			}
			return err
		}
		if len(event) == 0 {
			continue
		}
		done, err := processResponsesStreamEvent(&state, event, emit)
		if err != nil {
			return err
		}
		if done {
			break
		}
	}

	if err := flushResponsesStreamState(emit, &state); err != nil {
		return err
	}
	if !state.sawDone && state.finishReason == "" {
		return fmt.Errorf("stream completed without a final chunk: %w", io.ErrUnexpectedEOF)
	}
	return nil
}

func processResponsesStreamEvent(state *responsesStreamState, event string, emit func(ChatChunk) error) (bool, error) {
	if event == "[DONE]" {
		if err := flushPendingResponsesText(state, emit); err != nil {
			return false, err
		}
		state.sawDone = true
		return true, nil
	}

	payload, err := decodeResponsesStreamEventText(event)
	if err != nil {
		return false, err
	}
	if err := responsesStreamEventError(payload, event); err != nil {
		return false, err
	}
	return dispatchResponsesStreamEvent(state, payload, emit)
}

// responsesStreamEventError converts an error-carrying frame into the classified
// HTTP error or plain stream error the caller expects.
func responsesStreamEventError(payload responsesStreamEvent, frame string) error {
	if payload.Error == nil {
		return nil
	}
	if httpErr := responsesFrameHTTPError(&payload, frame); httpErr != nil {
		return httpErr
	}
	if payload.Error.Message != "" {
		return fmt.Errorf("responses stream error: %s", payload.Error.Message)
	}
	return errors.New("responses stream error")
}

func dispatchResponsesStreamEvent(state *responsesStreamState, payload responsesStreamEvent, emit func(ChatChunk) error) (bool, error) {
	switch payload.Type {
	case "response.output_item.added":
		return false, handleResponsesOutputItemAdded(state, payload)
	case "response.output_text.delta":
		return handleResponsesTextDelta(state, payload, emit)
	case "response.output_text.done":
		return handleResponsesTextDone(state, payload)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		return handleResponsesReasoningDelta(state, payload.Delta, emit)
	case "response.reasoning_summary_part.added", "response.reasoning_summary_text.done":
		state.pendingThinkingSeparator = true
		return false, nil
	case "response.output_item.done":
		return handleResponsesOutputItemDone(state, payload.Item, payload.OutputIndex, emit)
	case "response.completed", "response.incomplete":
		return handleResponsesCompleted(state, payload.Response, emit)
	case "response.failed":
		if err := flushPendingResponsesText(state, emit); err != nil {
			return false, err
		}
		return false, responsesFailedError(payload.Response)
	}
	return false, nil
}

func handleResponsesOutputItemAdded(state *responsesStreamState, payload responsesStreamEvent) error {
	if payload.Item.Type != "message" && payload.Item.Type != "function_call" {
		return nil
	}
	entry, err := state.resolve(payload.Item.Type, payload.Item.ID, payload.OutputIndex, payload.Item.CallID, payload.Item.Type == "function_call")
	if err != nil {
		return err
	}
	if payload.Item.Phase != "" {
		entry.phase = payload.Item.Phase
	}
	return nil
}

// decodeResponsesStreamEventText parses one SSE frame. A truncated frame keeps
// its own sentinel so callers can tell it apart from malformed JSON.
func decodeResponsesStreamEventText(event string) (responsesStreamEvent, error) {
	var payload responsesStreamEvent
	if err := json.Unmarshal([]byte(event), &payload); err != nil {
		if strings.Contains(err.Error(), "unexpected end of JSON input") {
			return responsesStreamEvent{}, fmt.Errorf("%w: %w", errDecodeStreamChunkUnexpected, err)
		}
		return responsesStreamEvent{}, fmt.Errorf("%w: %w", errDecodeStreamChunk, err)
	}
	return payload, nil
}

func handleResponsesTextDelta(state *responsesStreamState, payload responsesStreamEvent, emit func(ChatChunk) error) (bool, error) {
	delta := payload.Delta
	if delta == "" {
		return false, nil
	}
	entry, err := state.resolve("message", payload.ItemID, payload.OutputIndex, "", false)
	if err != nil {
		return false, err
	}
	entryIndex := *state.current
	if state.textEntrySet && state.textEntry != entryIndex {
		if err := flushPendingResponsesText(state, emit); err != nil {
			return false, err
		}
		state.textEntrySet = false
	}
	if !state.textEntrySet {
		state.textEntry = entryIndex
		state.textEntrySet = true
		state.textBoundaryCommitted = false
	}
	part := 0
	if payload.ContentIndex != nil {
		part = *payload.ContentIndex
	}
	entry.appendPart(part, delta)
	output := delta
	if !state.textBoundaryCommitted && strings.Trim(delta, "\n") == "" {
		state.pendingTextNewlines += delta
		return false, nil
	}
	if !state.textBoundaryCommitted {
		output = codexMessageBoundary(state.content.String(), state.pendingTextNewlines+delta) + state.pendingTextNewlines + delta
		state.pendingTextNewlines = ""
		state.textBoundaryCommitted = true
	}
	state.content.WriteString(output)
	return false, emit(ChatChunk{Delta: Message{Role: MessageRoleAssistant, Content: output}})
}

func flushPendingResponsesText(state *responsesStreamState, emit func(ChatChunk) error) error {
	if state.pendingTextNewlines == "" {
		return nil
	}
	output := codexMessageBoundary(state.content.String(), state.pendingTextNewlines) + state.pendingTextNewlines
	state.pendingTextNewlines = ""
	state.textBoundaryCommitted = true
	state.content.WriteString(output)
	if emit != nil {
		return emit(ChatChunk{Delta: Message{Role: MessageRoleAssistant, Content: output}})
	}
	return nil
}

func handleResponsesReasoningDelta(state *responsesStreamState, delta string, emit func(ChatChunk) error) (bool, error) {
	if delta == "" {
		return false, nil
	}
	prefix := ""
	if state.pendingThinkingSeparator && state.thinking.Len() > 0 && !strings.HasSuffix(state.thinking.String(), "\n") {
		prefix = "\n"
	}
	state.pendingThinkingSeparator = false
	state.thinking.WriteString(prefix + delta)
	state.sawThinking = true
	return false, emit(ChatChunk{Thinking: prefix + delta})
}

func handleResponsesOutputItemDone(state *responsesStreamState, item responsesItem, outputIndex *int, emit func(ChatChunk) error) (bool, error) {
	if item.Type == "reasoning" {
		if err := flushPendingResponsesText(state, emit); err != nil {
			return false, err
		}
		state.reasoningID = item.ID
		state.pendingThinkingSeparator = true
		state.current = nil
		return false, nil
	}
	if item.Type == "message" {
		if err := flushPendingResponsesText(state, emit); err != nil {
			return false, err
		}
		entry, err := state.resolve("message", item.ID, outputIndex, "", true)
		if err != nil {
			return false, err
		}
		if item.Phase != "" {
			entry.phase = item.Phase
		}
		// Content without text must not erase the deltas already streamed.
		if item.Content != nil && responsesContentText(item.Content) != "" {
			entry.parts = make(map[int]string)
			entry.partOrder = nil
			for i, part := range item.Content {
				if text, ok := responsesPartText(part); ok {
					entry.parts[i] = text
					entry.partOrder = append(entry.partOrder, i)
				}
			}
		}
		state.current = nil
		return false, nil
	}
	if item.Type != "function_call" {
		return false, nil
	}
	if err := flushPendingResponsesText(state, emit); err != nil {
		return false, err
	}
	entry, err := state.resolve("function_call", item.ID, outputIndex, item.CallID, false)
	if err != nil {
		return false, err
	}
	callItem := item
	if callItem.CallID == "" {
		callItem.CallID = entry.callID
	}
	call := responsesToolCall(callItem)
	mergeResponsesToolCall(entry, call)
	state.current = nil
	entry.completed = true
	state.current = nil
	return false, nil
}

func handleResponsesTextDone(state *responsesStreamState, payload responsesStreamEvent) (bool, error) {
	entry, err := state.resolve("message", payload.ItemID, payload.OutputIndex, "", false)
	if err != nil {
		return false, err
	}
	index := 0
	if payload.ContentIndex != nil {
		index = *payload.ContentIndex
	}
	if entry.parts == nil {
		entry.parts = make(map[int]string)
	}
	if _, ok := entry.parts[index]; !ok {
		entry.partOrder = append(entry.partOrder, index)
	}
	text := payload.Text
	if text == "" {
		text = payload.Delta
	}
	// An empty done text must not erase the deltas already streamed for this part.
	if text != "" {
		entry.parts[index] = text
	}
	return false, nil
}

// handleResponsesCompleted folds the terminal response into the stream state,
// letting a nonempty final output override the streamed ledger.
func handleResponsesCompleted(state *responsesStreamState, response responsesResponse, emit func(ChatChunk) error) (bool, error) {
	state.sawDone = true
	resp, err := normalizeResponsesResponse(response)
	if err != nil {
		return false, err
	}
	if err := reconcileCompletedResponsesLedger(state, response, resp, emit); err != nil {
		return false, err
	}
	if resp.Message.ReasoningContent != "" && !state.sawThinking {
		state.thinking.WriteString(resp.Message.ReasoningContent)
		state.sawThinking = true
	}
	if resp.Message.ProviderMetadata != nil && resp.Message.ProviderMetadata.Codex != nil && resp.Message.ProviderMetadata.Codex.ReasoningID != "" && state.reasoningID == "" {
		state.reasoningID = resp.Message.ProviderMetadata.Codex.ReasoningID
	}
	state.usage = resp.Usage
	state.finishReason = resp.FinishReason
	return true, nil
}

// reconcileCompletedResponsesLedger rebuilds the ledger from a nonempty final
// output, or appends the normalized calls when the output is empty.
func reconcileCompletedResponsesLedger(state *responsesStreamState, response responsesResponse, resp ChatResponse, emit func(ChatChunk) error) error {
	if len(response.Output) == 0 {
		if err := flushPendingResponsesText(state, emit); err != nil {
			return err
		}
		_, _, text := state.projected()
		state.content.Reset()
		state.content.WriteString(text)
		if text == "" && resp.Message.Content != "" {
			state.content.WriteString(resp.Message.Content)
		}
		for _, call := range resp.Message.ToolCalls {
			e := responsesLedgerEntry{kind: "function_call", call: &call, callID: call.ID, completed: true}
			state.ledger = append(state.ledger, e)
		}
		return nil
	}
	ledger := completedResponsesItems(response.Output, state.ledger)
	_, _, text := (&responsesStreamState{ledger: ledger}).projected()
	_, _, held := state.projected()
	if text == "" && held != "" {
		// A final output with no message text must not erase streamed text; its calls still apply.
		ledger = keepStreamedMessages(ledger, state.ledger)
	} else {
		streamed := state.content.String()
		if strings.HasPrefix(text, streamed) && len(text) > len(streamed) {
			if err := emit(ChatChunk{Delta: Message{Role: MessageRoleAssistant, Content: text[len(streamed):]}}); err != nil {
				return err
			}
		}
		state.content.Reset()
		state.content.WriteString(text)
	}
	state.ledger = ledger
	state.textEntrySet = false
	state.textBoundaryCommitted = false
	state.pendingTextNewlines = ""
	return nil
}

func flushResponsesStreamState(emit func(ChatChunk) error, state *responsesStreamState) error {
	if err := flushPendingResponsesText(state, emit); err != nil {
		return err
	}
	_, calls, content := state.projected()
	if content == "" && len(calls) == 0 && !state.sawThinking && state.finishReason == "" && state.usage == nil {
		return nil
	}
	return emit(responsesStreamStateToChatChunk(*state))
}

func hasCodexPhase(blocks []CodexMessageBlock) bool {
	for _, block := range blocks {
		if block.Phase != "" {
			return true
		}
	}
	return false
}
