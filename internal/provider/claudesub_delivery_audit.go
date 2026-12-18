package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
)

// claudeSubAuditMax bounds the audit's remembered tool-use ids: entries and
// interrupted ids alike. The oldest is dropped first, so an abandoned entry
// cannot grow the set.
const claudeSubAuditMax = 64

// Delivery audit reasons. lost means steiner still held the call when the CLI
// recorded an error for it; mismatch means the CLI replaced a claimed non-error
// result with an error.
const (
	claudeSubAuditLost     = "lost"
	claudeSubAuditMismatch = "mismatch"
)

// claudeSubUndelivered is one tool result the model never received: its
// tool-use id, the tool name when known, and how the loss showed up.
type claudeSubUndelivered struct {
	ID       string
	ToolName string
	Reason   string
}

// claudeSubAuditEntry is the audit's record for one tool-use id. resolved is
// set once steiner resolved a result for it; an unresolved entry stays in the
// set until a later resolve or the cap drops it.
type claudeSubAuditEntry struct {
	id       string
	reason   string
	toolName string
	resolved bool
}

// claudeSubDeliveryAudit is a bounded, mutex-guarded set of tool-use ids whose
// results the CLI reported but the model never saw. It lives on the session and
// is called from the router goroutine (observer) and the delivery goroutine
// (resolve, drain), so every method takes its own lock and no session lock is
// held across a call. A nil audit records nothing.
type claudeSubDeliveryAudit struct {
	mu          sync.Mutex
	entries     []claudeSubAuditEntry
	interrupted []string
}

func claudeSubAuditHas(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// entryLocked returns the index of id's entry, appending one and dropping the
// oldest entries when the audit is full. The caller holds a.mu.
func (a *claudeSubDeliveryAudit) entryLocked(id string) int {
	for i := range a.entries {
		if a.entries[i].id == id {
			return i
		}
	}
	for len(a.entries) >= claudeSubAuditMax {
		a.entries = a.entries[1:]
	}
	a.entries = append(a.entries, claudeSubAuditEntry{id: id})
	return len(a.entries) - 1
}

// noteCLI records one CLI tool_result verdict and reports whether it was kept.
// Only lost and mismatch are kept: every other verdict means the model saw
// steiner's result. A mismatch is marked resolved because a claimed call
// already had a resolved result, and an interrupted id is ignored.
func (a *claudeSubDeliveryAudit) noteCLI(id string, verdict claudeSubCLIVerdict) bool {
	if a == nil || id == "" {
		return false
	}
	reason := claudeSubCLIVerdictReason(verdict)
	if reason == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if claudeSubAuditHas(a.interrupted, id) {
		return false
	}
	idx := a.entryLocked(id)
	a.entries[idx].reason = reason
	if verdict == claudeSubCLIMismatch {
		a.entries[idx].resolved = true
	}
	return true
}

// noteResolved marks id resolved, naming the tool when the caller knows it. The
// placeholder it creates lets a lost or mismatch verdict that arrives later still
// find the call resolved.
func (a *claudeSubDeliveryAudit) noteResolved(id, toolName string) {
	if a == nil || id == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if claudeSubAuditHas(a.interrupted, id) {
		return
	}
	idx := a.entryLocked(id)
	a.entries[idx].resolved = true
	if toolName != "" {
		a.entries[idx].toolName = toolName
	}
}

// noteInterrupted marks ids steiner interrupted: any entry is dropped and a
// later CLI tool_result for them is ignored, because the CLI's own error answer
// to an interrupt is not a delivery loss.
func (a *claudeSubDeliveryAudit) noteInterrupted(ids []string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range ids {
		if id == "" || claudeSubAuditHas(a.interrupted, id) {
			continue
		}
		for len(a.interrupted) >= claudeSubAuditMax {
			a.interrupted = a.interrupted[1:]
		}
		a.interrupted = append(a.interrupted, id)
	}
	kept := a.entries[:0]
	for _, e := range a.entries {
		if !claudeSubAuditHas(a.interrupted, e.id) {
			kept = append(kept, e)
		}
	}
	a.entries = kept
}

// clearLost drops id's lost entry once a superseding or replayed tools/call
// delivered a result for it, so the next model call does not warn falsely.
func (a *claudeSubDeliveryAudit) clearLost(id string) {
	if a == nil || id == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.entries[:0]
	for _, e := range a.entries {
		if e.id == id && e.reason == claudeSubAuditLost {
			continue
		}
		kept = append(kept, e)
	}
	a.entries = kept
}

// drain returns and removes the resolved entries whose result was lost or
// replaced. Unresolved entries stay for the call that resolves them, and an
// interrupted id is never reported.
func (a *claudeSubDeliveryAudit) drain() []claudeSubUndelivered {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []claudeSubUndelivered
	kept := a.entries[:0]
	for _, e := range a.entries {
		if claudeSubAuditHas(a.interrupted, e.id) {
			continue
		}
		if !e.resolved {
			kept = append(kept, e)
			continue
		}
		if e.reason == claudeSubAuditLost || e.reason == claudeSubAuditMismatch {
			out = append(out, claudeSubUndelivered{ID: e.id, ToolName: e.toolName, Reason: e.reason})
		}
	}
	a.entries = kept
	return out
}

// claudeSubCLIUserEnvelope is the CLI's user envelope as far as the audit reads
// it. A string content fails the array unmarshal, which is ignored.
type claudeSubCLIUserEnvelope struct {
	Message struct {
		Content []claudeSubCLIToolResult `json:"content"`
	} `json:"message"`
}

// claudeSubCLIToolResult is one message content block the audit reads.
type claudeSubCLIToolResult struct {
	Type      string `json:"type"`
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
}

// observeCLIResult records the CLI's own tool_result envelopes for the delivery
// audit. It runs on the event router goroutine, so it never blocks and never
// holds a lock across I/O. User lines can be large, so the envelope type is
// checked before any unmarshal.
func (s *claudeSubSession) observeCLIResult(ev claudeSubEvent) {
	if s.host == nil || ev.Type != "user" {
		return
	}
	var env claudeSubCLIUserEnvelope
	if err := json.Unmarshal(ev.Raw, &env); err != nil {
		slog.Debug("claude_subscription user envelope not parsed for tool results", "error", err)
		return
	}
	for _, block := range env.Message.Content {
		if block.Type != "tool_result" || block.ToolUseID == "" {
			continue
		}
		verdict := s.host.noteCLIResult(block.ToolUseID, block.IsError)
		if !s.audit.noteCLI(block.ToolUseID, verdict) {
			continue
		}
		claudeSubMCPLogVerdict(block.ToolUseID, claudeSubCLIVerdictReason(verdict))
	}
}

// noteInterruptedCalls marks the pending calls and every live host call as
// interrupted before steiner sends the control interrupt: the CLI answers them
// with its own is_error tool_result, which is not a delivery loss.
func (s *claudeSubSession) noteInterruptedCalls() {
	ids := make([]string, 0, len(s.pending))
	for _, pending := range s.pending {
		ids = append(ids, pending.ID)
	}
	if s.host != nil {
		ids = append(ids, s.host.openCallIDs()...)
	}
	s.audit.noteInterrupted(ids)
}

// claudeSubUndeliveredWarning is the warning text for one tool result the model
// did not receive. A lost result means the CLI recorded an error while Steiner
// held the call; a mismatch means the CLI recorded an error for a result
// Steiner already delivered.
func claudeSubUndeliveredWarning(u claudeSubUndelivered) string {
	name := u.ToolName
	if name == "" {
		name = u.ID
	}
	if u.Reason == claudeSubAuditMismatch {
		return fmt.Sprintf("claude_subscription: the claude CLI recorded an error for tool call %s (%s) although steiner delivered its result; the output is in steiner's history but may not be in the model's context.", name, u.ID)
	}
	return fmt.Sprintf("claude_subscription: the model did not receive the result of tool call %s (%s). The claude CLI lost its MCP connection and recorded an error instead; the output is in steiner's history but not in the model's context.", name, u.ID)
}

// claudeSubAuditEmit wraps emit so a turn reports the tool results the model
// never saw just before its terminal Done chunk. The observer runs before the
// queue push, so every envelope already consumed has a verdict by then.
func (s *claudeSubSession) claudeSubAuditEmit(ctx context.Context, emit func(ChatChunk) error) func(ChatChunk) error {
	return func(chunk ChatChunk) error {
		if !chunk.Done {
			return emit(chunk)
		}
		undelivered := s.audit.drain()
		claudeSubMetricsFrom(ctx).noteUndelivered(len(undelivered))
		for _, u := range undelivered {
			if err := emit(claudeSubWarningChunk(claudeSubUndeliveredWarning(u))); err != nil {
				return err
			}
		}
		return emit(chunk)
	}
}

// noteRecoveredCalls moves the host's supersede and replay count into this model
// call's measurements.
func (s *claudeSubSession) noteRecoveredCalls(ctx context.Context) {
	if s.host == nil {
		return
	}
	claudeSubMetricsFrom(ctx).noteRecovered(s.host.takeRecovered())
}
