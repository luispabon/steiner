package agent

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/output"
)

// A steer parked by StopTurn stays queued across a later quiet completion
// settle: the quiet drain settles prompts and completions only. Submit or
// NotifySteer still releases it into the next run.
func TestConversationDriverParkedSteerSurvivesQuietSettle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		release func(h *driverHarness)
		want    string
	}{
		{
			name: "notify steer",
			release: func(h *driverHarness) {
				h.d.NotifySteer()
			},
			want: "parked steer",
		},
		{
			name: "submit",
			release: func(h *driverHarness) {
				h.d.Submit("later prompt", nil, SubmitMeta{})
			},
			want: "later prompt\n\nparked steer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newDriverHarness(t, nil, nil)
			h.start()

			h.d.Submit("go", nil, SubmitMeta{})
			call := h.nextRun()

			h.steers.Add(SteerMessage{ID: "s1", Text: "parked steer"})
			h.d.NotifySteer()
			h.d.StopTurn()
			call.finish()
			h.waitSettled(DriverIdle, false)

			h.d.DeliverCompletions([]SubAgentCompletion{quietCompletionFor(1, "a")})
			h.waitFor("quiet completion settled", func() bool {
				return len(h.bg.deliveredIDs()) == 1 && h.d.saving == 0
			})
			h.waitSettled(DriverIdle, false)
			h.noRun()

			if got := h.steers.Len(); got != 1 {
				t.Fatalf("steer queue len after quiet settle = %d, want the parked steer kept", got)
			}
			for _, e := range h.drainEvents() {
				if e.Type == output.EventTypeSteerReceived {
					t.Fatalf("unexpected SteerReceived event on quiet settle: %+v", e.Payload)
				}
			}
			for _, m := range h.d.Snapshot().Conversation {
				if strings.Contains(m.Content, "parked steer") {
					t.Fatalf("parked steer appears in conversation without a run: %+v", m)
				}
			}

			tt.release(h)
			next := h.nextRun()
			if got := lastContent(next); got != tt.want {
				t.Fatalf("released run last message = %q, want %q", got, tt.want)
			}
			next.finish()
			h.waitQuiescent()
			if got := h.steers.Len(); got != 0 {
				t.Fatalf("steer queue len after the released run = %d, want 0", got)
			}
		})
	}
}

// A steer parked by StopTurn stays queued across a wake run started by a
// non-quiet completion: neither the wake drain nor the run boundary drain
// takes it, and only Submit or NotifySteer releases it.
func TestConversationDriverParkedSteerSurvivesWakeRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		release func(h *driverHarness)
		want    string
	}{
		{
			name: "notify steer",
			release: func(h *driverHarness) {
				h.d.NotifySteer()
			},
			want: "parked steer",
		},
		{
			name: "submit",
			release: func(h *driverHarness) {
				h.d.Submit("later prompt", nil, SubmitMeta{})
			},
			want: "later prompt\n\nparked steer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newDriverHarness(t, nil, nil)
			h.start()

			h.d.Submit("go", nil, SubmitMeta{})
			call := h.nextRun()

			h.steers.Add(SteerMessage{ID: "s1", Text: "parked steer"})
			h.d.NotifySteer()
			h.d.StopTurn()
			call.finish()
			h.waitSettled(DriverIdle, false)

			h.d.DeliverCompletions([]SubAgentCompletion{completionFor(1, "a")})
			wake := h.nextRun()
			for _, m := range wake.in.Conversation {
				if strings.Contains(m.Content, "parked steer") {
					t.Fatalf("parked steer reached the wake run: %+v", m)
				}
			}
			if got := lastContent(wake); !strings.Contains(got, `agent_id="a"`) {
				t.Fatalf("wake run last message = %q, want the completion envelope", got)
			}
			for _, e := range h.drainEvents() {
				if e.Type == output.EventTypeSteerReceived {
					t.Fatalf("unexpected SteerReceived event on the wake run: %+v", e.Payload)
				}
			}
			if got := h.steers.Len(); got != 1 {
				t.Fatalf("steer queue len while the wake run generates = %d, want the parked steer kept", got)
			}
			if got := wake.in.DrainInbox(); got.Message != nil || got.UserText != "" {
				t.Fatalf("boundary drain = %+v, want the parked steer left queued", got)
			}
			wake.finish()
			h.waitSettled(DriverIdle, false)
			h.noRun()

			tt.release(h)
			next := h.nextRun()
			if got := lastContent(next); got != tt.want {
				t.Fatalf("released run last message = %q, want %q", got, tt.want)
			}
			next.finish()
			h.waitQuiescent()
			if got := h.steers.Len(); got != 0 {
				t.Fatalf("steer queue len after the released run = %d, want 0", got)
			}
		})
	}
}
