package provider

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The tests in this file pin how a claude_subscription reseed that follows an
// accepted compaction is reported. The agent signals it with
// ChatRequest.HistoryCompacted, which silences the flattened-replay warning only
// for the ordinary no-state reseed. Every other reseed branch keeps its warning.

// claudeSubWantRoutineReseed asserts a turn reseeded flat without a warning and
// reported the ordinary no-state reason.
func claudeSubWantRoutineReseed(t *testing.T, got claudeSubCollected) {
	t.Helper()
	if warnings := got.warnings(); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none for a reseed that follows a compaction", warnings)
	}
	sub := got.final(t).Diagnostics.ClaudeSub
	if sub.ReseedReason != claudeSubReseedNoState {
		t.Errorf("reseed reason = %q, want %q", sub.ReseedReason, claudeSubReseedNoState)
	}
	if sub.Process != claudeSubProcessSpawn {
		t.Errorf("process = %q, want %q", sub.Process, claudeSubProcessSpawn)
	}
}

// TestClaudeSubHistoryCompactedNoStateReseedIsSilent proves a flagged request
// that starts with no stored state reseeds flat without a warning.
func TestClaudeSubHistoryCompactedNoStateReseedIsSilent(t *testing.T) {
	pool, spawner := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
	got := claudeSubRunStreamCollected(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("first"), {Role: MessageRoleAssistant, Content: "answer"}, claudeSubUserText("second")},
		HistoryCompacted: true,
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if n := spawner.callCount(); n != 1 {
		t.Fatalf("spawn count = %d, want 1", n)
	}
	claudeSubWantRoutineReseed(t, got)
	if lines := claudeSubUserLines(spawner.call(t, 0).Conn); len(lines) != 1 || !strings.Contains(lines[0], "Conversation so far") {
		t.Errorf("reseeded user lines = %q, want one rendered transcript", lines)
	}
}

// TestClaudeSubHistoryCompactedFoldIsSilent proves the non-streaming fold also
// carries no warning for the flagged reseed.
func TestClaudeSubHistoryCompactedFoldIsSilent(t *testing.T) {
	pool, _ := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
	response, err := NewClaudeSubscriptionProvider(pool, nil).ChatCompletion(context.Background(), ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("first"), {Role: MessageRoleAssistant, Content: "answer"}, claudeSubUserText("second")},
		HistoryCompacted: true,
	})
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if len(response.Warnings) != 0 {
		t.Errorf("warnings = %q, want none for a flagged reseed", response.Warnings)
	}
	if response.Diagnostics == nil || response.Diagnostics.ClaudeSub == nil {
		t.Fatalf("diagnostics = %+v, want claude_subscription measurements", response.Diagnostics)
	}
	if reason := response.Diagnostics.ClaudeSub.ReseedReason; reason != claudeSubReseedNoState {
		t.Errorf("reseed reason = %q, want %q", reason, claudeSubReseedNoState)
	}
}

// TestClaudeSubHistoryCompactedExitedProcessStillWarns proves the flag does not
// silence a reseed caused by an exited process.
func TestClaudeSubHistoryCompactedExitedProcessStillWarns(t *testing.T) {
	pool, spawner := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1), claudeSubTextTurns(t, 1))
	seed, err := pool.acquire(context.Background(), "parent", claudeSubTestSpec())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	conn := spawner.call(t, 0).Conn
	pool.release(seed)
	if err := conn.Close(context.Background()); err != nil {
		t.Fatalf("close fake conn: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !seed.exited() {
		if time.Now().After(deadline) {
			t.Fatal("the pooled process never reported exit")
		}
		time.Sleep(time.Millisecond)
	}
	got := claudeSubRunStreamCollected(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("first"), {Role: MessageRoleAssistant, Content: "answer"}, claudeSubUserText("second")},
		HistoryCompacted: true,
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if n := spawner.callCount(); n != 2 {
		t.Fatalf("spawn count = %d, want 2 (the exited process evicted)", n)
	}
	claudeSubWantFlattenedWarning(t, got)
	if reason := got.final(t).Diagnostics.ClaudeSub.ReseedReason; reason != claudeSubReseedExited {
		t.Errorf("reseed reason = %q, want %q", reason, claudeSubReseedExited)
	}
}

// TestClaudeSubHistoryCompactedUnconfirmedReseedStillWarns proves the flag does
// not silence a reseed an unconfirmed teardown forced.
func TestClaudeSubHistoryCompactedUnconfirmedReseedStillWarns(t *testing.T) {
	pool, _ := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
	pool.noteReseedKey("parent")
	got := claudeSubRunStreamCollected(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("first"), {Role: MessageRoleAssistant, Content: "answer"}, claudeSubUserText("second")},
		HistoryCompacted: true,
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	claudeSubWantFlattenedWarning(t, got)
	if reason := got.final(t).Diagnostics.ClaudeSub.ReseedReason; reason != claudeSubReseedUnconfirmed {
		t.Errorf("reseed reason = %q, want %q", reason, claudeSubReseedUnconfirmed)
	}
}

// TestClaudeSubHistoryCompactedRestoreMismatchStillWarns proves the flag does
// not silence a reseed caused by a failed restore of stored state.
func TestClaudeSubHistoryCompactedRestoreMismatchStillWarns(t *testing.T) {
	pool, spawner := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 2), claudeSubTextTurns(t, 1))
	model := claudeSubTestSpec().Model
	u1 := claudeSubUserText("read notes")
	first := claudeSubRunTurn(t, pool, ChatRequest{TransportSession: "parent", Model: model, Messages: []Message{u1}})
	stored := claudeSubDecodeState(t, first.BackendState)
	stored.PromptToolsFingerprint = "stale"
	pool.retirePooled("parent")
	got := claudeSubRunStreamCollected(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            model,
		Messages:         []Message{u1, first.Delta, claudeSubUserText("more")},
		BackendState:     claudeSubEncodeState(t, stored),
		HistoryCompacted: true,
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if n := spawner.callCount(); n != 2 {
		t.Fatalf("spawn count = %d, want 2 (the stored state reseeded on a new process)", n)
	}
	claudeSubWantFlattenedWarning(t, got)
	if reason := got.final(t).Diagnostics.ClaudeSub.ReseedReason; reason != claudeSubReseedFingerprint {
		t.Errorf("reseed reason = %q, want %q", reason, claudeSubReseedFingerprint)
	}
}

// TestClaudeSubHistoryCompactedPendingReplacementWarnsReplacementOnly proves a
// flagged reseed with a pending replacement notice reports the plain
// replacement warning, not the combined one.
func TestClaudeSubHistoryCompactedPendingReplacementWarnsReplacementOnly(t *testing.T) {
	pool, _ := claudeSubPoolWithScripts(t, claudeSubTextTurns(t, 1))
	pool.noteReplacement("parent")
	got := claudeSubRunStreamCollected(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("first"), {Role: MessageRoleAssistant, Content: "answer"}, claudeSubUserText("second")},
		HistoryCompacted: true,
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	claudeSubWantOneExactWarning(t, got, claudeSubReplacedProcessWarning)
	if pool.replacementPending("parent") {
		t.Error("the replacement notice survived being reported")
	}
}

// TestClaudeSubHistoryCompactedRetryForksWithoutWarning proves a failed first
// attempt retains its stored checkpoint and the retry forks it with its own
// recovery report, with no flattened replay warning.
func TestClaudeSubHistoryCompactedRetryForksWithoutWarning(t *testing.T) {
	assistant, st := claudeSubOpeningTurn(t)
	pool, spawner := claudeSubCrashingPool(t, 1, &claudeSubScript{}, claudeSubTextTurns(t, 1))
	got := claudeSubRunMeasuredCollected(t, pool, ChatRequest{
		TransportSession: "parent",
		Model:            claudeSubTestSpec().Model,
		Messages:         []Message{claudeSubUserText("read notes"), assistant, claudeSubUserText("more")},
		BackendState:     claudeSubEncodeState(t, st),
		HistoryCompacted: true,
	})
	if got.err != nil {
		t.Fatalf("turn error = %v", got.err)
	}
	if n := spawner.callCount(); n != 2 {
		t.Fatalf("spawn count = %d, want 2 (the crashed attempt and its forked retry)", n)
	}
	if recovery := claudeSubRecoveryLabel(got.final(t)); recovery != claudeSubRecoveryRetryPreOutput {
		t.Errorf("recovery = %q, want %q", recovery, claudeSubRecoveryRetryPreOutput)
	}
	if warnings := got.warnings(); len(warnings) != 0 {
		for _, warning := range warnings {
			if warning == claudeSubFlattenedReseedWarning || warning == claudeSubReplacedAndFlattenedWarning {
				t.Errorf("warnings = %q, want no flattened replay", warnings)
			}
		}
	}
}
