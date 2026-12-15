package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestConversationDriverWithdrawBufferedPromptPreservesOrder(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.d.Submit("one", nil, SubmitMeta{SubmissionID: "sub-1"})
	h.d.Submit("two", nil, SubmitMeta{SubmissionID: "sub-2"})
	h.d.Submit("three", nil, SubmitMeta{SubmissionID: "sub-3"})

	if !h.d.WithdrawSubmission("sub-2") {
		t.Fatal("WithdrawSubmission(sub-2) = false, want true")
	}
	if h.d.WithdrawSubmission("sub-2") {
		t.Fatal("second WithdrawSubmission(sub-2) = true, want false")
	}
	h.start()

	call := h.nextRun()
	if got := lastContent(call); got != "one\n\nthree" {
		t.Fatalf("delivered prompt = %q, want surviving prompts in order", got)
	}
	call.finish()
	h.waitQuiescent()
	for _, msg := range h.d.Snapshot().Conversation {
		if strings.Contains(msg.Content, "two") {
			t.Fatalf("conversation contains withdrawn prompt: %+v", msg)
		}
	}
}

func TestConversationDriverWithdrawPromptDropsItsSkillBlocks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		withdraw string
		want     string
	}{
		{
			name:     "withdraw first",
			withdraw: "p1",
			want:     "<c/>\n\n<a/>\n\n<d/>\n\ntwo\n\nthree",
		},
		{
			name:     "withdraw middle",
			withdraw: "p2",
			want:     "<a/>\n\n<b/>\n\n<d/>\n\none\n\nthree",
		},
		{
			name:     "withdraw last",
			withdraw: "p3",
			want:     "<a/>\n\n<b/>\n\n<c/>\n\none\n\ntwo",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newDriverHarness(t, nil, nil)
			h.d.Submit("one", nil, SubmitMeta{SkillBlocks: []string{"<a/>", "<b/>"}, SubmissionID: "p1"})
			h.d.Submit("two", nil, SubmitMeta{SkillBlocks: []string{"<c/>", "<a/>"}, SubmissionID: "p2"})
			h.d.Submit("three", nil, SubmitMeta{SkillBlocks: []string{"<d/>"}, SubmissionID: "p3"})

			if !h.d.WithdrawSubmission(tt.withdraw) {
				t.Fatalf("WithdrawSubmission(%s) = false, want true", tt.withdraw)
			}
			h.start()

			call := h.nextRun()
			if got := lastContent(call); got != tt.want {
				t.Fatalf("delivered prompt = %q, want %q", got, tt.want)
			}
			call.finish()
			h.waitQuiescent()
		})
	}
}

func TestConversationDriverWithdrawPromptKeepsDefaultSkillBlocks(t *testing.T) {
	t.Parallel()
	prepare := func(context.Context, []Message) DeliveryParts {
		return DeliveryParts{SkillBlocks: []string{"<default/>"}}
	}
	h := newDriverHarness(t, nil, prepare)
	h.d.Submit("withdrawn", nil, SubmitMeta{SkillBlocks: []string{"<leaked/>"}, SubmissionID: "p1"})
	h.d.Submit("survivor", nil, SubmitMeta{SubmissionID: "p2"})
	if !h.d.WithdrawSubmission("p1") {
		t.Fatal("WithdrawSubmission(p1) = false, want true")
	}
	h.start()

	call := h.nextRun()
	if got, want := lastContent(call), "<default/>\n\nsurvivor"; got != want {
		t.Fatalf("delivered prompt = %q, want %q", got, want)
	}
	call.finish()
	h.waitQuiescent()
}

func TestConversationDriverWithdrawConsumedPromptRejected(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("first", nil, SubmitMeta{SubmissionID: "sub-1"})
	call := h.nextRun()
	if got := lastContent(call); got != "first" {
		t.Fatalf("first message = %q, want first", got)
	}
	if h.d.WithdrawSubmission("sub-1") {
		t.Fatal("WithdrawSubmission(consumed prompt) = true, want false")
	}
	call.finish()
	h.waitQuiescent()
	h.noRun()
	if got := h.d.Snapshot().Conversation; len(got) != 2 || got[0].Content != "first" {
		t.Fatalf("conversation = %+v, want the consumed prompt and its reply", got)
	}
}

func TestConversationDriverWithdrawCorrelatedSteerPreservesOrder(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	call := h.nextRun()
	h.steers.Add(SteerMessage{ID: "s-1", Text: "one"})
	h.steers.Add(SteerMessage{ID: "s-2", Text: "two"})
	h.steers.Add(SteerMessage{ID: "s-3", Text: "three"})

	if !h.d.WithdrawSubmission("s-2") {
		t.Fatal("WithdrawSubmission(s-2) = false, want true")
	}
	if h.d.WithdrawSubmission("s-2") {
		t.Fatal("second WithdrawSubmission(s-2) = true, want false")
	}
	snap := h.steers.Snapshot()
	if len(snap) != 2 || snap[0].ID != "s-1" || snap[1].ID != "s-3" {
		t.Fatalf("remaining steers = %+v, want [s-1 s-3]", snap)
	}

	drain := call.in.DrainInbox()
	if drain.Message == nil || drain.Message.Content != "one\n\nthree" {
		t.Fatalf("drained message = %+v, want surviving steers in order", drain)
	}
	if !slices.Equal(drain.SubmissionIDs, []string{"s-1", "s-3"}) {
		t.Fatalf("drained submission ids = %v, want [s-1 s-3]", drain.SubmissionIDs)
	}
	if h.d.WithdrawSubmission("s-1") {
		t.Fatal("WithdrawSubmission(consumed steer) = true, want false")
	}
	call.finish()
	h.waitQuiescent()
}

func TestConversationDriverWithdrawRejectsEmptyIDAndNilQueue(t *testing.T) {
	t.Parallel()
	q := NewSteerQueue()
	q.Add(SteerMessage{Text: "no id"})
	h := newDriverHarnessOpts(t, nil, nil, func(opts *DriverOptions) { opts.Steers = q })

	if h.d.WithdrawSubmission("") {
		t.Fatal("WithdrawSubmission(empty) = true, want false")
	}
	if h.d.WithdrawSubmission("missing") {
		t.Fatal("WithdrawSubmission(missing) = true, want false")
	}
	if q.Len() != 1 {
		t.Fatalf("steer queue len = %d, want the unidentified message kept", q.Len())
	}

	nilQueue := newDriverHarnessOpts(t, nil, nil, func(opts *DriverOptions) { opts.Steers = nil })
	nilQueue.d.Submit("keep", nil, SubmitMeta{})
	if nilQueue.d.WithdrawSubmission("") {
		t.Fatal("WithdrawSubmission(empty) on nil steer queue = true, want false")
	}
	if nilQueue.d.WithdrawSubmission("missing") {
		t.Fatal("WithdrawSubmission(missing) on nil steer queue = true, want false")
	}
}

func TestConversationDriverWithdrawPromptDuringPrepareTurnPreventsRun(t *testing.T) {
	t.Parallel()
	gate := newGatedPrepare(0)
	h := newDriverHarness(t, nil, gate.prepare)
	h.start()
	t.Cleanup(gate.open)

	h.d.Submit("withdraw me", nil, SubmitMeta{SubmissionID: "p-1"})
	gate.waitEntered(t)
	if !h.d.WithdrawSubmission("p-1") {
		t.Fatal("WithdrawSubmission(p-1) during PrepareTurn = false, want true")
	}
	released := h.changedChan()
	gate.open()
	waitClosed(t, released)

	ctx, cancel := context.WithTimeout(context.Background(), driverTestTimeout)
	defer cancel()
	if err := h.d.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	h.noRun()
	if conv := h.d.Snapshot().Conversation; len(conv) != 0 {
		t.Fatalf("conversation = %+v, want the withdrawn prompt absent", conv)
	}
}

func TestConversationDriverWithdrawPromptRacingDrain(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()
	h.d.Submit("go", nil, SubmitMeta{})
	call := h.nextRun()

	for i := range 50 {
		id := fmt.Sprintf("prompt-%d", i)
		text := fmt.Sprintf("prompt text %d", i)
		h.d.Submit(text, nil, SubmitMeta{SubmissionID: id})

		var wg sync.WaitGroup
		barrier := make(chan struct{})
		var withdrawn bool
		var drained InboxDrain
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-barrier
			withdrawn = h.d.WithdrawSubmission(id)
		}()
		go func() {
			defer wg.Done()
			<-barrier
			drained = call.in.DrainInbox()
		}()
		close(barrier)
		wg.Wait()

		delivered := 0
		if drained.Message != nil && strings.Contains(drained.Message.Content, text) {
			delivered++
		}
		if withdrawn {
			delivered++
		}
		if delivered != 1 {
			t.Fatalf("iteration %d: prompt handled %d times (withdrawn=%v drained=%+v), want exactly once", i, delivered, withdrawn, drained)
		}
	}
	call.finish()
	h.waitQuiescent()
}

func TestConversationDriverWithdrawSteerRacingDrain(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()
	h.d.Submit("go", nil, SubmitMeta{})
	call := h.nextRun()

	for i := range 50 {
		id := fmt.Sprintf("steer-%d", i)
		text := fmt.Sprintf("steer text %d", i)
		h.steers.Add(SteerMessage{ID: id, Text: text})

		var wg sync.WaitGroup
		barrier := make(chan struct{})
		var withdrawn bool
		var drained InboxDrain
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-barrier
			withdrawn = h.d.WithdrawSubmission(id)
		}()
		go func() {
			defer wg.Done()
			<-barrier
			drained = call.in.DrainInbox()
		}()
		close(barrier)
		wg.Wait()

		delivered := 0
		if drained.Message != nil && strings.Contains(drained.Message.Content, text) {
			delivered++
		}
		if withdrawn {
			delivered++
		}
		if delivered != 1 {
			t.Fatalf("iteration %d: steer handled %d times (withdrawn=%v drained=%+v), want exactly once", i, delivered, withdrawn, drained)
		}
	}
	call.finish()
	h.waitQuiescent()
}
