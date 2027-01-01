package provider

// Tests for undelivered tool-result detection: the host verdict on the CLI's
// own tool_result envelope, the session delivery audit, the user warning and
// the provider diagnostics counters.

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// claudeSubWantUndeliveredWarning is the exact warning text for toolu_1 when
// the CLI recorded an error instead of the result steiner resolved.
const claudeSubWantUndeliveredWarning = "claude_subscription: the model did not receive the result of tool call toolu_1 (toolu_1). The claude CLI lost its MCP connection and recorded an error instead; the output is in steiner's history but not in the model's context."

// claudeSubWantMismatchWarning is the exact warning text for toolu_1 when the
// CLI recorded an error after steiner had already delivered its result.
const claudeSubWantMismatchWarning = "claude_subscription: the claude CLI recorded an error for tool call toolu_1 (toolu_1) although steiner delivered its result; the output is in steiner's history but may not be in the model's context."

// claudeSubUserToolResultEvent builds the CLI's user envelope carrying one
// tool_result block, the shape the CLI writes after a tool call.
func claudeSubUserToolResultEvent(t *testing.T, id string, isError bool) claudeSubEvent {
	t.Helper()
	payload := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type":        "tool_result",
				"tool_use_id": id,
				"is_error":    isError,
				"content":     []any{map[string]any{"type": "text", "text": "connection closed"}},
			}},
		},
		"session_id": "sess-1",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode user tool result event: %v", err)
	}
	return claudeSubEvent{Type: "user", Raw: raw}
}

// claudeSubParkMCPCall starts a tools/call for id on the session's host and
// waits until its handler is parked, so the call is opened and unclaimed.
func claudeSubParkMCPCall(t *testing.T, s *claudeSubSession, id string) {
	t.Helper()
	if s.host == nil {
		t.Fatal("session has no MCP host")
	}
	cs := claudeSubMCPConnect(t, s.host, s.host.token, nil)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		_, _ = cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": id},
		})
	}()
	claudeSubMCPWaitWaiter(t, s.host, id)
}

// claudeSubWantWarningBeforeDone asserts the turn emitted exactly one warning,
// with the expected text, before its terminal Done chunk.
func claudeSubWantWarningBeforeDone(t *testing.T, got claudeSubCollected, wantText string) {
	t.Helper()
	warnings := got.warnings()
	if len(warnings) != 1 || warnings[0] != wantText {
		t.Fatalf("warnings = %q, want exactly %q", warnings, wantText)
	}
	seenWarning := false
	for _, chunk := range got.chunks {
		if chunk.Diagnostic == wantText {
			seenWarning = true
		}
		if chunk.Done && !seenWarning {
			t.Error("the warning chunk came after the Done chunk")
		}
	}
}

func TestClaudeSubDeliveryAuditDrainRules(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(a *claudeSubDeliveryAudit)
		want   []claudeSubUndelivered
		remain int
	}{
		{
			name: "resolved lost is reported",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteCLI("toolu_1", claudeSubCLILost)
				a.noteResolved("toolu_1", "read")
			},
			want: []claudeSubUndelivered{{ID: "toolu_1", ToolName: "read", Reason: claudeSubAuditLost}},
		},
		{
			name:   "unresolved lost stays for the resolving call",
			setup:  func(a *claudeSubDeliveryAudit) { a.noteCLI("toolu_1", claudeSubCLILost) },
			remain: 1,
		},
		{
			name: "mismatch is reported as resolved",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteCLI("toolu_1", claudeSubCLIMismatch)
			},
			want: []claudeSubUndelivered{{ID: "toolu_1", Reason: claudeSubAuditMismatch}},
		},
		{
			name:  "resolved placeholder without a loss is dropped",
			setup: func(a *claudeSubDeliveryAudit) { a.noteResolved("toolu_1", "read") },
		},
		{
			name: "ok and ignored verdicts record nothing",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteCLI("toolu_1", claudeSubCLIOK)
				a.noteCLI("toolu_2", claudeSubCLIIgnore)
			},
		},
		{
			name: "interrupted id is never reported",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteCLI("toolu_1", claudeSubCLILost)
				a.noteResolved("toolu_1", "read")
				a.noteInterrupted([]string{"toolu_1"})
			},
		},
		{
			name: "verdict after an interrupt is ignored",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteInterrupted([]string{"toolu_1"})
				a.noteCLI("toolu_1", claudeSubCLILost)
				a.noteResolved("toolu_1", "read")
			},
		},
		{
			name: "lost entry cleared by a recovered delivery is not reported",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteCLI("toolu_1", claudeSubCLILost)
				a.noteResolved("toolu_1", "read")
				a.clearLost("toolu_1")
			},
		},
		{
			name: "a drained entry is reported once",
			setup: func(a *claudeSubDeliveryAudit) {
				a.noteCLI("toolu_1", claudeSubCLILost)
				a.noteResolved("toolu_1", "read")
				a.drain()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &claudeSubDeliveryAudit{}
			tt.setup(a)
			if got := a.drain(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("drain() = %+v, want %+v", got, tt.want)
			}
			a.mu.Lock()
			remaining := len(a.entries)
			a.mu.Unlock()
			if remaining != tt.remain {
				t.Errorf("entries left = %d, want %d", remaining, tt.remain)
			}
		})
	}
}

func TestClaudeSubDeliveryAuditCapDropsOldest(t *testing.T) {
	a := &claudeSubDeliveryAudit{}
	for i := range claudeSubAuditMax + 4 {
		id := "toolu_" + string(rune('a'+i))
		a.noteCLI(id, claudeSubCLILost)
		a.noteResolved(id, "")
	}
	got := a.drain()
	if len(got) != claudeSubAuditMax {
		t.Fatalf("drained %d entries, want the %d-entry cap", len(got), claudeSubAuditMax)
	}
	if got[0].ID != "toolu_e" {
		t.Errorf("oldest kept id = %q, want toolu_e (the four oldest dropped)", got[0].ID)
	}
}

func TestClaudeSubMCPNoteCLIResultVerdicts(t *testing.T) {
	claim := func(t *testing.T, h *claudeSubMCPHost, id string, isError bool) {
		t.Helper()
		h.beginCall(id)
		opened := h.openCall(id)
		if opened.state != claudeSubCallAcquired || opened.waiter == nil {
			t.Fatalf("openCall(%q) = %+v, want acquired with a waiter", id, opened)
		}
		h.resolve(opened.call, claudeSubToolResult{Text: "notes body", IsError: isError})
		if _, ok := h.claimResult(opened.call, opened.gen); !ok {
			t.Fatalf("claimResult(%q) failed", id)
		}
	}
	tests := []struct {
		name       string
		setup      func(t *testing.T, h *claudeSubMCPHost)
		cliIsError bool
		want       claudeSubCLIVerdict
	}{
		{
			name:       "live opened unclaimed is lost",
			setup:      func(t *testing.T, h *claudeSubMCPHost) { h.openCall("toolu_1") },
			cliIsError: true,
			want:       claudeSubCLILost,
		},
		{
			name: "live resolved unclaimed is lost",
			setup: func(t *testing.T, h *claudeSubMCPHost) {
				opened := h.openCall("toolu_1")
				h.resolve(opened.call, claudeSubToolResult{Text: "notes body"})
			},
			cliIsError: true,
			want:       claudeSubCLILost,
		},
		{
			name:       "live never opened is ignored",
			setup:      func(t *testing.T, h *claudeSubMCPHost) { h.beginCall("toolu_1") },
			cliIsError: true,
			want:       claudeSubCLIIgnore,
		},
		{
			name:       "unknown id is ignored",
			setup:      func(t *testing.T, h *claudeSubMCPHost) {},
			cliIsError: true,
			want:       claudeSubCLIIgnore,
		},
		{
			name:       "claimed non-error vs CLI error is mismatch",
			setup:      func(t *testing.T, h *claudeSubMCPHost) { claim(t, h, "toolu_1", false) },
			cliIsError: true,
			want:       claudeSubCLIMismatch,
		},
		{
			name:       "claimed non-error and CLI non-error agree",
			setup:      func(t *testing.T, h *claudeSubMCPHost) { claim(t, h, "toolu_1", false) },
			cliIsError: false,
			want:       claudeSubCLIOK,
		},
		{
			name:       "claimed error and CLI error agree",
			setup:      func(t *testing.T, h *claudeSubMCPHost) { claim(t, h, "toolu_1", true) },
			cliIsError: true,
			want:       claudeSubCLIOK,
		},
		{
			name: "cancel retired is ignored",
			setup: func(t *testing.T, h *claudeSubMCPHost) {
				h.beginCall("toolu_1")
				h.openCall("toolu_1")
				h.cancelAll()
			},
			cliIsError: true,
			want:       claudeSubCLIIgnore,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := claudeSubMCPNewHost(t)
			tt.setup(t, h)
			if got := h.noteCLIResult("toolu_1", tt.cliIsError); got != tt.want {
				t.Errorf("noteCLIResult = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestClaudeSubUndeliveredResultWarnsNextCall covers the incident ordering: the
// CLI records its own error while the MCP call is parked, and steiner resolves
// the tool later. The next model call reports the loss once.
func TestClaudeSubUndeliveredResultWarnsNextCall(t *testing.T) {
	sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8]}}
	pool, spawner, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
	s := claudeSubLiveSession(pool, key)
	if s == nil {
		t.Fatal("tool loop left no live session")
	}
	claudeSubParkMCPCall(t, s, "toolu_1")
	conn := spawner.call(t, 0).Conn
	conn.push(claudeSubUserToolResultEvent(t, "toolu_1", true))
	// The router reads the pushed envelope on its own goroutine, so the call
	// has to be judged lost before the next turn claims it.
	claudeSubWantAuditLost(t, s, "toolu_1")
	for _, ev := range claudeSubDecodeEvents(t, "turn_text.jsonl") {
		conn.push(ev)
	}

	req := claudeSubDrainRequest(key, model, history...)
	req.Tools = tools
	got := claudeSubRunCollected(t, pool, req)
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	claudeSubWantWarningBeforeDone(t, got, claudeSubWantUndeliveredWarning)
	if left := s.audit.drain(); len(left) != 0 {
		t.Errorf("audit left %+v, want drained", left)
	}
}

// claudeSubWantAuditLost blocks until the session's audit holds a lost entry
// for id, so a test proceeds only after the CLI envelope was observed.
func claudeSubWantAuditLost(t *testing.T, s *claudeSubSession, id string) {
	t.Helper()
	deadline := time.Now().Add(claudeSubMCPTestTimeout)
	for time.Now().Before(deadline) {
		s.audit.mu.Lock()
		found := false
		for _, e := range s.audit.entries {
			if e.id == id && e.reason == claudeSubAuditLost {
				found = true
			}
		}
		s.audit.mu.Unlock()
		if found {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("audit never recorded a lost entry for %q", id)
}

// claudeSubWantMCPWaiter blocks until a supersede left the host with a parked
// handler for id, so the repeat tools/call has taken the call over.
func claudeSubWantMCPWaiter(t *testing.T, h *claudeSubMCPHost, id string) {
	t.Helper()
	deadline := time.Now().Add(claudeSubMCPTestTimeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		call := h.calls[id]
		superseded := h.recovered > 0 && call != nil && call.waiter != nil
		h.mu.Unlock()
		if superseded {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("a repeat tools/call never superseded %q", id)
}

// TestClaudeSubRecoveredRetryClearsLostWarning covers a lost audit entry that a
// retry made stale: the CLI recorded its error while the call was parked, then
// a repeat tools/call superseded the parked handler and claimed the result for
// the same id. The next model call must not warn.
func TestClaudeSubRecoveredRetryClearsLostWarning(t *testing.T) {
	sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8]}}
	pool, spawner, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
	s := claudeSubLiveSession(pool, key)
	if s == nil {
		t.Fatal("tool loop left no live session")
	}
	claudeSubParkMCPCall(t, s, "toolu_1")
	conn := spawner.call(t, 0).Conn
	conn.push(claudeSubUserToolResultEvent(t, "toolu_1", true))
	claudeSubWantAuditLost(t, s, "toolu_1")

	cs := claudeSubMCPConnect(t, s.host, s.host.token, nil)
	retry := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_1"},
		})
		retry <- err
	}()
	claudeSubWantMCPWaiter(t, s.host, "toolu_1")
	s.host.resolve(claudeSubHostCallHandle(s, "toolu_1"), claudeSubToolResult{Text: "notes body"})
	select {
	case err := <-retry:
		if err != nil {
			t.Fatalf("retry tools/call: %v", err)
		}
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("the retry tools/call never returned the resolved result")
	}

	for _, ev := range claudeSubDecodeEvents(t, "turn_text.jsonl") {
		conn.push(ev)
	}
	req := claudeSubDrainRequest(key, model, history...)
	req.Tools = tools
	got := claudeSubRunCollected(t, pool, req)
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if warnings := got.warnings(); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none after the retry delivered the result", warnings)
	}
}

// TestClaudeSubLateMismatchWarnsNextCall covers the CLI writing its error after
// the old handler claimed a non-error result, during the same model call.
func TestClaudeSubLateMismatchWarnsNextCall(t *testing.T) {
	batch := append([]claudeSubEvent{claudeSubUserToolResultEvent(t, "toolu_1", true)}, claudeSubDecodeEvents(t, "turn_text.jsonl")...)
	sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8], batch}}
	pool, _, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
	s := claudeSubLiveSession(pool, key)
	if s == nil {
		t.Fatal("tool loop left no live session")
	}
	claudeSubParkMCPCall(t, s, "toolu_1")
	// The parked handler's claim on toolu_1 decides whether the CLI's own
	// tool_result reads as a mismatch or a loss, so hold the CLI's reply until
	// the claim retired the call.
	sc.mu.Lock()
	sc.beforeUser = func() { claudeSubMCPWaitRetired(t, s.host, "toolu_1") }
	sc.mu.Unlock()

	next := append(append([]Message{}, history...), claudeSubUserText("carry on"))
	req := claudeSubDrainRequest(key, model, next...)
	req.Tools = tools
	got := claudeSubRunCollected(t, pool, req)
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	claudeSubWantWarningBeforeDone(t, got, claudeSubWantMismatchWarning)
	if n := claudeSubHostCallCount(s); n != 0 {
		t.Errorf("live MCP calls = %d, want the claimed call retired", n)
	}
}

// TestClaudeSubNormalToolResultNoWarning proves a delivered tool result whose
// CLI envelope agrees raises no warning.
func TestClaudeSubNormalToolResultNoWarning(t *testing.T) {
	normal := claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[8]
	batch := append([]claudeSubEvent{normal}, claudeSubDecodeEvents(t, "turn_text.jsonl")...)
	sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8], batch}}
	pool, _, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
	s := claudeSubLiveSession(pool, key)
	if s == nil {
		t.Fatal("tool loop left no live session")
	}
	claudeSubParkMCPCall(t, s, "toolu_1")
	// The parked handler's claim on toolu_1 decides whether the CLI's own
	// tool_result reads as a mismatch or a loss, so hold the CLI's reply until
	// the claim retired the call.
	sc.mu.Lock()
	sc.beforeUser = func() { claudeSubMCPWaitRetired(t, s.host, "toolu_1") }
	sc.mu.Unlock()

	next := append(append([]Message{}, history...), claudeSubUserText("carry on"))
	req := claudeSubDrainRequest(key, model, next...)
	req.Tools = tools
	got := claudeSubRunCollected(t, pool, req)
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if warnings := got.warnings(); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none for a delivered tool result", warnings)
	}
}

// TestClaudeSubInterruptNoUndeliveredWarning proves the CLI's own interrupt
// tool_result, followed by a late steiner resolve, is never reported.
func TestClaudeSubInterruptNoUndeliveredWarning(t *testing.T) {
	tools := []ToolSpec{{Type: "function", Function: ToolFunctionSpec{Name: "read"}}}
	sc := &claudeSubScript{
		batches: [][]claudeSubEvent{
			claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:3],
			claudeSubDecodeEvents(t, "turn_text.jsonl"),
		},
		interrupt: &claudeSubInterruptReply{events: claudeSubDecodeEvents(t, "interrupt_tool_stream.jsonl")},
	}
	pool, spawner := claudeSubPoolWithScripts(t, sc)
	model := claudeSubTestSpec().Model
	spec := claudeSubTestSpec()
	spec.Tools = tools
	seed, err := pool.acquire(context.Background(), "child-1", spec)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	conn := spawner.call(t, 0).Conn
	pool.release(seed)

	req := claudeSubDrainRequest("child-1", model, claudeSubUserText(claudeSubDrainFirstUser))
	req.Tools = tools
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- claudeSubTurn(ctx, pool, req, claudeSubRecoveryNoop) }()
	var s *claudeSubSession
	for deadline := time.Now().Add(claudeSubMCPTestTimeout); s == nil && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if live := claudeSubLiveSession(pool, "child-1"); live != nil && live.host != nil && claudeSubHostCallCount(live) > 0 {
			s = live
		}
	}
	if s == nil {
		t.Fatal("the streamed tool_use never registered an MCP call")
	}
	claudeSubParkMCPCall(t, s, "toolu_1")
	captured := claudeSubHostCallHandle(s, "toolu_1")
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled turn returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled turn did not return")
	}

	s.host.resolve(captured, claudeSubToolResult{Text: "late result"})
	followUp := claudeSubDrainRequest("child-1", model, claudeSubUserText(claudeSubDrainFirstUser), claudeSubUserText("keep going"))
	followUp.Tools = tools
	got := claudeSubRunCollected(t, pool, followUp)
	if conn.isClosed() {
		t.Error("the interrupt drained and left the process reusable, but it was retired")
	}
	if got.err != nil {
		t.Fatalf("follow-up error = %v", got.err)
	}
	if warnings := got.warnings(); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none after an interrupt", warnings)
	}
}

// claudeSubHostCallHandle returns the host's live call for id, or nil.
func claudeSubHostCallHandle(s *claudeSubSession, id string) *claudeSubCall {
	s.host.mu.Lock()
	defer s.host.mu.Unlock()
	return s.host.calls[id]
}

// TestClaudeSubUnopenedCallNoUndeliveredWarning proves a CLI error envelope for
// an id whose tools/call never arrived is ignored: the CLI rejected it locally.
func TestClaudeSubUnopenedCallNoUndeliveredWarning(t *testing.T) {
	batch := append([]claudeSubEvent{claudeSubUserToolResultEvent(t, "toolu_1", true)}, claudeSubDecodeEvents(t, "turn_text.jsonl")...)
	sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8], batch}}
	pool, _, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
	next := append(append([]Message{}, history...), claudeSubUserText("carry on"))
	req := claudeSubDrainRequest(key, model, next...)
	req.Tools = tools
	got := claudeSubRunCollected(t, pool, req)
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if warnings := got.warnings(); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none for an id no tools/call opened", warnings)
	}
}

// TestClaudeSubNilHostNoUndeliveredWarning proves a session without an MCP host
// ignores CLI tool_result envelopes: no panic and no warning.
func TestClaudeSubNilHostNoUndeliveredWarning(t *testing.T) {
	batch := append([]claudeSubEvent{claudeSubUserToolResultEvent(t, "toolu_x", true)}, claudeSubDecodeEvents(t, "turn_text.jsonl")...)
	pool, _ := claudeSubPoolWithScripts(t, &claudeSubScript{batches: [][]claudeSubEvent{batch}})
	got := claudeSubRunCollected(t, pool, ChatRequest{
		TransportSession: "no-tools",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("hi")},
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if s := claudeSubLiveSession(pool, "no-tools"); s != nil && s.host != nil {
		t.Fatal("tool-less session has an MCP host")
	}
	if warnings := got.warnings(); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none without a host", warnings)
	}
}

// claudeSubRunStreamWithLog runs one streamed call and collects its chunks.
func claudeSubRunStreamWithLog(t *testing.T, pool *ClaudeSubscriptionPool, req ChatRequest, streamLog *StreamErrorLogger) claudeSubCollected {
	t.Helper()
	stream, err := claudeSubStream(context.Background(), pool, req, streamLog)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	var got claudeSubCollected
	for chunk := range stream {
		got.chunks = append(got.chunks, chunk)
	}
	return got
}

func TestClaudeSubDiagnosticsUndeliveredAndRecoveredCounters(t *testing.T) {
	t.Run("undelivered appears on the call that drained it", func(t *testing.T) {
		sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8]}}
		pool, spawner, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
		s := claudeSubLiveSession(pool, key)
		claudeSubParkMCPCall(t, s, "toolu_1")
		conn := spawner.call(t, 0).Conn
		conn.push(claudeSubUserToolResultEvent(t, "toolu_1", true))
		for _, ev := range claudeSubDecodeEvents(t, "turn_text.jsonl") {
			conn.push(ev)
		}
		streamLog, logPath := claudeSubDiagLogger(t)
		req := claudeSubDrainRequest(key, model, history...)
		req.Tools = tools
		claudeSubRunStreamWithLog(t, pool, req, streamLog)
		rec := claudeSubDiagOneRecord(t, logPath)
		if rec.ToolResultsUndelivered != 1 {
			t.Errorf("tool_results_undelivered = %d, want 1", rec.ToolResultsUndelivered)
		}
		if rec.ToolCallsRecovered != 0 {
			t.Errorf("tool_calls_recovered = %d, want 0", rec.ToolCallsRecovered)
		}
	})

	t.Run("recovered appears on the call that took it", func(t *testing.T) {
		sc := &claudeSubScript{batches: [][]claudeSubEvent{claudeSubDecodeEvents(t, "turn_tool_use.jsonl")[:8]}}
		pool, spawner, key, model, tools, history := claudeSubToolLoopSetup(t, sc)
		s := claudeSubLiveSession(pool, key)
		// A repeat tools/call supersedes the parked handler: one recovery.
		s.host.openCall("toolu_1")
		s.host.openCall("toolu_1")
		conn := spawner.call(t, 0).Conn
		for _, ev := range claudeSubDecodeEvents(t, "turn_text.jsonl") {
			conn.push(ev)
		}
		streamLog, logPath := claudeSubDiagLogger(t)
		req := claudeSubDrainRequest(key, model, history...)
		req.Tools = tools
		claudeSubRunStreamWithLog(t, pool, req, streamLog)
		rec := claudeSubDiagOneRecord(t, logPath)
		if rec.ToolCallsRecovered != 1 {
			t.Errorf("tool_calls_recovered = %d, want 1", rec.ToolCallsRecovered)
		}
		if rec.ToolResultsUndelivered != 0 {
			t.Errorf("tool_results_undelivered = %d, want 0", rec.ToolResultsUndelivered)
		}
		if n := s.host.takeRecovered(); n != 0 {
			t.Errorf("takeRecovered() = %d after the call, want reset to 0", n)
		}
	})

	t.Run("zero counters are omitted", func(t *testing.T) {
		pool, _ := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
		streamLog, logPath := claudeSubDiagLogger(t)
		claudeSubRunStreamWithLog(t, pool, ChatRequest{
			TransportSession: "audit-zero",
			Model:            claudeSubTestSpec().Model,
			Messages:         []Message{claudeSubUserText("hi")},
		}, streamLog)
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read stream error log: %v", err)
		}
		for _, key := range []string{"tool_results_undelivered", "tool_calls_recovered"} {
			if strings.Contains(string(raw), key) {
				t.Errorf("record contains %q, want omitted when zero: %s", key, raw)
			}
		}
	})
}
