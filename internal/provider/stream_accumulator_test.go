package provider

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestStreamAccumulatorFoldsDeltasAndFinal(t *testing.T) {
	usage := &UsageStats{PromptTokens: 10, CompletionTokens: 5}
	var acc StreamAccumulator
	var emitted []string
	for _, chunk := range []ChatChunk{
		{Delta: Message{Role: MessageRoleAssistant, Content: "Hello "}},
		{Delta: Message{Role: MessageRoleAssistant, Content: "world"}},
		{Done: true, Delta: Message{Role: MessageRoleAssistant, Content: "Hello world"}, FinishReason: "stop", Usage: usage, UpstreamEndpoint: "upstream-1"},
	} {
		got, err := acc.Add(chunk)
		if err != nil {
			t.Fatalf("Add() error = %v", err)
		}
		emitted = append(emitted, got...)
	}
	response, err := acc.Finish()
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if got, want := strings.Join(emitted, ""), "Hello world"; got != want {
		t.Errorf("emitted = %q, want %q", got, want)
	}
	if got, want := response.Message.Content, "Hello world"; got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
	if response.Message.Role != MessageRoleAssistant {
		t.Errorf("role = %q, want %q", response.Message.Role, MessageRoleAssistant)
	}
	if response.FinishReason != "stop" || response.UpstreamEndpoint != "upstream-1" {
		t.Errorf("finish reason = %q, endpoint = %q, want stop and upstream-1", response.FinishReason, response.UpstreamEndpoint)
	}
	if response.Usage == nil || *response.Usage != *usage {
		t.Errorf("usage = %+v, want %+v", response.Usage, usage)
	}
}

func TestStreamAccumulatorFinalReconciliation(t *testing.T) {
	tests := []struct {
		name            string
		streamed        string
		final           string
		contentSnapshot bool
		wantContent     string
		wantFinalEmit   string
	}{
		{name: "empty streamed content", final: "XAB", wantContent: "XAB", wantFinalEmit: "XAB"},
		{name: "equal content", streamed: "AB", final: "AB", wantContent: "AB"},
		{name: "final is superset", streamed: "AB", final: "ABC", wantContent: "ABC", wantFinalEmit: "C"},
		{name: "snapshot extends streamed text", streamed: "AB", final: "ABC", contentSnapshot: true, wantContent: "ABC", wantFinalEmit: "C"},
		{name: "unrelated non-snapshot final appends", streamed: "AB", final: "XY", wantContent: "ABXY", wantFinalEmit: "XY"},
		{name: "snapshot equal to streamed text", streamed: "AB", final: "AB", contentSnapshot: true, wantContent: "AB"},
		{name: "final is prefix", streamed: "ABC", final: "AB", wantContent: "ABC"},
		{name: "snapshot shorter prefix", streamed: "ABC", final: "AB", contentSnapshot: true, wantContent: "AB"},
		{name: "empty snapshot clears content", streamed: "ABC", contentSnapshot: true, wantContent: ""},
		{name: "generic suffix final", streamed: "hel", final: "lo", wantContent: "hello", wantFinalEmit: "lo"},
		{name: "snapshot divergent final", streamed: "AB", final: "XAB", contentSnapshot: true, wantContent: "XAB"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var acc StreamAccumulator
			if tc.streamed != "" {
				if _, err := acc.Add(ChatChunk{Delta: Message{Content: tc.streamed}}); err != nil {
					t.Fatalf("Add(delta) error = %v", err)
				}
			}
			finalEmitted, err := acc.Add(ChatChunk{
				Done:            true,
				Delta:           Message{Content: tc.final},
				ContentSnapshot: tc.contentSnapshot,
			})
			if err != nil {
				t.Fatalf("Add(final) error = %v", err)
			}
			if got, want := strings.Join(finalEmitted, ""), tc.wantFinalEmit; got != want {
				t.Errorf("final emitted = %q, want %q", got, want)
			}
			response, err := acc.Finish()
			if err != nil {
				t.Fatalf("Finish() error = %v", err)
			}
			if response.Message.Content != tc.wantContent {
				t.Errorf("content = %q, want %q", response.Message.Content, tc.wantContent)
			}
		})
	}
}

func TestStreamAccumulatorCopiesFinalChunkFields(t *testing.T) {
	var acc StreamAccumulator
	metadata := &MessageProviderMetadata{Codex: &CodexMessageMetadata{ReasoningID: "reasoning-id"}}
	calls := []ToolCall{{ID: "call_1", Name: "read"}}
	chunk := ChatChunk{
		Done:              true,
		Delta:             Message{Role: MessageRoleAssistant, Content: "answer", ToolCalls: calls, ReasoningContent: "step by step", ProviderMetadata: metadata},
		FinishReason:      "stop",
		BackendState:      json.RawMessage(`{"version":1}`),
		ClearBackendState: true,
		Diagnostics:       &CallDiagnostics{Attempts: 2},
	}
	if _, err := acc.Add(chunk); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	response, err := acc.Finish()
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if string(response.BackendState) != `{"version":1}` || !response.ClearBackendState {
		t.Errorf("backend state = %q clear = %v, want the chunk's values", response.BackendState, response.ClearBackendState)
	}
	if response.Diagnostics == nil || response.Diagnostics.Attempts != 2 {
		t.Errorf("diagnostics = %+v, want attempts 2", response.Diagnostics)
	}
	if !reflect.DeepEqual(response.Message.ToolCalls, calls) {
		t.Errorf("tool calls = %+v, want %+v", response.Message.ToolCalls, calls)
	}
	if response.Message.ReasoningContent != "step by step" {
		t.Errorf("reasoning content = %q, want %q", response.Message.ReasoningContent, "step by step")
	}
	if !reflect.DeepEqual(response.Message.ProviderMetadata, metadata) {
		t.Errorf("provider metadata = %+v, want %+v", response.Message.ProviderMetadata, metadata)
	}
	// A terminal chunk that carries no diagnostics leaves the response without any.
	var plain StreamAccumulator
	if _, err := plain.Add(ChatChunk{Done: true}); err != nil {
		t.Fatalf("Add(plain) error = %v", err)
	}
	plainResponse, err := plain.Finish()
	if err != nil {
		t.Fatalf("Finish(plain) error = %v", err)
	}
	if plainResponse.Diagnostics != nil {
		t.Errorf("diagnostics = %+v, want nil", plainResponse.Diagnostics)
	}
}

func TestStreamAccumulatorRetryResetDiscardsAttempt(t *testing.T) {
	var acc StreamAccumulator
	if _, err := acc.Add(ChatChunk{
		Delta: Message{Role: MessageRoleAssistant, Content: "old", ToolCalls: []ToolCall{{ID: "call_old", Name: "read"}}},
	}); err != nil {
		t.Fatalf("Add(old) error = %v", err)
	}
	if emitted, err := acc.Add(ChatChunk{RetryReset: true}); err != nil || len(emitted) != 0 {
		t.Fatalf("Add(reset) = %v, %v, want no output", emitted, err)
	}
	if got := acc.Content(); got != "" {
		t.Errorf("content after reset = %q, want empty", got)
	}
	if _, err := acc.Add(ChatChunk{Delta: Message{Content: "new "}}); err != nil {
		t.Fatalf("Add(new) error = %v", err)
	}
	if _, err := acc.Add(ChatChunk{Done: true, Delta: Message{Content: "new answer"}, FinishReason: "stop"}); err != nil {
		t.Fatalf("Add(final) error = %v", err)
	}
	response, err := acc.Finish()
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if response.Message.Content != "new answer" || response.Message.Role != MessageRoleAssistant {
		t.Errorf("message = %+v, want the post-reset answer", response.Message)
	}
	if len(response.Message.ToolCalls) != 0 {
		t.Errorf("tool calls = %+v, want none after reset", response.Message.ToolCalls)
	}
}

func TestStreamAccumulatorErrorChunk(t *testing.T) {
	tests := []struct {
		name    string
		chunk   ChatChunk
		wantErr string
	}{
		{
			name:    "original error preserved",
			chunk:   ChatChunk{Error: "wrapped", OriginalError: errors.New("original")},
			wantErr: "original",
		},
		{
			name:    "trimmed error text",
			chunk:   ChatChunk{Error: "  stream failed  "},
			wantErr: "stream failed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var acc StreamAccumulator
			if _, err := acc.Add(ChatChunk{Delta: Message{Content: "kept"}}); err != nil {
				t.Fatalf("Add() error = %v", err)
			}
			_, err := acc.Add(tc.chunk)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("Add(error chunk) error = %v, want %q", err, tc.wantErr)
			}
			if got := acc.Content(); got != "kept" {
				t.Errorf("content after error = %q, want the pre-error text", got)
			}
		})
	}
}

func TestStreamAccumulatorFinishAndPartial(t *testing.T) {
	var acc StreamAccumulator
	if _, err := acc.Add(ChatChunk{Delta: Message{
		Content:   "partial text",
		ToolCalls: []ToolCall{{ID: "call_1", Name: "read"}},
	}}); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	if response, err := acc.Finish(); err == nil || response.Message.Content != "" {
		t.Fatalf("Finish() = %+v, %v, want missing-final error and no response", response, err)
	}
	partial := acc.Partial()
	if partial.Message.Content != "partial text" {
		t.Errorf("partial content = %q, want %q", partial.Message.Content, "partial text")
	}
	if partial.Message.Role != MessageRoleAssistant {
		t.Errorf("partial role = %q, want %q", partial.Message.Role, MessageRoleAssistant)
	}
	if len(partial.Message.ToolCalls) != 0 {
		t.Errorf("partial tool calls = %+v, want none", partial.Message.ToolCalls)
	}
	if partial.Usage != nil || partial.FinishReason != "" || partial.UpstreamEndpoint != "" || partial.BackendState != nil {
		t.Errorf("partial response = %+v, want zero response fields", partial)
	}
}

func TestStreamAccumulatorDeltaAfterFinalContinuesReconciledContent(t *testing.T) {
	tests := []struct {
		name        string
		finalChunk  ChatChunk
		tail        string
		wantContent string
		wantEmitted string
	}{
		{
			name:        "extending final chunk",
			finalChunk:  ChatChunk{Done: true, Delta: Message{Content: "ABC"}},
			tail:        "DEF",
			wantContent: "ABCDEF",
			wantEmitted: "AB|C|DEF",
		},
		{
			name:        "content snapshot final chunk",
			finalChunk:  ChatChunk{Done: true, ContentSnapshot: true, Delta: Message{Content: "ABC"}},
			tail:        "D",
			wantContent: "ABCD",
			wantEmitted: "AB|C|D",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var acc StreamAccumulator
			var emitted []string
			for _, chunk := range []ChatChunk{
				{Delta: Message{Content: "AB"}},
				tc.finalChunk,
				{Delta: Message{Content: tc.tail}},
			} {
				got, err := acc.Add(chunk)
				if err != nil {
					t.Fatalf("Add() error = %v", err)
				}
				emitted = append(emitted, got...)
			}
			response, err := acc.Finish()
			if err != nil {
				t.Fatalf("Finish() error = %v", err)
			}
			if got, want := response.Message.Content, tc.wantContent; got != want {
				t.Errorf("content = %q, want %q", got, want)
			}
			if got, want := strings.Join(emitted, "|"), tc.wantEmitted; got != want {
				t.Errorf("emitted = %q, want %q", got, want)
			}
		})
	}
}

func TestStreamAccumulatorZeroValueDefaultsAssistantRole(t *testing.T) {
	var acc StreamAccumulator
	if _, err := acc.Add(ChatChunk{Done: true, Delta: Message{Content: "answer"}}); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	response, err := acc.Finish()
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if response.Message.Role != MessageRoleAssistant {
		t.Errorf("role = %q, want %q", response.Message.Role, MessageRoleAssistant)
	}
}
