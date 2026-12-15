package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// stoppedBoundaryCall is a fake run that blocks until the test releases it,
// then calls DrainInbox to simulate the runner's post-cancel turn-boundary
// drain before returning a cancelled result.
type stoppedBoundaryCall struct {
	ctx     context.Context
	in      DriverRunInput
	release chan struct{}
	out     DriverRunOutput
	drain   chan InboxDrain
}

// TestConversationDriverStoppedRunBoundarySkipsLaterInput proves a stopped
// run's boundary drain consumes nothing even when a later prompt or steer has
// already lifted the stop hold, and that the input starts the next run.
func TestConversationDriverStoppedRunBoundarySkipsLaterInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		queue func(t *testing.T, h *driverHarness)
		want  string
	}{
		{
			name: "prompt",
			queue: func(t *testing.T, h *driverHarness) {
				h.d.Submit("later prompt", nil, SubmitMeta{SubmissionID: "p2"})
			},
			want: "later prompt",
		},
		{
			name: "steer",
			queue: func(t *testing.T, h *driverHarness) {
				h.steers.Add(SteerMessage{ID: "s2", Text: "later steer"})
				h.d.NotifySteer()
			},
			want: "later steer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			firstRuns := make(chan *stoppedBoundaryCall, 1)
			first := true
			var h *driverHarness
			h = newDriverHarnessOpts(t, nil, nil, func(opts *DriverOptions) {
				opts.Run = func(ctx context.Context, in DriverRunInput) (DriverRunOutput, error) {
					if !first {
						return h.run(ctx, in)
					}
					first = false
					call := &stoppedBoundaryCall{
						ctx:     ctx,
						in:      in,
						release: make(chan struct{}),
						drain:   make(chan InboxDrain, 1),
					}
					firstRuns <- call
					<-call.release
					call.drain <- in.DrainInbox()
					return call.out, nil
				}
			})
			h.start()

			h.d.Submit("first", nil, SubmitMeta{SubmissionID: "o1"})
			call := <-firstRuns
			if got := call.in.Conversation[len(call.in.Conversation)-1].Content; got != "first" {
				t.Fatalf("first run message = %q, want first", got)
			}
			release := sync.OnceFunc(func() { close(call.release) })
			t.Cleanup(release)

			h.d.StopTurn()
			select {
			case <-call.ctx.Done():
			case <-time.After(driverTestTimeout):
				t.Fatal("stopped run context was not canceled")
			}

			tt.queue(t, h)
			call.out = DriverRunOutput{Conversation: call.in.Conversation, StopReason: StopReasonCancelled}
			release()

			var drain InboxDrain
			select {
			case drain = <-call.drain:
			case <-time.After(driverTestTimeout):
				t.Fatal("stopped run never reached its boundary drain")
			}
			if drain.Message != nil || len(drain.SubmissionIDs) != 0 || drain.Wake {
				t.Fatalf("stopped run boundary drain = %+v, want empty", drain)
			}

			next := h.nextRun()
			if got := lastContent(next); got != tt.want {
				t.Fatalf("next run last message = %q, want %q", got, tt.want)
			}
			// The gate clears when the stopped run finishes, so the following
			// run still consumes input at its boundary.
			h.d.Submit("separate", nil, SubmitMeta{SubmissionID: "p3"})
			if nextDrain := next.in.DrainInbox(); nextDrain.Message == nil || !strings.Contains(nextDrain.Message.Content, "separate") {
				t.Fatalf("following run boundary drain = %+v, want the separate prompt", nextDrain)
			}
			next.finish()
			h.waitQuiescent()
		})
	}
}
