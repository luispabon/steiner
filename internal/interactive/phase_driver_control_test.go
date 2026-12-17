package interactive

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/oneshot"
)

type recordingCanceller struct {
	mu    sync.Mutex
	calls []string
}

func (c *recordingCanceller) CancelAgent(id string, _ bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "agent:"+id)
	return nil
}

func (c *recordingCanceller) CancelAll() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "all")
	return nil
}

func TestPhaseControlRoutesToDriverAndSupervisor(t *testing.T) {
	h := &phaseHarness{bg: &phaseBackground{}}
	canceller := &recordingCanceller{}
	var ctl oneshot.PhaseControl
	registered := make(chan struct{})
	released := make(chan struct{})
	prompts := make(chan string, 4)
	var runs atomic.Int32
	host := h.host(func(ctx context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		prompts <- in.Conversation[len(in.Conversation)-1].Content
		n := runs.Add(1)
		if n == 1 {
			<-ctx.Done()
		}
		if n == 2 {
			h.bg.MarkDelivered([]string{"call-a1"})
		}
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.Canceller = canceller
	in := h.input()
	in.RegisterControl = func(pc oneshot.PhaseControl) func() {
		ctl = pc
		close(registered)
		return func() { close(released) }
	}

	done := make(chan error, 1)
	go func() {
		_, err := RunPhaseOnDriver(context.Background(), in, host)
		done <- err
	}()
	<-registered
	if got := <-prompts; got != "do the phase" {
		t.Fatalf("first prompt = %q", got)
	}
	if err := ctl.CancelAgent("a1", true); err != nil {
		t.Fatalf("CancelAgent: %v", err)
	}
	if err := ctl.CancelAll(); err != nil {
		t.Fatalf("CancelAll: %v", err)
	}
	if want := []string{"agent:a1", "all"}; !slices.Equal(canceller.calls, want) {
		t.Fatalf("canceller calls = %v, want %v", canceller.calls, want)
	}

	// A pending agent keeps the stopped driver held so the phase stays open for the next prompt.
	h.bg.addPending("a1")
	ctl.StopTurn()
	ctl.Submit("next", nil)
	select {
	case got := <-prompts:
		if !strings.HasSuffix(got, "next") {
			t.Fatalf("second prompt = %q, want the submitted text", got)
		}
	case <-time.After(phaseDriverTestTimeout):
		t.Fatal("submitted prompt never reached the phase driver")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("phase error = %v", err)
		}
	case <-time.After(phaseDriverTestTimeout):
		t.Fatal("phase did not finish")
	}
	select {
	case <-released:
	default:
		t.Fatal("control was not released when the phase ended")
	}
	if slices.Index(h.snapshotOrder(), "save") < 0 {
		t.Fatalf("order = %v, want a final save before release", h.snapshotOrder())
	}
}

func TestPhaseControlWithoutSupervisorRefusesCancellation(t *testing.T) {
	ctl := phaseControl{}
	if err := ctl.CancelAll(); err == nil {
		t.Fatal("CancelAll error = nil")
	}
	if err := ctl.CancelAgent("a", false); err == nil {
		t.Fatal("CancelAgent error = nil")
	}
}
