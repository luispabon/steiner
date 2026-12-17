package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestClaudeSubNormalTurnRejectsUnencodableFingerprint proves a launch spec
// whose tools cannot be encoded as JSON fails before any process starts, and
// that the build-attach-input error reaches the caller unchanged.
func TestClaudeSubNormalTurnRejectsUnencodableFingerprint(t *testing.T) {
	pool, spawner := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	spec := claudeSubTestSpec()
	spec.Tools = []ToolSpec{{
		Type: "function",
		Function: ToolFunctionSpec{
			Name:       "read",
			Parameters: map[string]any{"unsupported": func() {}},
		},
	}}
	req := ChatRequest{
		TransportSession: "parent",
		Model:            spec.Model,
		Messages:         []Message{claudeSubUserText("read notes")},
	}
	err := claudeSubNormalTurn(context.Background(), pool, req, "parent", spec, func(ChatChunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "encode prompt and tools fingerprint") {
		t.Fatalf("normal turn error = %v, want the fingerprint encoding failure", err)
	}
	if n := spawner.callCount(); n != 0 {
		t.Errorf("spawn count = %d, want 0 (the request failed before attach)", n)
	}
}

// TestClaudeSubAttemptEmitReportsWarningError proves a replacement warning that
// cannot be emitted ends emitChunk before the chunk itself is forwarded.
func TestClaudeSubAttemptEmitReportsWarningError(t *testing.T) {
	pool, _ := newClaudeSubTestPool(t, ClaudeSubscriptionPoolOptions{})
	emitErr := errors.New("stream closed")
	report := &claudeSubReplacementReport{
		pool:      pool,
		key:       "parent",
		flattened: true,
		emit:      func(ChatChunk) error { return emitErr },
	}
	forwarded := false
	attempt := &claudeSubAttemptEmit{
		emit:   func(ChatChunk) error { forwarded = true; return nil },
		report: report,
	}
	err := attempt.emitChunk(ChatChunk{Delta: Message{Role: MessageRoleAssistant, Content: "answer"}})
	if !errors.Is(err, emitErr) {
		t.Fatalf("emitChunk error = %v, want %v", err, emitErr)
	}
	if forwarded {
		t.Error("chunk was forwarded after the replacement warning failed")
	}
	if attempt.visible {
		t.Error("visible was set after the replacement warning failed")
	}
}

// TestClaudeSubDecodeErrorUnconfirmedRetireMarksReseed proves a decode-stream
// failure whose teardown cannot be confirmed still ends the call and records
// that the next attach for the key must reseed.
func TestClaudeSubDecodeErrorUnconfirmedRetireMarksReseed(t *testing.T) {
	turn := claudeSubDecodeEvents(t, "turn_text.jsonl")
	// system init, message_start, the text block up to "Hello", a duplicate
	// message_start (decode error), then message_stop as the stale tail.
	broken := append([]claudeSubEvent{}, turn[:8]...)
	broken = append(broken, turn[1], turn[11])
	pool, spawner := claudeSubPoolWithScripts(t, &claudeSubScript{batches: [][]claudeSubEvent{broken}})
	pool.confirmRetire = func(*claudeSubSession) bool { return false }
	req := ChatRequest{
		TransportSession: "decode-unconfirmed",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("read notes")},
	}
	err := claudeSubTurn(context.Background(), pool, req, func(ChatChunk) error { return nil })
	if !errors.Is(err, errClaudeSubDecodeStream) {
		t.Fatalf("turn error = %v, want decode stream error", err)
	}
	if n := spawner.callCount(); n != 1 {
		t.Errorf("spawn count = %d, want 1 (a decode error never retries inline)", n)
	}
	if key := claudeSubSessionKey(req); !pool.reseedPending(key) {
		t.Errorf("unconfirmed retire recorded no reseed requirement for %q", key)
	}
}
