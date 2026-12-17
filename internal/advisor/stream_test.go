package advisor

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

func TestStreamWithEventsReconcilesFinalContent(t *testing.T) {
	tests := []struct {
		name            string
		streamed        string
		final           string
		want            string
		contentSnapshot bool
		codexMetadata   bool
	}{
		{name: "empty streamed content", final: "XAB", want: "XAB"},
		{name: "equal content", streamed: "AB", final: "AB", want: "AB"},
		{name: "final is superset", streamed: "AB", final: "ABC", want: "ABC"},
		{name: "final is prefix", streamed: "ABC", final: "AB", want: "ABC"},
		{name: "snapshot shorter prefix", streamed: "ABC", final: "AB", want: "AB", contentSnapshot: true},
		{name: "empty snapshot clears content", streamed: "ABC", want: "", contentSnapshot: true},
		{name: "generic suffix final", streamed: "hel", final: "lo", want: "hello"},
		{name: "snapshot divergent final without metadata", streamed: "AB", final: "XAB", want: "XAB", contentSnapshot: true},
		{name: "metadata alone keeps generic suffix behavior", streamed: "AB", final: "XAB", want: "ABXAB", codexMetadata: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks := make(chan provider.ChatChunk, 2)
			if tc.streamed != "" {
				chunks <- provider.ChatChunk{Delta: provider.Message{Content: tc.streamed}}
			}
			final := provider.Message{Content: tc.final}
			if tc.codexMetadata {
				final.ProviderMetadata = &provider.MessageProviderMetadata{Codex: &provider.CodexMessageMetadata{ReasoningID: "reasoning-id"}}
			}
			chunks <- provider.ChatChunk{Done: true, Delta: final, ContentSnapshot: tc.contentSnapshot}
			close(chunks)
			got, err := streamWithEvents(chunks, nil)
			if err != nil {
				t.Fatalf("streamWithEvents() error = %v", err)
			}
			if got.Message.Content != tc.want {
				t.Errorf("Content = %q, want %q", got.Message.Content, tc.want)
			}
		})
	}
}

// TestStreamWithEventsEmitsRetryDiagnostics proves both retry shapes reach the
// sink as a retry diagnostic: a provider resetting its partial stream, and a
// provider retrying before it produced output, such as the claude CLI retrying
// an API request itself.
func TestStreamWithEventsEmitsRetryDiagnostics(t *testing.T) {
	tests := []struct {
		name        string
		chunk       provider.ChatChunk
		wantAttempt int
		wantMax     int
		wantDelay   string
	}{
		{
			name: "stream reset retry",
			chunk: provider.ChatChunk{
				RetryReset:       true,
				Diagnostic:       "retrying turn 2/3",
				Severity:         "warning",
				RetryAttempt:     2,
				RetryMaxAttempts: 3,
				RetryDelay:       time.Second,
			},
			wantAttempt: 2,
			wantMax:     3,
			wantDelay:   "1s",
		},
		{
			name: "pre-output retry",
			chunk: provider.ChatChunk{
				Diagnostic:       "claude CLI retrying API request after overloaded",
				Severity:         "warning",
				RetryAttempt:     1,
				RetryMaxAttempts: 10,
				RetryDelay:       2500 * time.Millisecond,
			},
			wantAttempt: 1,
			wantMax:     10,
			wantDelay:   "2.5s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch := make(chan provider.ChatChunk, 2)
			ch <- tt.chunk
			ch <- provider.ChatChunk{Done: true, Delta: provider.Message{Content: "answer"}, FinishReason: "stop"}
			close(ch)
			sink := &toolSink{}
			got, err := streamWithEvents(ch, sink)
			if err != nil {
				t.Fatalf("streamWithEvents() error = %v", err)
			}
			if got.Message.Content != "answer" {
				t.Errorf("content = %q, want %q", got.Message.Content, "answer")
			}
			var retries []output.ProviderDiagnosticEvent
			for _, event := range sink.events {
				if payload, ok := event.Payload.(output.ProviderDiagnosticEvent); ok {
					retries = append(retries, payload)
				}
			}
			if len(retries) != 1 {
				t.Fatalf("diagnostics = %+v, want exactly one retry event", retries)
			}
			if retries[0].Kind != output.DiagnosticKindRetry || retries[0].Attempt != tt.wantAttempt ||
				retries[0].MaxAttempts != tt.wantMax || retries[0].Delay != tt.wantDelay {
				t.Errorf("retry diagnostic = %+v, want kind retry, attempt %d, max attempts %d, delay %s",
					retries[0], tt.wantAttempt, tt.wantMax, tt.wantDelay)
			}
			if retries[0].Message != tt.chunk.Diagnostic {
				t.Errorf("retry diagnostic message = %q, want %q", retries[0].Message, tt.chunk.Diagnostic)
			}
		})
	}
}

func TestStreamWithEventsPreservesUpstreamEndpoint(t *testing.T) {
	chunks := make(chan provider.ChatChunk, 1)
	chunks <- provider.ChatChunk{Done: true, Delta: provider.Message{Content: "answer"}, UpstreamEndpoint: "upstream-1"}
	close(chunks)
	got, err := streamWithEvents(chunks, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.UpstreamEndpoint != "upstream-1" {
		t.Fatalf("UpstreamEndpoint = %q, want upstream-1", got.UpstreamEndpoint)
	}
}

func TestStreamWithEventsWithoutSink(t *testing.T) {
	tests := []struct {
		name    string
		chunks  []provider.ChatChunk
		want    provider.ChatResponse
		wantErr string
	}{
		{
			name: "delta accumulation then final content appended",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "Hello "}},
				{Delta: provider.Message{Content: "world"}},
				{Done: true, Delta: provider.Message{Content: "Hello world"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "Hello world"},
				FinishReason: "stop",
			},
		},
		{
			name: "final chunk full content when message empty",
			chunks: []provider.ChatChunk{
				{Done: true, Delta: provider.Message{Content: "Only final"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "Only final"},
				FinishReason: "stop",
			},
		},
		{
			name: "error chunk with OriginalError returns that error",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "some"}},
				{Error: "oops", OriginalError: errors.New("original error")},
			},
			wantErr: "original error",
		},
		{
			name: "error chunk with only Error text returns that text",
			chunks: []provider.ChatChunk{
				{Error: "stream error occurred"},
			},
			wantErr: "stream error occurred",
		},
		{
			name: "RetryReset mid-stream resets prior accumulated content",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "old content "}},
				{RetryReset: true},
				{Delta: provider.Message{Content: "new content "}},
				{Done: true, Delta: provider.Message{Content: "new content final"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "new content final"},
				FinishReason: "stop",
			},
		},
		{
			name: "stream ends without Done",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "partial"}},
			},
			wantErr: "stream completed without a final chunk",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan provider.ChatChunk, len(tc.chunks))
			for _, c := range tc.chunks {
				ch <- c
			}
			close(ch)

			got, err := streamWithEvents(ch, nil)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("streamWithEvents() error = nil, want %q", tc.wantErr)
				}
				if gotErr := err.Error(); gotErr != tc.wantErr {
					t.Fatalf("streamWithEvents() error = %q, want %q", gotErr, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("streamWithEvents() error = %v, want nil", err)
			}
			if got.Message.Content != tc.want.Message.Content {
				t.Fatalf("content = %q, want %q", got.Message.Content, tc.want.Message.Content)
			}
			if got.Message.Role != tc.want.Message.Role {
				t.Fatalf("role = %q, want %q", got.Message.Role, tc.want.Message.Role)
			}
			if got.FinishReason != tc.want.FinishReason {
				t.Fatalf("FinishReason = %q, want %q", got.FinishReason, tc.want.FinishReason)
			}
		})
	}
}

func TestStreamWithEvents(t *testing.T) {
	tests := []struct {
		name               string
		chunks             []provider.ChatChunk
		want               provider.ChatResponse
		wantErr            string
		wantThinkingEvents []string
	}{
		{
			name: "thinking content emits thinking chunk events",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: ""}, Thinking: "Let me think about this "},
				{Delta: provider.Message{Content: ""}, Thinking: "more deeply"},
				{Done: true, Delta: provider.Message{Content: "Final answer"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "Final answer"},
				FinishReason: "stop",
			},
			wantThinkingEvents: []string{"Let me think about this ", "more deeply"},
		},
		{
			name: "nil sink does not panic",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "Hello "}, Thinking: "thinking..."},
				{Done: true, Delta: provider.Message{Content: "Hello world"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "Hello world"},
				FinishReason: "stop",
			},
		},
		{
			name: "content-only chunks emit no thinking events",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "Hello "}},
				{Delta: provider.Message{Content: "world"}},
				{Done: true, Delta: provider.Message{Content: "Hello world"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "Hello world"},
				FinishReason: "stop",
			},
			wantThinkingEvents: nil,
		},
		{
			name: "RetryReset clears state but thinking events already emitted are fine",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "old "}, Thinking: "old thinking"},
				{RetryReset: true},
				{Delta: provider.Message{Content: "new "}, Thinking: "new thinking"},
				{Done: true, Delta: provider.Message{Content: "new content"}, FinishReason: "stop"},
			},
			want: provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "new content"},
				FinishReason: "stop",
			},
			wantThinkingEvents: []string{"old thinking", "new thinking"},
		},
		{
			name: "error chunk with a sink returns the stream error",
			chunks: []provider.ChatChunk{
				{Delta: provider.Message{Content: "partial"}},
				{Error: "stream error"},
			},
			wantErr:            "stream error",
			wantThinkingEvents: []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan provider.ChatChunk, len(tc.chunks))
			for _, c := range tc.chunks {
				ch <- c
			}
			close(ch)

			var sink output.EventSink
			if tc.wantThinkingEvents != nil {
				sink = &toolSink{}
			}

			got, err := streamWithEvents(ch, sink)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("streamWithEvents() error = nil, want %q", tc.wantErr)
				}
				if gotErr := err.Error(); gotErr != tc.wantErr {
					t.Fatalf("streamWithEvents() error = %q, want %q", gotErr, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("streamWithEvents() error = %v, want nil", err)
			}
			if got.Message.Content != tc.want.Message.Content {
				t.Fatalf("content = %q, want %q", got.Message.Content, tc.want.Message.Content)
			}
			if got.Message.Role != tc.want.Message.Role {
				t.Fatalf("role = %q, want %q", got.Message.Role, tc.want.Message.Role)
			}
			if got.FinishReason != tc.want.FinishReason {
				t.Fatalf("FinishReason = %q, want %q", got.FinishReason, tc.want.FinishReason)
			}

			// Check thinking events
			if tc.wantThinkingEvents != nil {
				var gotThinking []string
				for _, e := range sink.(*toolSink).events {
					if p, ok := e.Payload.(output.ThinkingChunkEvent); ok {
						gotThinking = append(gotThinking, p.Content)
					}
				}
				if len(gotThinking) != len(tc.wantThinkingEvents) {
					t.Fatalf("thinking events = %v, want %v", gotThinking, tc.wantThinkingEvents)
				}
				for i := range gotThinking {
					if gotThinking[i] != tc.wantThinkingEvents[i] {
						t.Fatalf("thinking event[%d] = %q, want %q", i, gotThinking[i], tc.wantThinkingEvents[i])
					}
				}
			} else if ts, ok := sink.(*toolSink); ok && len(ts.events) > 0 {
				t.Fatalf("unexpected events: %v", ts.events)
			}
		})
	}
}

func TestStreamWithEventsEmitsAdvisorThinkingChunksWithAdvisorSource(t *testing.T) {
	chunks := []provider.ChatChunk{
		{Delta: provider.Message{Content: ""}, Thinking: "advisor reasoning"},
		{Done: true, Delta: provider.Message{Content: "advisor answer"}, FinishReason: "stop"},
	}

	ch := make(chan provider.ChatChunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)

	sink := &toolSink{}
	resp, err := streamWithEvents(ch, sink)

	if err != nil {
		t.Fatalf("streamWithEvents() error = %v, want nil", err)
	}
	if resp.Message.Content != "advisor answer" {
		t.Fatalf("response content = %q, want %q", resp.Message.Content, "advisor answer")
	}

	// Verify that the thinking chunk has ChunkSourceAdvisor.
	if len(sink.events) != 1 {
		t.Fatalf("event count = %d, want 1", len(sink.events))
	}
	if payload, ok := sink.events[0].Payload.(output.ThinkingChunkEvent); !ok {
		t.Fatalf("event payload type = %T, want ThinkingChunkEvent", sink.events[0].Payload)
	} else if payload.Source != output.ChunkSourceAdvisor {
		t.Fatalf("thinking chunk source = %q, want %q", payload.Source, output.ChunkSourceAdvisor)
	}
}

// TestStreamWithEventsReportsProviderDiagnostics proves an advisor stream does
// not fold a provider warning into its answer: it reaches the event sink, so the
// replacement notice behind it is visible.
func TestStreamWithEventsReportsProviderDiagnostics(t *testing.T) {
	chunks := []provider.ChatChunk{
		{Diagnostic: "provider replaced its process", Severity: "warning"},
		{Done: true, Delta: provider.Message{Content: "advisor answer"}, FinishReason: "stop"},
	}
	ch := make(chan provider.ChatChunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)

	sink := &toolSink{}
	resp, err := streamWithEvents(ch, sink)
	if err != nil {
		t.Fatalf("streamWithEvents() error = %v, want nil", err)
	}
	if resp.Message.Content != "advisor answer" {
		t.Fatalf("response content = %q, want %q", resp.Message.Content, "advisor answer")
	}
	if len(sink.events) != 1 {
		t.Fatalf("event count = %d, want one provider diagnostic", len(sink.events))
	}
	payload, ok := sink.events[0].Payload.(output.ProviderDiagnosticEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want ProviderDiagnosticEvent", sink.events[0].Payload)
	}
	if payload.Severity != "warning" || payload.Message != "provider replaced its process" {
		t.Errorf("diagnostic = %+v, want the streamed warning", payload)
	}
}

// TestStreamWithEventsFoldsFinalChunkExtras pins the wider response fields the
// shared fold copies from a terminal chunk, even though the advisor currently
// reads only content, finish reason, usage and endpoint.
func TestStreamWithEventsFoldsFinalChunkExtras(t *testing.T) {
	chunks := make(chan provider.ChatChunk, 1)
	chunks <- provider.ChatChunk{
		Done:              true,
		FinishReason:      "tool_calls",
		UpstreamEndpoint:  "upstream-2",
		Usage:             &provider.UsageStats{PromptTokens: 10, CompletionTokens: 5},
		BackendState:      json.RawMessage(`{"id":"b1"}`),
		ClearBackendState: true,
		Diagnostics:       &provider.CallDiagnostics{Attempts: 2, CacheAffinityDropped: true},
		Delta: provider.Message{
			Role:             provider.MessageRoleAssistant,
			Content:          "answer",
			ReasoningContent: "thinking summary",
			ToolCalls:        []provider.ToolCall{{ID: "call-1", Name: "read"}},
			ProviderMetadata: &provider.MessageProviderMetadata{Codex: &provider.CodexMessageMetadata{ReasoningID: "reasoning-id"}},
		},
	}
	close(chunks)

	got, err := streamWithEvents(chunks, nil)
	if err != nil {
		t.Fatalf("streamWithEvents() error = %v", err)
	}
	if got.FinishReason != "tool_calls" || got.UpstreamEndpoint != "upstream-2" {
		t.Fatalf("response finish/endpoint = %q/%q, want tool_calls/upstream-2", got.FinishReason, got.UpstreamEndpoint)
	}
	if got.Usage == nil || got.Usage.PromptTokens != 10 || got.Usage.CompletionTokens != 5 {
		t.Fatalf("response usage = %+v, want prompt 10 completion 5", got.Usage)
	}
	if string(got.BackendState) != `{"id":"b1"}` || !got.ClearBackendState {
		t.Fatalf("response backend state = %s clear=%t, want copied from the terminal chunk", got.BackendState, got.ClearBackendState)
	}
	if got.Diagnostics == nil || got.Diagnostics.Attempts != 2 || !got.Diagnostics.CacheAffinityDropped {
		t.Fatalf("response diagnostics = %+v, want attempts 2 with cache affinity dropped", got.Diagnostics)
	}
	if got.Message.Content != "answer" || got.Message.ReasoningContent != "thinking summary" {
		t.Fatalf("response message = %+v, want answer with reasoning", got.Message)
	}
	if len(got.Message.ToolCalls) != 1 || got.Message.ToolCalls[0].ID != "call-1" {
		t.Fatalf("response tool calls = %+v, want one copied call", got.Message.ToolCalls)
	}
	if got.Message.ProviderMetadata == nil || got.Message.ProviderMetadata.Codex == nil || got.Message.ProviderMetadata.Codex.ReasoningID != "reasoning-id" {
		t.Fatalf("response provider metadata = %+v, want copied codex reasoning id", got.Message.ProviderMetadata)
	}
}
