package delegation

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/tool"
)

type lockedSink struct {
	mu     sync.Mutex
	events []evt.Event
}

func (s *lockedSink) Emit(e evt.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

func (s *lockedSink) delegationEvents() []evt.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []evt.Event
	for _, e := range s.events {
		if strings.HasPrefix(e.Type, "delegation") {
			out = append(out, e)
		}
	}
	return out
}

func TestBuildDelegateRegistryEmitsDelegationEventsOnChildEvents(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		childEvents func(perRun, runtime *lockedSink) evt.EventSink
		wantRuntime bool
	}{
		{name: "separate child sink", childEvents: func(_, runtime *lockedSink) evt.EventSink { return runtime }, wantRuntime: true},
		{name: "defaults to events", childEvents: func(_, _ *lockedSink) evt.EventSink { return nil }, wantRuntime: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newParallelHarness(delegationParentResponse("explore"), 1)
			close(h.done)
			perRun, runtime := &lockedSink{}, &lockedSink{}

			reg, err := BuildDelegateRegistry(DelegateDeps{
				BaseRegistry:       tool.NewRegistry(),
				SubAgentCfg:        config.SubAgentConfig{Enabled: true, MaxTurns: 1, MaxTokens: 1000, MaxFollowUps: 100, MaxParallel: 1},
				Provider:           h.provider,
				Config:             config.Config{},
				WorkDir:            h.workDir,
				Events:             perRun,
				ChildEvents:        tc.childEvents(perRun, runtime),
				StreamingPreferred: true,
			})
			if err != nil {
				t.Fatalf("BuildDelegateRegistry() error = %v", err)
			}
			executor := tool.NewExecutor(reg, config.Config{}, nil, h.workDir, "", tool.Unsandboxed{})
			if _, err := executor.Execute(context.Background(), SubAgentToolName, "call-0", delegationParentResponse("explore").Message.ToolCalls[0].Arguments); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			perRunEvents, runtimeEvents := perRun.delegationEvents(), runtime.delegationEvents()
			if tc.wantRuntime {
				// Accepted rides the same per-job sink as started/complete.
				if len(perRunEvents) != 0 {
					t.Fatalf("per-run delegation events = %+v, want none", perRunEvents)
				}
				if len(runtimeEvents) != 3 {
					t.Fatalf("child delegation events = %+v, want accepted, started, complete", runtimeEvents)
				}
				gotTypes := []string{runtimeEvents[0].Type, runtimeEvents[1].Type, runtimeEvents[2].Type}
				wantTypes := []string{evt.EventTypeDelegationAccepted, evt.EventTypeDelegationStarted, evt.EventTypeDelegationComplete}
				for i := range wantTypes {
					if gotTypes[i] != wantTypes[i] {
						t.Fatalf("child delegation event order = %v, want %v", gotTypes, wantTypes)
					}
				}
				accepted, ok := runtimeEvents[0].Payload.(evt.DelegationAcceptedEvent)
				if !ok || accepted.CallID != "call-0" || accepted.AgentID == "" {
					t.Fatalf("accepted event identity = %+v, want call-0 and non-empty agent ID", runtimeEvents[0])
				}
				started, ok := runtimeEvents[1].Payload.(evt.DelegationStartedEvent)
				if !ok || started.AgentID != accepted.AgentID || started.CallID != accepted.CallID {
					t.Fatalf("child started event = %+v, want accepted identity %+v", runtimeEvents[1], accepted)
				}
				return
			}
			if len(perRunEvents) == 0 {
				t.Error("no Delegation* events on the per-run sink when ChildEvents is nil")
			}
		})
	}
}
