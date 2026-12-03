package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

// historyCompactedProvider is a stateful provider with the compaction
// transition contract that records every request through fakeProvider.
type historyCompactedProvider struct {
	*fakeProvider
}

func (historyCompactedProvider) StatefulTranscript() bool         { return true }
func (historyCompactedProvider) SupportsStatefulCompaction() bool { return true }

// historyCompactedHarness drives one turnProgressor through compaction and
// normal calls without the runner loop, so the accepted-compaction signal can be
// observed request by request.
type historyCompactedHarness struct {
	t     *testing.T
	prov  historyCompactedProvider
	p     *turnProgressor
	state RunState
}

func newHistoryCompactedHarness(t *testing.T, reply func(provider.ChatRequest) (provider.ChatResponse, error), seed bool) *historyCompactedHarness {
	t.Helper()
	fake := &fakeProvider{chatFn: func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
		return reply(req)
	}}
	prov := historyCompactedProvider{fakeProvider: fake}
	msgs := compactionTestTurns()
	req := compactionTestBudget()
	req.Provider = prov
	req.HistoryCompacted = seed
	req.Events = output.SinkFunc(func(output.Event) {})
	req.Prompt = prompt.AssemblyOptions{Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "task"}}}
	state := RunState{Conversation: msgs, Lineage: newConversationLineage(msgs)}
	p := newTurnProgressor(req, req.Prompt, (&Runner{}).compactConversationForBudget)
	return &historyCompactedHarness{t: t, prov: prov, p: p, state: state}
}

func (h *historyCompactedHarness) compact() turnOutcome {
	h.t.Helper()
	outcome := h.p.handleCompaction(context.Background(), h.state, prompt.RequestTokenBudget{ContextSize: 100000, TotalTokens: 50000, Fits: true})
	h.state = outcome.State
	return outcome
}

func (h *historyCompactedHarness) normalCall() error {
	h.t.Helper()
	assembly, chatRequest, fit, err := h.p.prepareTurn(context.Background(), h.state)
	if err != nil {
		h.t.Fatalf("prepareTurn() error = %v", err)
	}
	outcome, _ := h.p.executeModelCall(context.Background(), h.state, assembly, chatRequest, fit)
	h.state = outcome.State
	return outcome.Error
}

// appendTurns adds turns after a compaction so a later compaction has a
// candidate to attempt.
func (h *historyCompactedHarness) appendTurns() {
	more := []Message{
		{Role: MessageRoleUser, Content: "later user"},
		{Role: MessageRoleAssistant, Content: "later answer"},
		{Role: MessageRoleUser, Content: "last user"},
		{Role: MessageRoleAssistant, Content: "last answer"},
	}
	h.state.Conversation = append(h.state.Conversation, more...)
	h.state.Lineage = h.state.Lineage.WithAppendedMessages(more)
}

// summaryFlags returns HistoryCompacted for every request, and separately for
// the summary requests.
func summaryFlags(prov historyCompactedProvider) (normal, summaries []bool) {
	for _, req := range prov.requests {
		if req.CompactionSummary {
			summaries = append(summaries, req.HistoryCompacted)
			continue
		}
		normal = append(normal, req.HistoryCompacted)
	}
	return normal, summaries
}

// TestTurnProgressorHistoryCompactedSignal pins the agent-owned compaction
// signal: an accepted compaction sets it, a failed or rejected one clears it, the
// first successful normal call clears it, and a summary request never carries
// it. A RunRequest seed starts it.
func TestTurnProgressorHistoryCompactedSignal(t *testing.T) {
	t.Parallel()
	accepted := func(provider.ChatRequest) (provider.ChatResponse, error) {
		return summaryResponse("handoff summary"), nil
	}
	rejected := func(provider.ChatRequest) (provider.ChatResponse, error) { return retryEmptyReply(), nil }
	answer := func(provider.ChatRequest) (provider.ChatResponse, error) {
		return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "answer"}, FinishReason: "stop"}, nil
	}
	tests := []struct {
		name string
		run  func(t *testing.T) historyCompactedProvider
		want []bool
	}{
		{
			name: "false before any compaction",
			run: func(t *testing.T) historyCompactedProvider {
				h := newHistoryCompactedHarness(t, answer, false)
				if err := h.normalCall(); err != nil {
					t.Fatalf("normal call error = %v", err)
				}
				return h.prov
			},
			want: []bool{false},
		},
		{
			name: "true after an accepted compaction",
			run: func(t *testing.T) historyCompactedProvider {
				h := newHistoryCompactedHarness(t, accepted, false)
				if outcome := h.compact(); outcome.Error != nil || !outcome.Retry {
					t.Fatalf("compact() = %+v, want an applied compaction", outcome)
				}
				if err := h.normalCall(); err != nil {
					t.Fatalf("normal call error = %v", err)
				}
				return h.prov
			},
			want: []bool{true},
		},
		{
			name: "a failed normal call keeps it until a success clears it",
			run: func(t *testing.T) historyCompactedProvider {
				failed := false
				response := func(req provider.ChatRequest) (provider.ChatResponse, error) {
					if req.CompactionSummary {
						return accepted(req)
					}
					if !failed {
						failed = true
						return provider.ChatResponse{}, &provider.UsageLimitError{Provider: "claude_subscription"}
					}
					return answer(req)
				}
				h := newHistoryCompactedHarness(t, response, false)
				if outcome := h.compact(); outcome.Error != nil {
					t.Fatalf("compact() error = %v", outcome.Error)
				}
				if err := h.normalCall(); err == nil {
					t.Fatal("first normal call succeeded, want the configured failure")
				}
				if err := h.normalCall(); err != nil {
					t.Fatalf("second normal call error = %v", err)
				}
				if err := h.normalCall(); err != nil {
					t.Fatalf("third normal call error = %v", err)
				}
				return h.prov
			},
			want: []bool{true, true, false},
		},
		{
			name: "false after a rejected summary",
			run: func(t *testing.T) historyCompactedProvider {
				h := newHistoryCompactedHarness(t, rejected, false)
				outcome := h.compact()
				var summaryErr *compactionSummaryError
				if !errors.As(outcome.Error, &summaryErr) {
					t.Fatalf("compact() error = %v, want a rejected summary", outcome.Error)
				}
				if err := h.normalCall(); err != nil {
					t.Fatalf("normal call error = %v", err)
				}
				return h.prov
			},
			want: []bool{false},
		},
		{
			name: "false after a failed compaction following an accepted one",
			run: func(t *testing.T) historyCompactedProvider {
				accept := true
				response := func(req provider.ChatRequest) (provider.ChatResponse, error) {
					if req.CompactionSummary && !accept {
						return rejected(req)
					}
					return accepted(req)
				}
				h := newHistoryCompactedHarness(t, response, false)
				if outcome := h.compact(); outcome.Error != nil || !outcome.Retry {
					t.Fatalf("first compact() = %+v, want an applied compaction", outcome)
				}
				accept = false
				h.appendTurns()
				if outcome := h.compact(); outcome.Error == nil {
					t.Fatal("second compact() succeeded, want the rejected summary error")
				}
				if err := h.normalCall(); err != nil {
					t.Fatalf("normal call error = %v", err)
				}
				return h.prov
			},
			want: []bool{false},
		},
		{
			name: "true from a RunRequest seed, then false after success",
			run: func(t *testing.T) historyCompactedProvider {
				h := newHistoryCompactedHarness(t, answer, true)
				for range 2 {
					if err := h.normalCall(); err != nil {
						t.Fatalf("normal call error = %v", err)
					}
				}
				return h.prov
			},
			want: []bool{true, false},
		},
		{
			name: "a streaming success clears it",
			run: func(t *testing.T) historyCompactedProvider {
				response := func(req provider.ChatRequest) (provider.ChatResponse, error) {
					if req.CompactionSummary {
						return accepted(req)
					}
					return provider.ChatResponse{}, errors.New("non-streaming call used, want the stream path")
				}
				h := newHistoryCompactedHarness(t, response, false)
				if outcome := h.compact(); outcome.Error != nil || !outcome.Retry {
					t.Fatalf("compact() = %+v, want an applied compaction", outcome)
				}
				h.p.request.StreamingPreferred = true
				h.prov.streamFn = func(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
					chunks := make(chan provider.ChatChunk, 2)
					chunks <- provider.ChatChunk{Delta: provider.Message{Content: "answer"}}
					chunks <- provider.ChatChunk{Done: true, FinishReason: "stop"}
					close(chunks)
					return chunks, nil
				}
				for range 2 {
					if err := h.normalCall(); err != nil {
						t.Fatalf("normal call error = %v", err)
					}
				}
				return h.prov
			},
			want: []bool{true, false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			prov := tt.run(t)
			normal, summaries := summaryFlags(prov)
			if len(normal) != len(tt.want) {
				t.Fatalf("normal requests = %d (%v), want %d", len(normal), normal, len(tt.want))
			}
			for i, want := range tt.want {
				if normal[i] != want {
					t.Errorf("normal request %d HistoryCompacted = %t, want %t", i, normal[i], want)
				}
			}
			for i, flagged := range summaries {
				if flagged {
					t.Errorf("summary request %d carried HistoryCompacted", i)
				}
			}
		})
	}
}
