package provider

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// claudeSubMCPClaimForTest registers, opens, resolves and claims one call so
// its result lands in the host's replay window.
func claudeSubMCPClaimForTest(t *testing.T, h *claudeSubMCPHost, id, text string) {
	t.Helper()
	h.beginCall(id)
	opened := h.openCall(id)
	if opened.state != claudeSubCallAcquired || opened.waiter == nil {
		t.Fatalf("openCall(%q) = %+v, want acquired with a waiter", id, opened)
	}
	h.resolve(opened.call, claudeSubToolResult{Text: text})
	if r, ok := h.claimResult(opened.call, opened.gen); !ok || r.Text != text {
		t.Fatalf("claimResult(%q) = (%+v, %v), want %q", id, r, ok, text)
	}
}

func TestClaudeSubMCPRepeatCancelledCallReturnsCompletedError(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	if err := h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}}); err != nil {
		t.Fatalf("setTools: %v", err)
	}
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	results := make(chan *mcp.CallToolResult, 1)
	errs := make(chan error, 1)
	params := &mcp.CallToolParams{
		Name: "read",
		Meta: mcp.Meta{"claudecode/toolUseId": "toolu_cancelled"},
	}
	go func() {
		res, err := cs.CallTool(ctx, params)
		if err != nil {
			errs <- err
			return
		}
		results <- res
	}()
	claudeSubMCPWaitWaiter(t, h, "toolu_cancelled")
	h.cancelAll()
	select {
	case res := <-results:
		if !res.IsError || claudeSubMCPText(res) != "tool call cancelled" {
			t.Fatalf("cancelled result = %+v, want tool call cancelled", res)
		}
	case err := <-errs:
		t.Fatalf("cancelled CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("cancelAll did not release the call")
	}

	repeat, err := cs.CallTool(t.Context(), params)
	if err != nil {
		t.Fatalf("repeat CallTool: %v", err)
	}
	if !repeat.IsError {
		t.Error("repeat IsError = false, want true")
	}
	if got := claudeSubMCPText(repeat); got != "tool call already completed" {
		t.Errorf("repeat text = %q, want %q", got, "tool call already completed")
	}
}

func TestClaudeSubMCPReplayEvictsOldestClaimedResult(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	if err := h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}}); err != nil {
		t.Fatalf("setTools: %v", err)
	}
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	for i := 0; i <= claudeSubReplayMax; i++ {
		id := fmt.Sprintf("toolu_replay_%d", i)
		claudeSubMCPClaimForTest(t, h, id, id)
	}

	oldest := &mcp.CallToolParams{
		Name: "read",
		Meta: mcp.Meta{"claudecode/toolUseId": "toolu_replay_0"},
	}
	evicted, err := cs.CallTool(t.Context(), oldest)
	if err != nil {
		t.Fatalf("evicted CallTool: %v", err)
	}
	if !evicted.IsError {
		t.Error("evicted result IsError = false, want true")
	}
	if got := claudeSubMCPText(evicted); got != "tool call already completed" {
		t.Errorf("evicted text = %q, want %q", got, "tool call already completed")
	}

	newestID := fmt.Sprintf("toolu_replay_%d", claudeSubReplayMax)
	newest, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "read",
		Meta: mcp.Meta{"claudecode/toolUseId": newestID},
	})
	if err != nil {
		t.Fatalf("newest CallTool: %v", err)
	}
	if newest.IsError {
		t.Error("newest replay IsError = true, want false")
	}
	if got := claudeSubMCPText(newest); got != newestID {
		t.Errorf("newest replay text = %q, want %q", got, newestID)
	}
}

func TestClaudeSubMCPStaleCancelDoesNotRetireCall(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	const id = "toolu_stale_cancel"
	call := h.beginCall(id)
	first := h.openCall(id)
	second := h.openCall(id)
	if second.state != claudeSubCallAcquired || second.call != call || second.waiter == nil {
		t.Fatalf("superseding openCall = %+v, want acquired with a waiter", second)
	}

	// The old handler's ctx.Done calls cancelCall with its stale generation.
	h.cancelCall(call, first.gen)
	h.mu.Lock()
	live := h.calls[id] == call && !call.done
	h.mu.Unlock()
	if !live {
		t.Fatal("stale cancelCall retired the call now owned by the new handler")
	}
	if claudeSubMCPSignalled(second.waiter) {
		t.Fatal("stale cancelCall woke the new handler")
	}

	h.resolve(call, claudeSubToolResult{Text: "still live"})
	if !claudeSubMCPSignalled(second.waiter) {
		t.Fatal("resolve did not wake the new handler")
	}
	r, ok := h.claimResult(call, second.gen)
	if !ok || r.Text != "still live" {
		t.Fatalf("new handler claimResult = (%+v, %v), want still live", r, ok)
	}
}

func TestClaudeSubMCPStaleClaimRefused(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	const id = "toolu_stale_claim"
	call := h.beginCall(id)
	first := h.openCall(id)
	second := h.openCall(id)
	if second.state != claudeSubCallAcquired || second.call != call {
		t.Fatalf("superseding openCall = %+v, want the same call", second)
	}
	h.resolve(call, claudeSubToolResult{Text: "kept"})

	if r, ok := h.claimResult(call, first.gen); ok {
		t.Fatalf("stale claimResult = (%+v, true), want refused", r)
	}
	h.mu.Lock()
	live := h.calls[id] == call && !call.done && call.result != nil
	h.mu.Unlock()
	if !live {
		t.Fatal("stale claimResult consumed or retired the call")
	}
	r, ok := h.claimResult(call, second.gen)
	if !ok || r.Text != "kept" {
		t.Fatalf("current claimResult = (%+v, %v), want kept", r, ok)
	}
}

func TestClaudeSubMCPCloseClearsStoredReplayResults(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	const id = "toolu_close_store"
	claudeSubMCPClaimForTest(t, h, id, "stored")
	h.mu.Lock()
	storedBefore := h.retired[id].result != nil
	h.mu.Unlock()
	if !storedBefore {
		t.Fatal("claimed result was not stored for replay")
	}

	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	h.mu.Lock()
	rec := h.retired[id]
	order := len(h.replayOrder)
	h.mu.Unlock()
	if rec.result != nil {
		t.Error("Close kept a stored replay result")
	}
	if order != 0 {
		t.Errorf("replayOrder after Close = %d, want 0", order)
	}
}

func TestClaudeSubMCPReusedIDDropsOldReplay(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	const id = "toolu_reused"
	claudeSubMCPClaimForTest(t, h, id, "old")

	fresh := h.beginCall(id)
	opened := h.openCall(id)
	if opened.state != claudeSubCallAcquired || opened.call != fresh {
		t.Fatalf("fresh openCall = %+v, want the new call rather than the old replay", opened)
	}
	h.cancelCall(fresh, opened.gen)
	if last := h.openCall(id); last.state != claudeSubCallRetired {
		t.Fatalf("openCall after the fresh call cancelled = %+v, want retired without the old replay", last)
	}
}

func TestClaudeSubMCPPublishedToolsMarkedIdempotent(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	if err := h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}}); err != nil {
		t.Fatalf("setTools: %v", err)
	}
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != 1 {
		t.Fatalf("tools = %d, want 1", len(res.Tools))
	}
	tool := res.Tools[0]
	if tool.Annotations == nil {
		t.Fatal("published tool has no annotations")
	}
	if !tool.Annotations.IdempotentHint {
		t.Error("published tool idempotentHint = false, want true")
	}
	if tool.Annotations.ReadOnlyHint {
		t.Error("published tool readOnlyHint = true, want false")
	}
	if tool.Annotations.DestructiveHint != nil || tool.Annotations.OpenWorldHint != nil {
		t.Errorf("published tool set destructive/openWorld hints: %+v", tool.Annotations)
	}
}

func TestClaudeSubMCPTakeRecoveredCountsAndResets(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	if got := h.takeRecovered(); got != 0 {
		t.Fatalf("takeRecovered on a fresh host = %d, want 0", got)
	}

	const id = "toolu_recovered"
	call := h.beginCall(id)
	h.openCall(id)
	second := h.openCall(id)
	if second.state != claudeSubCallAcquired || second.call != call {
		t.Fatalf("superseding openCall = %+v, want the same call", second)
	}
	h.resolve(call, claudeSubToolResult{Text: "ok"})
	if r, ok := h.claimResult(call, second.gen); !ok || r.Text != "ok" {
		t.Fatalf("claimResult = (%+v, %v), want ok", r, ok)
	}
	if replay := h.openCall(id); replay.state != claudeSubCallReplay {
		t.Fatalf("replay openCall state = %v, want replay", replay.state)
	}
	h.mu.Lock()
	rec := h.retired[id]
	h.mu.Unlock()
	if !rec.claimed || rec.isError {
		t.Fatalf("retired record = %+v, want claimed and no error", rec)
	}

	if got := h.takeRecovered(); got != 2 {
		t.Fatalf("takeRecovered = %d, want 2 (supersede and replay)", got)
	}
	if got := h.takeRecovered(); got != 0 {
		t.Fatalf("takeRecovered after reset = %d, want 0", got)
	}
}
