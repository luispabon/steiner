package provider

import (
	"errors"
	"testing"
)

// TestClaudeSubEmitToolCallMessageReportsFinalError proves a tool-call message
// whose Done chunk cannot be emitted returns the emit failure without ending
// the turn.
func TestClaudeSubEmitToolCallMessageReportsFinalError(t *testing.T) {
	emitErr := errors.New("stream closed")
	s := &claudeSubSession{sync: &claudeSubSync{}}
	item := claudeSubDecoded{
		Kind:    claudeSubDecodeMessage,
		Message: &Message{Role: MessageRoleAssistant, ToolCalls: []ToolCall{{ID: "toolu_1", Name: "read"}}},
	}
	var ordinary *claudeSubDecoded
	done, err := s.emitClaudeSubMessage(item, func(ChatChunk) error { return emitErr }, &ordinary)
	if done {
		t.Error("done = true, want false when the final chunk could not be emitted")
	}
	if !errors.Is(err, emitErr) {
		t.Fatalf("error = %v, want %v", err, emitErr)
	}
}

// TestClaudeSubEmitOrdinaryResultReportsFinalError proves a terminal result
// with a preceding ordinary message returns the emit failure of its Done chunk.
func TestClaudeSubEmitOrdinaryResultReportsFinalError(t *testing.T) {
	emitErr := errors.New("stream closed")
	s := &claudeSubSession{sync: &claudeSubSync{}}
	ordinary := &claudeSubDecoded{
		Kind:    claudeSubDecodeMessage,
		Message: &Message{Role: MessageRoleAssistant, Content: "answer"},
		UUID:    "uuid-1",
	}
	item := claudeSubDecoded{Kind: claudeSubDecodeResult, Result: &claudeSubResult{Subtype: "success", StopReason: "end_turn"}}
	done, err := s.emitClaudeSubResult(item, func(ChatChunk) error { return emitErr }, ordinary)
	if done {
		t.Error("done = true, want false when the final chunk could not be emitted")
	}
	if !errors.Is(err, emitErr) {
		t.Fatalf("error = %v, want %v", err, emitErr)
	}
}

// TestClaudeSubEmitResultWithoutOrdinary proves a terminal result with no
// preceding ordinary message emits a bare Done chunk and reports an emit
// failure on that path too.
func TestClaudeSubEmitResultWithoutOrdinary(t *testing.T) {
	tests := []struct {
		name    string
		emitErr error
	}{
		{name: "done chunk emitted"},
		{name: "emit fails", emitErr: errors.New("stream closed")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &claudeSubSession{}
			var chunks []ChatChunk
			item := claudeSubDecoded{Kind: claudeSubDecodeResult, Result: &claudeSubResult{Subtype: "success", StopReason: "end_turn"}}
			done, err := s.emitClaudeSubResult(item, func(chunk ChatChunk) error {
				chunks = append(chunks, chunk)
				return tt.emitErr
			}, nil)
			if tt.emitErr != nil {
				if done {
					t.Error("done = true, want false on an emit failure")
				}
				if !errors.Is(err, tt.emitErr) {
					t.Fatalf("error = %v, want %v", err, tt.emitErr)
				}
				return
			}
			if !done || err != nil {
				t.Fatalf("done = %v, err = %v, want done with no error", done, err)
			}
			if len(chunks) != 1 {
				t.Fatalf("chunks = %+v, want one Done chunk", chunks)
			}
			if chunk := chunks[0]; !chunk.Done || chunk.FinishReason != "stop" || chunk.Delta.Content != "" || len(chunk.Delta.ToolCalls) != 0 {
				t.Errorf("chunk = %+v, want a bare stop Done chunk", chunk)
			}
		})
	}
}

// TestClaudeSubEmitAPIRetryWithoutNoticeEmitsNothing proves an api_retry item
// with no retry payload is skipped instead of emitting a warning.
func TestClaudeSubEmitAPIRetryWithoutNoticeEmitsNothing(t *testing.T) {
	s := &claudeSubSession{}
	emitted := false
	if err := s.emitClaudeSubAPIRetry(claudeSubDecoded{Kind: claudeSubDecodeAPIRetry}, func(ChatChunk) error {
		emitted = true
		return nil
	}); err != nil {
		t.Fatalf("emit api retry: %v", err)
	}
	if emitted {
		t.Error("api retry item with no payload emitted a chunk")
	}
}
