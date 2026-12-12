package advisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/usagestats"
)

type toolSink struct {
	events []output.Event
}

func (s *toolSink) Emit(event output.Event) {
	s.events = append(s.events, event)
}

// countingProvider serves concurrent advisor calls and counts them, so tests
// can assert how many uses were admitted without racing on provider state.
type countingProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *countingProvider) ChatCompletion(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}}, nil
}

func (p *countingProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, errors.New("unexpected streaming call")
}

func (p *countingProvider) SupportsUsageStats() bool { return false }

func (p *countingProvider) callsServed() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestToolDefMinimalSchema(t *testing.T) {
	t.Parallel()

	def := ToolDef(nil)
	if got, want := def.Name, ToolName; got != want {
		t.Fatalf("Name = %q, want %q", got, want)
	}
	if def.Handler != nil {
		t.Fatal("Handler unexpectedly set")
	}
	if got := def.ParameterSchema["type"]; got != "object" {
		t.Fatalf("schema type = %v, want object", got)
	}
	if got := def.ParameterSchema["properties"]; got == nil {
		t.Fatal("schema properties = nil, want empty map")
	}
	if got := def.ParameterSchema["additionalProperties"]; got != false {
		t.Fatalf("schema additionalProperties = %v, want false", got)
	}
}

func TestNewHandlerUsesLiveConversationSnapshotAndEmitsEvents(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "Ask for the failing test name before editing."},
		},
	}
	sink := &toolSink{}
	handler := NewHandler(HandlerDeps{
		Provider: prov,
		Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:   sink,
		Config:   Config{MaxUsesPerRun: 2, MaxTokens: intPtr(128)},
	})

	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})
	got, err := handler(ctx, map[string]any{"ignored": true})
	if err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	if got != "Ask for the failing test name before editing." {
		t.Fatalf("handler() = %#v, want advisor note", got)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
	if len(sink.events) != 2 {
		t.Fatalf("events = %d, want 2", len(sink.events))
	}

	started, ok := sink.events[0].Payload.(output.AdvisorStartedEvent)
	if !ok {
		t.Fatalf("event[0] payload = %T, want AdvisorStartedEvent", sink.events[0].Payload)
	}
	if started.UseNumber != 1 || started.MaxUses != 2 {
		t.Fatalf("started payload = %#v, want use 1/2", started)
	}

	completed, ok := sink.events[1].Payload.(output.AdvisorCompleteEvent)
	if !ok {
		t.Fatalf("event[1] payload = %T, want AdvisorCompleteEvent", sink.events[1].Payload)
	}
	if completed.UseNumber != 1 || completed.MaxUses != 2 {
		t.Fatalf("completed payload = %#v, want use 1/2", completed)
	}
	if completed.Note != "Ask for the failing test name before editing." {
		t.Fatalf("completed note = %q, want advisor note", completed.Note)
	}
}

func TestNewHandlerStopsAtBudgetWithoutCallingProvider(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "first"},
		},
	}
	sink := &toolSink{}
	handler := NewHandler(HandlerDeps{
		Provider: prov,
		Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:   sink,
		Config:   Config{MaxUsesPerRun: 1},
	})

	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	if _, err := handler(ctx, nil); err != nil {
		t.Fatalf("first handler() error = %v", err)
	}
	got, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("second handler() error = %v", err)
	}

	want := BudgetExhaustedMessage(1, 1)
	if got != want {
		t.Fatalf("second handler() = %#v, want %q", got, want)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
	if len(sink.events) != 3 {
		t.Fatalf("events = %d, want 3", len(sink.events))
	}
	budget, ok := sink.events[2].Payload.(output.AdvisorBudgetExhaustedEvent)
	if !ok {
		t.Fatalf("event[2] payload = %T, want AdvisorBudgetExhaustedEvent", sink.events[2].Payload)
	}
	if budget.Message != want {
		t.Fatalf("budget message = %q, want %q", budget.Message, want)
	}
}

func TestNewHandlerSharesBudgetAcrossHandlersViaSharedState(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "first"},
		},
	}
	shared := NewSharedState()
	deps := HandlerDeps{
		Provider:    prov,
		Model:       provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:      Config{MaxUsesPerRun: 1},
		SharedState: shared,
	}
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	// Two independently-built handlers, as if BuildDelegateRegistry ran once
	// per turn, sharing the same SharedState the way a persistent process
	// singleton would.
	firstTurnHandler := NewHandler(deps)
	if _, err := firstTurnHandler(ctx, nil); err != nil {
		t.Fatalf("first turn handler() error = %v", err)
	}

	secondTurnHandler := NewHandler(deps)
	got, err := secondTurnHandler(ctx, nil)
	if err != nil {
		t.Fatalf("second turn handler() error = %v", err)
	}

	want := BudgetExhaustedMessage(1, 1)
	if got != want {
		t.Fatalf("second turn handler() = %#v, want %q (budget should persist across handlers sharing SharedState)", got, want)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
}

func TestSharedStateResetUsesRestoresAllowance(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "first"},
		},
	}
	sink := &toolSink{}
	shared := NewSharedState()
	deps := HandlerDeps{
		Provider:    prov,
		Model:       provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:      sink,
		Config:      Config{MaxUsesPerRun: 1},
		SharedState: shared,
	}
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	if _, err := NewHandler(deps)(ctx, nil); err != nil {
		t.Fatalf("first handler() error = %v", err)
	}
	got, err := NewHandler(deps)(ctx, nil)
	if err != nil {
		t.Fatalf("second handler() error = %v", err)
	}
	if want := BudgetExhaustedMessage(1, 1); got != want {
		t.Fatalf("pre-reset handler() = %#v, want %q", got, want)
	}

	shared.ResetUses()

	// A handler built after the reset, as the next session boundary would, gets
	// the full allowance again and numbers its use from one.
	if _, err := NewHandler(deps)(ctx, nil); err != nil {
		t.Fatalf("post-reset handler() error = %v", err)
	}
	if len(prov.requests) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(prov.requests))
	}
	if len(sink.events) != 5 {
		t.Fatalf("events = %d, want 5", len(sink.events))
	}
	started, ok := sink.events[3].Payload.(output.AdvisorStartedEvent)
	if !ok {
		t.Fatalf("event[3] payload = %T, want AdvisorStartedEvent", sink.events[3].Payload)
	}
	if started.UseNumber != 1 || started.MaxUses != 1 {
		t.Fatalf("post-reset started payload = %#v, want use 1/1", started)
	}
}

func TestSharedStateResetUsesPreservesCacheAndReductionState(t *testing.T) {
	t.Parallel()

	writer, err := diagnostics.New(diagnostics.Options{Dir: t.TempDir(), Streams: diagnostics.Streams{Cache: true}})
	if err != nil {
		t.Fatalf("diagnostics.New() error = %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "first"},
		},
	}
	shared := NewSharedState()
	handler := NewHandler(HandlerDeps{
		Provider:    prov,
		Model:       provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:      Config{MaxUsesPerRun: 2},
		SharedState: shared,
		Diagnostics: writer,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})
	for i := 0; i < 2; i++ {
		if _, err := handler(ctx, nil); err != nil {
			t.Fatalf("handler() call %d error = %v", i, err)
		}
	}

	shared.cacheMu.Lock()
	cachedPrefix := append([]string(nil), shared.previousPrefix...)
	shared.cacheMu.Unlock()
	if len(cachedPrefix) == 0 {
		t.Fatal("cache prefix was not recorded, want a committed advisor cache prefix")
	}
	if !shared.storeReductionLedger("conversation", 0, reductionLedgerState{entries: []reductionLedgerEntry{{sourceHash: "hash"}}}) {
		t.Fatal("storeReductionLedger() = false, want the first store to commit")
	}

	shared.ResetUses()

	shared.mu.Lock()
	uses := shared.uses
	shared.mu.Unlock()
	if uses != 0 {
		t.Fatalf("uses after ResetUses = %d, want 0", uses)
	}

	shared.cacheMu.Lock()
	afterPrefix := append([]string(nil), shared.previousPrefix...)
	shared.cacheMu.Unlock()
	if !slices.Equal(cachedPrefix, afterPrefix) {
		t.Fatalf("cache prefix after ResetUses = %v, want %v preserved", afterPrefix, cachedPrefix)
	}

	ledger := shared.reductionLedger("conversation")
	if ledger.epoch != 1 || len(ledger.entries) != 1 || ledger.entries[0].sourceHash != "hash" {
		t.Fatalf("reduction ledger after ResetUses = %#v, want the committed epoch-1 entry preserved", ledger)
	}
}

func TestSharedStateResetUsesConcurrentAdmissions(t *testing.T) {
	t.Parallel()

	const callers, resetters, rounds = 8, 4, 20
	prov := &countingProvider{}
	shared := NewSharedState()
	// The cap covers every reservation, so no call is refused wherever a reset
	// lands; a missing provider call would mean a reset lost an admission.
	handler := NewHandler(HandlerDeps{
		Provider:    prov,
		Model:       provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:      Config{MaxUsesPerRun: callers * rounds},
		SharedState: shared,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				if _, err := handler(ctx, nil); err != nil {
					t.Errorf("handler() error = %v", err)
				}
			}
		}()
	}
	for i := 0; i < resetters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				shared.ResetUses()
			}
		}()
	}
	wg.Wait()

	if got, want := prov.callsServed(), callers*rounds; got != want {
		t.Fatalf("provider calls = %d, want %d", got, want)
	}
	shared.ResetUses()
	shared.mu.Lock()
	uses := shared.uses
	shared.mu.Unlock()
	if uses != 0 {
		t.Fatalf("uses after final ResetUses = %d, want 0", uses)
	}
}

func TestNewHandlerRequiresConversationSnapshot(t *testing.T) {
	t.Parallel()

	handler := NewHandler(HandlerDeps{
		Provider: &fakeProvider{},
		Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:   Config{MaxUsesPerRun: 1},
	})

	_, err := handler(context.Background(), nil)
	if err == nil {
		t.Fatal("handler() error = nil, want error")
	}
	if got := err.Error(); got != "advisor: live conversation snapshot missing from context" {
		t.Fatalf("handler() error = %q, want missing snapshot error", got)
	}
}

// TestNewHandlerRefusesWhileInvestigationsPending verifies the pending guard is
// a normal result: it names the pending sub-agents, emits one warning event,
// spends no budget, calls no provider, and still serves a later call once
// nothing is pending.
func TestNewHandlerRefusesWhileInvestigationsPending(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "Proceed with option B."},
		},
	}
	sink := &toolSink{}
	shared := NewSharedState()
	pending := []string{"explore abc123", "review def456"}
	handler := NewHandler(HandlerDeps{
		Provider:              prov,
		Model:                 provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:                sink,
		Config:                Config{MaxUsesPerRun: 1},
		SharedState:           shared,
		PendingInvestigations: func() []string { return pending },
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	got, err := handler(ctx, map[string]any{"question": "which option?"})
	if err != nil {
		t.Fatalf("refused handler() error = %v, want nil", err)
	}
	want := PendingInvestigationsMessage([]string{"explore abc123", "review def456"})
	if got != want {
		t.Fatalf("refused handler() = %#v, want %q", got, want)
	}
	if !strings.HasPrefix(want, PendingInvestigationsMessagePrefix) {
		t.Fatalf("refusal message %q missing prefix %q", want, PendingInvestigationsMessagePrefix)
	}
	if strings.HasPrefix(want, BudgetExhaustedMessagePrefix) {
		t.Fatalf("refusal message %q collides with budget denial prefix", want)
	}
	if len(prov.requests) != 0 {
		t.Fatalf("provider calls = %d, want 0", len(prov.requests))
	}
	if len(sink.events) != 1 {
		t.Fatalf("events = %d, want 1 pending-investigations event", len(sink.events))
	}
	pendingEvent, ok := sink.events[0].Payload.(output.AdvisorPendingInvestigationsEvent)
	if !ok {
		t.Fatalf("event payload = %T, want AdvisorPendingInvestigationsEvent", sink.events[0].Payload)
	}
	if got, want := strings.Join(pendingEvent.Pending, ", "), "explore abc123, review def456"; got != want {
		t.Fatalf("event pending labels = %q, want %q", got, want)
	}
	shared.mu.Lock()
	used := shared.uses
	shared.mu.Unlock()
	if used != 0 {
		t.Fatalf("advisor uses after refusal = %d, want 0", used)
	}

	// With nothing pending the same handler serves a normal call and still has
	// its full budget.
	pending = nil
	note, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("second handler() error = %v", err)
	}
	if note != "Proceed with option B." {
		t.Fatalf("second handler() = %#v, want advisor note", note)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
}

func TestNewHandlerEmitsCompleteEventOnProviderError(t *testing.T) {
	t.Parallel()

	sink := &toolSink{}
	handler := NewHandler(HandlerDeps{
		Provider: &fakeProvider{err: errors.New("backend failed")},
		Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:   sink,
		Config:   Config{MaxUsesPerRun: 1},
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	_, err := handler(ctx, nil)
	if err == nil {
		t.Fatal("handler() error = nil, want wrapped error")
	}
	if len(sink.events) != 2 {
		t.Fatalf("events = %d, want 2", len(sink.events))
	}
	completed, ok := sink.events[1].Payload.(output.AdvisorCompleteEvent)
	if !ok {
		t.Fatalf("event[1] payload = %T, want AdvisorCompleteEvent", sink.events[1].Payload)
	}
	if completed.Error == "" {
		t.Fatal("completed error = empty, want provider error")
	}
	if completed.InputTokens != 0 {
		t.Fatalf("completed.InputTokens = %d, want 0 on error path", completed.InputTokens)
	}
}

func TestNewHandlerPopulatesInputTokensFromUsage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		promptTokens int
		cacheRead    int
		cacheCreate  int
		wantInput    int
		wantRate     float64
		wantRateOK   bool
	}{
		{
			name:         "no cache activity",
			promptTokens: 1000,
			wantInput:    1000,
			wantRate:     0,
			wantRateOK:   false,
		},
		{
			name:         "partial cache hit",
			promptTokens: 1000,
			cacheRead:    900,
			cacheCreate:  50,
			wantInput:    50,
			wantRate:     0.9,
			wantRateOK:   true,
		},
		{
			name:         "full cache hit",
			promptTokens: 1000,
			cacheRead:    1000,
			wantInput:    0,
			wantRate:     1,
			wantRateOK:   true,
		},
		{
			name:         "malformed provider data clamps to zero",
			promptTokens: 100,
			cacheRead:    900,
			wantInput:    0,
			wantRate:     1,
			wantRateOK:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			prov := &fakeProvider{
				response: provider.ChatResponse{
					Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "Looks good."},
					Usage: &provider.UsageStats{
						PromptTokens:             tt.promptTokens,
						CacheReadInputTokens:     tt.cacheRead,
						CacheCreationInputTokens: tt.cacheCreate,
					},
				},
			}
			sink := &toolSink{}
			handler := NewHandler(HandlerDeps{
				Provider: prov,
				Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
				Events:   sink,
				Config:   Config{MaxUsesPerRun: 1},
			})
			ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
				{Role: provider.MessageRoleUser, Content: "review this"},
			})

			if _, err := handler(ctx, nil); err != nil {
				t.Fatalf("handler() error = %v", err)
			}

			completed, ok := sink.events[1].Payload.(output.AdvisorCompleteEvent)
			if !ok {
				t.Fatalf("event[1] payload = %T, want AdvisorCompleteEvent", sink.events[1].Payload)
			}
			if completed.InputTokens != tt.wantInput {
				t.Fatalf("completed.InputTokens = %d, want %d", completed.InputTokens, tt.wantInput)
			}
			if completed.CacheReadTokens != tt.cacheRead {
				t.Fatalf("completed.CacheReadTokens = %d, want %d", completed.CacheReadTokens, tt.cacheRead)
			}
			if completed.CacheCreateTokens != tt.cacheCreate {
				t.Fatalf("completed.CacheCreateTokens = %d, want %d", completed.CacheCreateTokens, tt.cacheCreate)
			}

			gotRate, gotOK := usagestats.ReportedHitRate(completed.CacheReadTokens, completed.CacheReportedInputTokens)
			if gotOK != tt.wantRateOK {
				t.Fatalf("ReportedHitRate() ok = %v, want %v", gotOK, tt.wantRateOK)
			}
			if gotOK && gotRate != tt.wantRate {
				t.Fatalf("ReportedHitRate() = %v, want %v", gotRate, tt.wantRate)
			}
		})
	}
}

func TestNewHandlerAppendsMarkerOnMaxTokensTruncation(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "partial advice"},
			FinishReason: "length",
		},
	}
	sink := &toolSink{}
	handler := NewHandler(HandlerDeps{
		Provider: prov,
		Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:   sink,
		Config:   Config{MaxUsesPerRun: 1, MaxTokens: intPtr(10)},
	})

	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "review this"},
	})
	got, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	gotStr, ok := got.(string)
	if !ok {
		t.Fatalf("handler() = %T, want string", got)
	}
	if !strings.Contains(gotStr, "partial advice") {
		t.Fatalf("result missing original note: %q", gotStr)
	}
	if !strings.Contains(gotStr, "[advisor response truncated") {
		t.Fatalf("result missing truncation marker: %q", gotStr)
	}

	completed, ok := sink.events[1].Payload.(output.AdvisorCompleteEvent)
	if !ok {
		t.Fatalf("event[1] payload = %T, want AdvisorCompleteEvent", sink.events[1].Payload)
	}
	if !completed.Truncated {
		t.Fatal("completed.Truncated = false, want true")
	}
}

func TestToolDefSchemaExposesQuestionAndFiles(t *testing.T) {
	t.Parallel()

	def := ToolDef(nil)
	props, ok := def.ParameterSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties = %T, want map[string]any", def.ParameterSchema["properties"])
	}
	if _, ok := props["question"]; !ok {
		t.Fatal("schema missing question property")
	}
	if _, ok := props["files"]; !ok {
		t.Fatal("schema missing files property")
	}
	required, hasRequired := def.ParameterSchema["required"]
	if hasRequired {
		t.Fatalf("required = %#v, want no required fields", required)
	}
}

func newAdvisorTestPolicy(t *testing.T) (string, *tool.PathPolicy) {
	t.Helper()
	workDir := t.TempDir()
	policy := tool.NewPathPolicy(workDir, config.PathsConfig{})
	return workDir, &policy
}

func TestHandlerRejectsTooManyFilesWithoutConsumingUse(t *testing.T) {
	t.Parallel()

	workDir, policy := newAdvisorTestPolicy(t)
	prov := &fakeProvider{
		response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}},
	}
	handler := NewHandler(HandlerDeps{
		Provider:   prov,
		Model:      provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:     Config{MaxUsesPerRun: 2},
		WorkDir:    workDir,
		PathPolicy: policy,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	paths := make([]any, maxAdvisorFiles+1)
	for i := range paths {
		paths[i] = "f.md"
	}

	_, err := handler(ctx, map[string]any{"files": paths})
	if err == nil {
		t.Fatal("handler() error = nil, want too-many-files error")
	}

	got, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("follow-up handler() error = %v", err)
	}
	if got != "note" {
		t.Fatalf("handler() = %#v, want first successful call to still be use 1", got)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1 (rejected call must not reach the provider)", len(prov.requests))
	}
}

func TestHandlerRejectsMissingFileWithoutConsumingUse(t *testing.T) {
	t.Parallel()

	workDir, policy := newAdvisorTestPolicy(t)
	prov := &fakeProvider{
		response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}},
	}
	handler := NewHandler(HandlerDeps{
		Provider:   prov,
		Model:      provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:     Config{MaxUsesPerRun: 1},
		WorkDir:    workDir,
		PathPolicy: policy,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	_, err := handler(ctx, map[string]any{"files": []any{"missing.md"}})
	if err == nil {
		t.Fatal("handler() error = nil, want missing-file error")
	}

	// A malformed call must not have consumed the sole allotted use.
	got, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("follow-up handler() error = %v", err)
	}
	if got != "note" {
		t.Fatalf("handler() = %#v, want the use budget still available", got)
	}
}

func TestHandlerRejectsBlockedPathWithoutConsumingUse(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	blockedDir := filepath.Join(workDir, "secret")
	if err := os.Mkdir(blockedDir, 0o755); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(blockedDir, "value.txt"), []byte("shh"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	policy := tool.NewPathPolicy(workDir, config.PathsConfig{BlockedPaths: []string{"secret"}})

	prov := &fakeProvider{
		response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}},
	}
	handler := NewHandler(HandlerDeps{
		Provider:   prov,
		Model:      provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:     Config{MaxUsesPerRun: 1},
		WorkDir:    workDir,
		PathPolicy: &policy,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	_, err := handler(ctx, map[string]any{"files": []any{"secret/value.txt"}})
	if err == nil {
		t.Fatal("handler() error = nil, want blocked-path error")
	}

	got, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("follow-up handler() error = %v", err)
	}
	if got != "note" {
		t.Fatalf("handler() = %#v, want the use budget still available", got)
	}
}

func TestHandlerValidCallWithFilesIncrementsUseAndReachesProvider(t *testing.T) {
	t.Parallel()

	workDir, policy := newAdvisorTestPolicy(t)
	if err := os.WriteFile(filepath.Join(workDir, "plan.yaml"), []byte("steps: []\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	prov := &fakeProvider{
		response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}},
	}
	sink := &toolSink{}
	handler := NewHandler(HandlerDeps{
		Provider:   prov,
		Model:      provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:     sink,
		Config:     Config{MaxUsesPerRun: 1},
		WorkDir:    workDir,
		PathPolicy: policy,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
	})

	got, err := handler(ctx, map[string]any{"files": []any{"plan.yaml"}, "question": "is this sound?"})
	if err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	if got != "note" {
		t.Fatalf("handler() = %#v, want advisor note", got)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
	last := prov.requests[0].Messages[len(prov.requests[0].Messages)-1]
	if !strings.Contains(last.Content, "steps: []") {
		t.Fatalf("provider request missing file content: %q", last.Content)
	}
	if !strings.Contains(last.Content, "is this sound?") {
		t.Fatalf("provider request missing question: %q", last.Content)
	}

	// The budget is now exhausted; a second call must not reach the provider.
	second, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("second handler() error = %v", err)
	}
	if second == "note" {
		t.Fatal("second handler() reached the provider, want budget-exhausted message")
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls after exhaustion = %d, want 1", len(prov.requests))
	}
}

func TestHandlerDedupesFileAlreadyFullyReadInSnapshot(t *testing.T) {
	t.Parallel()

	workDir, policy := newAdvisorTestPolicy(t)
	content := "steps: []\n"
	if err := os.WriteFile(filepath.Join(workDir, "plan.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	hash := builtin.FileContentHash([]byte(content))
	readResult, err := json.Marshal(builtin.ReadResult{
		Path: "plan.yaml", StartLine: 1, EndLine: 1, TotalLines: 1, FileHash: hash, Output: content,
	})
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	prov := &fakeProvider{
		response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}},
	}
	handler := NewHandler(HandlerDeps{
		Provider:   prov,
		Model:      provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:     Config{MaxUsesPerRun: 1},
		WorkDir:    workDir,
		PathPolicy: policy,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
		{Role: provider.MessageRoleTool, Name: "read", ToolCallID: "id-1", Content: string(readResult)},
	})

	got, err := handler(ctx, map[string]any{"files": []any{"plan.yaml"}})
	if err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	if got != "note" {
		t.Fatalf("handler() = %#v, want advisor note", got)
	}
	last := prov.requests[0].Messages[len(prov.requests[0].Messages)-1]
	if strings.Contains(last.Content, content) {
		t.Fatalf("provider request still contains deduped file content: %q", last.Content)
	}
	if !strings.Contains(last.Content, "already fully present above") {
		t.Fatalf("provider request missing dedup marker: %q", last.Content)
	}
}

// TestHandlerDedupesAgainstARealReadToolResult exercises the real read
// builtin (not a hand-built ReadResult) to prove its Path field is directly
// comparable to loadAdvisorFiles' DisplayPath for the same file and same
// PathPolicy, so dedup fires against genuine conversation history.
func TestHandlerDedupesAgainstARealReadToolResult(t *testing.T) {
	t.Parallel()

	workDir, policy := newAdvisorTestPolicy(t)
	content := "steps: []\n"
	if err := os.WriteFile(filepath.Join(workDir, "plan.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	readDef := builtin.NewReadTool(builtin.Env{WorkDir: workDir, PathPolicy: policy})
	readOut, err := readDef.Handler(context.Background(), map[string]any{"path": "plan.yaml"})
	if err != nil {
		t.Fatalf("read handler() error = %v", err)
	}
	readJSON, err := json.Marshal(readOut)
	if err != nil {
		t.Fatalf("json.Marshal(readOut) error = %v", err)
	}

	prov := &fakeProvider{
		response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "note"}},
	}
	handler := NewHandler(HandlerDeps{
		Provider:   prov,
		Model:      provider.ResolvedModel{BackendModelID: "advisor-model"},
		Config:     Config{MaxUsesPerRun: 1},
		WorkDir:    workDir,
		PathPolicy: policy,
	})
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "fix it"},
		{Role: provider.MessageRoleTool, Name: "read", ToolCallID: "id-1", Content: string(readJSON)},
	})

	got, err := handler(ctx, map[string]any{"files": []any{"plan.yaml"}})
	if err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	if got != "note" {
		t.Fatalf("handler() = %#v, want advisor note", got)
	}
	last := prov.requests[0].Messages[len(prov.requests[0].Messages)-1]
	if strings.Contains(last.Content, content) {
		t.Fatalf("provider request still contains deduped file content: %q", last.Content)
	}
	if !strings.Contains(last.Content, "already fully present above") {
		t.Fatalf("provider request missing dedup marker (Path/DisplayPath mismatch would surface here): %q", last.Content)
	}
}

func TestNewHandlerReturnsExplicitMessageOnEmptyContent(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{
		response: provider.ChatResponse{
			Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "  "},
			FinishReason: "stop",
		},
	}
	sink := &toolSink{}
	handler := NewHandler(HandlerDeps{
		Provider: prov,
		Model:    provider.ResolvedModel{BackendModelID: "advisor-model"},
		Events:   sink,
		Config:   Config{MaxUsesPerRun: 1},
	})

	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "review this"},
	})
	got, err := handler(ctx, nil)
	if err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	gotStr, ok := got.(string)
	if !ok {
		t.Fatalf("handler() = %T, want string", got)
	}
	if gotStr != "advisor returned no content" {
		t.Fatalf("handler() = %q, want explicit empty-content message", gotStr)
	}

	completed, ok := sink.events[1].Payload.(output.AdvisorCompleteEvent)
	if !ok {
		t.Fatalf("event[1] payload = %T, want AdvisorCompleteEvent", sink.events[1].Payload)
	}
	if completed.Note != "advisor returned no content" {
		t.Fatalf("completed.Note = %q, want explicit empty-content message", completed.Note)
	}
}

// TestEmitAdvisorWarningsReportsProviderDiagnostics proves a non-streaming
// advisor call surfaces the provider warnings it folded instead of dropping them.
func TestEmitAdvisorWarningsReportsProviderDiagnostics(t *testing.T) {
	sink := &toolSink{}
	emitAdvisorWarnings(sink, provider.ChatResponse{Warnings: []string{"provider replaced its process"}})
	if len(sink.events) != 1 {
		t.Fatalf("event count = %d, want one provider diagnostic", len(sink.events))
	}
	payload, ok := sink.events[0].Payload.(output.ProviderDiagnosticEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want ProviderDiagnosticEvent", sink.events[0].Payload)
	}
	if payload.Severity != "warning" || payload.Message != "provider replaced its process" {
		t.Errorf("diagnostic = %+v, want the folded warning", payload)
	}
}

// TestEmitAdvisorWarningsReportsOneAPIRetrySummary proves a non-streaming advisor
// call surfaces the CLI's own API retries as exactly one folded summary warning.
func TestEmitAdvisorWarningsReportsOneAPIRetrySummary(t *testing.T) {
	summary := "claude CLI retried the API request 2 time(s) (last: overloaded, status 529)"
	sink := &toolSink{}
	emitAdvisorWarnings(sink, provider.ChatResponse{Warnings: []string{summary}})
	if len(sink.events) != 1 {
		t.Fatalf("event count = %d, want one provider diagnostic", len(sink.events))
	}
	payload, ok := sink.events[0].Payload.(output.ProviderDiagnosticEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want ProviderDiagnosticEvent", sink.events[0].Payload)
	}
	if payload.Severity != "warning" || payload.Message != summary {
		t.Errorf("diagnostic = %+v, want the summary warning", payload)
	}
}
