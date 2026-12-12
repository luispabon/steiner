package interactive

import (
	"context"
	"errors"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// manualCompactionRunner reports a configured manual compaction result and runs
// a normal turn that returns its input conversation unchanged.
type manualCompactionRunner struct {
	applied bool
	err     error
}

func (manualCompactionRunner) Run(_ context.Context, in RunInput) (RunResult, error) {
	return RunResult{Conversation: in.Conversation, Lineage: in.Lineage, StopReason: agent.StopReasonComplete}, nil
}

func (r manualCompactionRunner) CompactWithLineage(_ context.Context, conversation []agent.Message, _ agent.ConversationLineage, _ agent.LastMainRequest, _ []provider.ToolSpec, _ string) ([]agent.Message, bool, bool, error) {
	return conversation, false, r.applied, r.err
}

// TestManualCompactionSeedsNextRunHistoryCompacted proves an applied manual
// compaction signals the next run once, and that a failed or not-applied
// compaction clears the seed an earlier applied one left.
func TestManualCompactionSeedsNextRunHistoryCompacted(t *testing.T) {
	conv := twoTurnConversation()
	lineage := agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv}},
		NextGenerationID: 2,
	}
	tests := []struct {
		name  string
		steps []manualCompactionRunner
		runs  int
		want  []bool
	}{
		{
			name:  "applied compaction seeds one run",
			steps: []manualCompactionRunner{{applied: true}},
			runs:  2,
			want:  []bool{true, false},
		},
		{
			name:  "failed compaction clears the seed",
			steps: []manualCompactionRunner{{applied: true}, {err: errors.New("manual compaction failed")}},
			runs:  1,
			want:  []bool{false},
		},
		{
			name:  "not-applied compaction clears the seed",
			steps: []manualCompactionRunner{{applied: true}, {applied: false}},
			runs:  1,
			want:  []bool{false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := testNewSession(t, Dependencies{BaseEvents: output.SinkFunc(func(output.Event) {})})
			drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
			var got []bool
			capture := &inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
				got = append(got, in.HistoryCompacted)
				return RunResult{Conversation: in.Conversation, Lineage: in.Lineage}, nil
			}}
			runTurn := func() {
				t.Helper()
				s.SetRunner(capture)
				if _, err := s.driverRun(context.Background(), agent.DriverRunInput{Conversation: conv, Lineage: lineage}, "", nil); err != nil {
					t.Fatalf("driverRun() error = %v", err)
				}
			}
			for _, step := range tt.steps {
				s.SetRunner(step)
				if _, _, err := s.manualCompaction(drv, "")(context.Background(), conv); err != nil {
					t.Fatalf("manualCompaction() error = %v", err)
				}
			}
			for range tt.runs {
				runTurn()
			}
			if len(got) != len(tt.want) {
				t.Fatalf("RunInput.HistoryCompacted = %v, want %v", got, tt.want)
			}
			for i, want := range tt.want {
				if got[i] != want {
					t.Errorf("RunInput.HistoryCompacted[%d] = %t, want %t", i, got[i], want)
				}
			}
		})
	}
}
