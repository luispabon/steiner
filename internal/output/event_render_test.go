package output

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/provider"
)

func TestRenderModelCallFinishedIncludesNonzeroCacheTokens(t *testing.T) {
	seg := renderEvent(Event{Payload: ModelCallFinishedEvent{
		Turn: 2, PromptTokens: 120, CacheReadTokens: 80, CacheCreateTokens: 10,
	}})
	for _, field := range []string{"prompt_tokens=120", "cache_read_tokens=80", "cache_create_tokens=10"} {
		if !strings.Contains(seg.Text, field) {
			t.Errorf("rendered event %q missing %q", seg.Text, field)
		}
	}
	zero := renderEvent(Event{Payload: ModelCallFinishedEvent{Turn: 2}})
	for _, field := range []string{"prompt_tokens=", "cache_read_tokens=", "cache_create_tokens="} {
		if strings.Contains(zero.Text, field) {
			t.Errorf("rendered zero fields in %q", zero.Text)
		}
	}
}

func TestRenderConfigWarningEvent(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{
			name:    "plain message",
			message: "project_context.max_tokens is deprecated",
			want:    "project_context.max_tokens is deprecated",
		},
		{
			name:    "empty message",
			message: "",
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seg := renderEvent(NewConfigWarningEvent(tt.message))
			if seg.Channel != ChannelStatus {
				t.Fatalf("Channel = %q, want %q", seg.Channel, ChannelStatus)
			}
			if seg.Label != "status" {
				t.Fatalf("Label = %q, want %q", seg.Label, "status")
			}
			if seg.Text != tt.want {
				t.Fatalf("Text = %q, want %q", seg.Text, tt.want)
			}
		})
	}
}

func TestRenderSkillTruncatedEvent(t *testing.T) {
	seg := renderEvent(NewSkillTruncatedEvent("docs", 2048, 1024))
	if seg.Channel != ChannelStatus {
		t.Fatalf("Channel = %q, want %q", seg.Channel, ChannelStatus)
	}
	if seg.Label != "status" {
		t.Fatalf("Label = %q, want %q", seg.Label, "status")
	}
	want := "warning: skill docs is 2048 bytes, over the 1024-byte skill cap; truncated to 1024 bytes"
	if seg.Text != want {
		t.Fatalf("Text = %q, want %q", seg.Text, want)
	}
}

func TestRenderSkillStateEvent(t *testing.T) {
	seg := renderEvent(NewSkillStateEvent("docs", SkillStateEnabled))
	if seg.Channel != ChannelStatus {
		t.Fatalf("Channel = %q, want %q", seg.Channel, ChannelStatus)
	}
	if seg.Label != "status" {
		t.Fatalf("Label = %q, want %q", seg.Label, "status")
	}
	if seg.Text != "skill docs enabled" {
		t.Fatalf("Text = %q, want %q", seg.Text, "skill docs enabled")
	}
}

func TestRenderRunStartedEvent(t *testing.T) {
	event := NewRunStartedEvent("oneshot", "gpt-4", "analyze this", 10, 4096)
	seg := renderEvent(event)
	if seg.Channel != ChannelStatus {
		t.Fatalf("Channel = %q", seg.Channel)
	}
	if seg.Label != "status" {
		t.Fatalf("Label = %q", seg.Label)
	}
}

func TestRenderAssistantMessageEvent(t *testing.T) {
	event := NewAssistantMessageEvent(1, "assistant", "Response text")
	seg := renderEvent(event)
	if seg.Channel != ChannelAssistant {
		t.Fatalf("Channel = %q, want %q", seg.Channel, ChannelAssistant)
	}
	if seg.Label != "assistant" {
		t.Fatalf("Label = %q, want %q", seg.Label, "assistant")
	}
	if seg.Text != "turn=1 role=assistant content=Response text" {
		t.Fatalf("Text = %q", seg.Text)
	}
}

func TestRenderAssistantChunkEvent(t *testing.T) {
	event := NewAssistantChunkEventWithSource(1, "chunk", ChunkSourceAssistant)
	seg := renderEvent(event)
	if seg.Channel != ChannelAssistant {
		t.Fatalf("Channel = %q", seg.Channel)
	}
	if seg.Label != "assistant" {
		t.Fatalf("Label = %q, want %q", seg.Label, "assistant")
	}
	if seg.Text != "turn=1 source=assistant chunk=chunk" {
		t.Fatalf("Text = %q", seg.Text)
	}
}

func TestRenderThinkingChunkEvent(t *testing.T) {
	event := NewThinkingChunkEventWithSource(1, "thinking text", ChunkSourceAssistant)
	seg := renderEvent(event)
	if seg.Channel != ChannelStatus {
		t.Fatalf("Channel = %q", seg.Channel)
	}
	if seg.Label != "thinking" {
		t.Fatalf("Label = %q", seg.Label)
	}
	if seg.Text != "turn=1 source=assistant thinking=thinking text" {
		t.Fatalf("Text = %q", seg.Text)
	}
}

func TestErrorChannelHelper(t *testing.T) {
	ch, label := errorChannel(true)
	if ch != ChannelError || label != "error" {
		t.Fatalf("error case failed")
	}
	ch, label = errorChannel(false)
	if ch != ChannelStatus || label != "status" {
		t.Fatalf("non-error case failed")
	}
}

func TestRenderModelCallFinishedEventWithError(t *testing.T) {
	event := NewModelCallFinishedEvent(ModelCallFinishedParams{
		Turn:  1,
		Model: "gpt-4",
		Err:   errors.New("test error"),
	})
	seg := renderEvent(event)
	if seg.Channel != ChannelError {
		t.Fatalf("Channel = %q, want error", seg.Channel)
	}
}

type eventRendererCoverage struct {
	eventType string
	payload   any
	want      Segment
	// exemption explains why a renderer intentionally returns an empty
	// Segment. Exactly one of a non-empty want or an exemption must be set, so a
	// silent renderer cannot pass through an accidental empty expectation.
	exemption string
}

func TestEventRenderersCoverPayloadTypes(t *testing.T) {
	fixtures := []eventRendererCoverage{
		{
			eventType: EventTypeRunStarted,
			payload: RunStartedEvent{
				Mode: "oneshot", Model: "gpt-4", Prompt: "analyze this", MaxTurns: 10, MaxTokens: 4096,
			},
			want: Segment{Channel: ChannelStatus, Label: "status", Text: "run started mode=oneshot model=gpt-4 prompt=analyze this turn_limit=10 token_limit=4096"},
		},
		{
			eventType: EventTypeAssistantMessage,
			payload:   AssistantMessageEvent{Turn: 1, Role: "assistant", Content: "Response text"},
			want:      Segment{Channel: ChannelAssistant, Label: "assistant", Text: "turn=1 role=assistant content=Response text"},
		},
		{
			eventType: EventTypeAssistantChunk,
			payload:   AssistantChunkEvent{Turn: 1, Content: "chunk", Source: ChunkSourceAssistant},
			want:      Segment{Channel: ChannelAssistant, Label: "assistant", Text: "turn=1 source=assistant chunk=chunk"},
		},
		{
			eventType: EventTypeThinkingChunk,
			payload:   ThinkingChunkEvent{Turn: 1, Content: "thinking text", Source: ChunkSourceAssistant},
			want:      Segment{Channel: ChannelStatus, Label: "thinking", Text: "turn=1 source=assistant thinking=thinking text"},
		},
		{
			eventType: EventTypeProviderDiagnostic,
			payload: ProviderDiagnosticEvent{
				Turn: 2, Severity: "warning", Kind: DiagnosticKindRetry, Message: "retrying request", Partial: true,
			},
			want: Segment{Channel: ChannelStatus, Label: "status", Text: "provider turn=2 warning partial=true message=retrying request"},
		},
		{
			eventType: EventTypeContextReport,
			payload:   ContextReportEvent{Title: "Context report", Content: "context report body", Display: "overlay"},
			want:      Segment{Channel: ChannelAssistant, Label: "context", Text: "context report body"},
		},
		{
			eventType: EventTypeModelCallStarted,
			payload:   ModelCallStartedEvent{Turn: 2, Model: "gpt-4", MessageCount: 3},
			want:      Segment{Channel: ChannelStatus, Label: "status", Text: "model turn=2 started messages=3 model=gpt-4"},
		},
		{
			eventType: EventTypeModelCallFinished,
			payload: ModelCallFinishedEvent{
				Turn: 2, Model: "gpt-4", FinishReason: "stop", ToolCalls: 1, CompletionTokens: 20, PromptTokens: 120, CacheReadTokens: 80, CacheCreateTokens: 10,
			},
			want: Segment{Channel: ChannelStatus, Label: "status", Text: "model turn=2 finished model=gpt-4 finish=stop tool_calls=1 tokens=20 prompt_tokens=120 cache_read_tokens=80 cache_create_tokens=10"},
		},
		{
			eventType: EventTypeToolCallStarted,
			payload: ToolCallStartedEvent{
				Turn: 1, Tool: "bash", CallID: "call-1", Arguments: map[string]any{"command": "ls"},
			},
			want: Segment{Channel: ChannelTool, Label: "tool", Text: `turn=1 start tool=bash id=call-1 args={"command":"ls"}`},
		},
		{
			eventType: EventTypeToolCallQueued,
			payload: ToolCallQueuedEvent{
				Turn: 1, Tool: "bash", CallID: "call-1", Arguments: map[string]any{"command": "ls"},
			},
			want: Segment{Channel: ChannelTool, Label: "tool", Text: `turn=1 queued tool=bash id=call-1 args={"command":"ls"}`},
		},
		{
			eventType: EventTypeToolCallFinished,
			payload:   ToolCallFinishedEvent{Turn: 1, Tool: "bash", CallID: "call-1", Result: "ok"},
			want:      Segment{Channel: ChannelTool, Label: "tool", Text: "turn=1 end tool=bash id=call-1 result=ok"},
		},
		{
			eventType: EventTypeBashArtifactTruncated,
			payload:   BashArtifactTruncatedEvent{Turn: 1, CallID: "call-1", FilePath: "/tmp/out.txt", Message: "bash output truncated"},
			want:      Segment{Channel: ChannelStatus, Label: "bash artifact", Text: "bash output truncated"},
		},
		{
			eventType: EventTypeDelegationAccepted,
			payload: DelegationAcceptedEvent{
				DelegationOccurrence: DelegationOccurrence{CallID: "call-1", BatchID: "batch-1", AgentID: "agent-1"},
				Group:                "group-1",
			},
			want: Segment{Channel: ChannelStatus, Label: "delegation accepted", Text: "call=call-1 agent=agent-1 batch=batch-1 group=group-1"},
		},
		{
			eventType: EventTypeDelegationComplete,
			payload: DelegationCompleteEvent{
				DelegationOccurrence:     DelegationOccurrence{CallID: "call-1", BatchID: "batch-1", AgentID: "agent-1"},
				Status:                   "completed",
				TurnCount:                3,
				TokenCount:               100,
				ToolCallCount:            2,
				InputTokens:              50,
				CacheReadTokens:          50,
				CacheReportedInputTokens: 100,
			},
			want: Segment{Channel: ChannelStatus, Label: "delegation complete", Text: "agent-1 status=completed turns=3 tokens=100 tokens_in=100 tokens_out=100 tokens_total=200 tool_calls=2 cache=50.0%"},
		},
		{
			eventType: EventTypeAdvisorStarted,
			payload:   AdvisorStartedEvent{Model: "gpt-4", UseNumber: 2, MaxUses: 3},
			want:      Segment{Channel: ChannelStatus, Label: "advisor", Text: "advisor started model=gpt-4 use=2/3"},
		},
		{
			eventType: EventTypeAdvisorComplete,
			payload: AdvisorCompleteEvent{
				Model: "gpt-4", UseNumber: 2, MaxUses: 3, Note: "found issue", Truncated: true,
				CacheReadTokens: 50, CacheReportedInputTokens: 100,
			},
			want: Segment{Channel: ChannelStatus, Label: "advisor", Text: "advisor complete model=gpt-4 use=2/3 note=found issue truncated=true cache=50.0%"},
		},
		{
			eventType: EventTypeAdvisorBudgetExhausted,
			payload:   AdvisorBudgetExhaustedEvent{Model: "gpt-4", Used: 2, MaxUses: 3, Message: "budget exhausted"},
			want:      Segment{Channel: ChannelStatus, Label: "advisor", Text: "advisor budget exhausted model=gpt-4 use=2/3 message=budget exhausted"},
		},
		{
			eventType: EventTypeAdvisorPendingInvestigations,
			payload:   AdvisorPendingInvestigationsEvent{Pending: []string{"parser tests", "docs"}},
			want:      Segment{Channel: ChannelStatus, Label: "advisor", Text: "advisor not called pending=parser tests, docs"},
		},
		{
			eventType: EventTypePhaseTransition,
			payload: PhaseTransitionEvent{
				RunID: "run-1", From: "plan", To: "implement", Status: "started", Model: "gpt-4", SessionID: "session-1",
			},
			want: Segment{Channel: ChannelStatus, Label: "phase", Text: "phase transition plan -> implement started model=gpt-4 session=session-1 run=run-1"},
		},
		{
			eventType: EventTypePhaseIndicator,
			payload:   PhaseIndicatorEvent{RunID: "run-1", Phase: "implement", State: "active", Message: "starting"},
			want:      Segment{Channel: ChannelStatus, Label: "phase", Text: "phase implement active starting run=run-1"},
		},
		{
			eventType: EventTypeApprovalAccepted,
			payload: ApprovalEvent{
				Turn: 1, Tool: "mutate", CallID: "call-1", RequestID: "req-1", Mode: "write", Preview: "file.txt", Allowed: true, Message: "approved", Kind: "write",
			},
			want: Segment{Channel: ChannelApproval, Label: "approval", Text: "turn=1 accepted tool=mutate mode=write args=file.txt message=approved"},
		},
		{
			eventType: EventTypeWorkflowHandoffAccepted,
			payload: WorkflowHandoffEvent{
				Next: "implement", Target: "agent", Message: "handoff", Decision: "accepted", Submission: "sub-1",
			},
			want: Segment{Channel: ChannelStatus, Label: "handoff", Text: "workflow handoff accepted next=implement target=agent message=handoff"},
		},
		{
			eventType: EventTypeStopReason,
			payload: StopReasonEvent{
				Reason: "max_turns", Turn: 3, Summary: "stopped after 3 turns: reached the max turn limit", Action: "increase limits.max_turns",
			},
			want: Segment{Channel: ChannelStatus, Label: "status", Text: "stopped after 3 turns: reached the max turn limit next: increase limits.max_turns"},
		},
		{
			eventType: EventTypeUserInput,
			payload:   UserInputEvent{Content: "hello", Mode: "build"},
			want:      Segment{Channel: ChannelStatus, Label: "input", Text: "mode=build content=hello"},
		},
		{
			eventType: EventTypeAPIRequest,
			payload:   APIRequestEvent{Model: "gpt-4", Turn: 1},
			want:      Segment{Channel: ChannelStatus, Label: "api", Text: "model=gpt-4"},
		},
		{
			eventType: EventTypeAPIResponse,
			payload:   APIResponseEvent{FinishReason: "stop", Turn: 1},
			want:      Segment{Channel: ChannelStatus, Label: "api", Text: "finish=stop"},
		},
		{
			eventType: EventTypeContextDiagnostics,
			payload: ContextDiagnosticsEvent{
				Kind: "diagnostic", Scope: "context", Turn: 2, SessionState: "loaded", Truncated: true, Notes: []string{"note one"},
			},
			want: Segment{Channel: ChannelStatus, Label: "context", Text: "context diagnostics kind=diagnostic scope=context turn=2 state loaded truncated=true notes=note one"},
		},
		{
			eventType: EventTypeContextDiagnostics,
			payload: ContextCompactionEvent{
				Scope: "conversation", Turn: 2, Severity: "info", CompactionCount: 1, SummarizedMessages: 4,
				RetainedMessages: 2, RetainedUnits: 1, SummaryTitle: "Summary", SummaryBytes: 64, Mode: "auto",
			},
			want: Segment{Channel: ChannelStatus, Label: "context", Text: "info: compaction #1 turn 2 4 messages summarized; 2 messages retained in 1 units; compactions 1; mode=auto; retained units=1; threshold achieved=false; kept summary \"Summary\"; summary 64 bytes"},
		},
		{
			eventType: EventTypeContextDiagnostics,
			payload: ContextSessionHealthEvent{
				Scope: "conversation", Turn: 2, Severity: "warning", SessionState: "warn", CompactionCount: 1,
				RestartGuidance: "restart soon", Notes: []string{"note one"},
			},
			want: Segment{Channel: ChannelStatus, Label: "context", Text: "warning: session health #1 turn 2; state warn; restart soon; after 1 compaction; notes note one"},
		},
		{
			eventType: EventTypeContextDiagnostics,
			payload: ContextBudgetEvent{
				Scope: "context", Turn: 2, UsedBytes: 512, BudgetBytes: 1024, Truncated: true, Notes: []string{"note one"},
			},
			want: Segment{Channel: ChannelStatus, Label: "context", Text: "budget context used 512/1024 bytes; turn 2; truncated; notes note one"},
		},
		{
			eventType: EventTypeContextDiagnostics,
			payload: ContextFileAnnotationEvent{
				Scope: "read", Turn: 2, Severity: "info", Action: "annotated", Reason: "changed", Path: "main.go", Notes: []string{"previous_turn=1"},
			},
			want: Segment{Channel: ChannelStatus, Label: "context", Text: "info: file annotation turn 2; annotated; path=main.go; reason=changed; notes previous_turn 1"},
		},
		{
			eventType: EventTypeConfigWarning,
			payload:   ConfigWarningEvent{Message: "deprecated key"},
			want:      Segment{Channel: ChannelStatus, Label: "status", Text: "deprecated key"},
		},
		{
			eventType: EventTypeSkillTruncated,
			payload:   SkillTruncatedEvent{Name: "docs", SizeBytes: 2048, CapBytes: 1024},
			want:      Segment{Channel: ChannelStatus, Label: "status", Text: "warning: skill docs is 2048 bytes, over the 1024-byte skill cap; truncated to 1024 bytes"},
		},
		{
			eventType: EventTypeSkillState,
			payload:   SkillStateEvent{Name: "docs", State: SkillStateEnabled},
			want:      Segment{Channel: ChannelStatus, Label: "status", Text: "skill docs enabled"},
		},
		{
			eventType: EventTypeReplayStarted,
			payload:   ReplayStartedEvent{},
			exemption: "replay boundary is display-only and renders no segment",
		},
		{
			eventType: EventTypeReplayFinished,
			payload:   ReplayFinishedEvent{},
			exemption: "replay boundary is display-only and renders no segment",
		},
		{
			eventType: EventTypeImageDeliveryFailed,
			payload: ImageDeliveryFailedEvent{
				AttemptID: "attempt-1",
				Cause:     "quarantined image delivery",
				Records: []ImageDeliveryRecord{
					{ID: "rec-1", Text: "look at this", Status: "quarantined"},
				},
			},
			exemption: "consumed by the transcript image delivery lane, which renders no segment",
		},
	}

	byType := make(map[reflect.Type]eventRendererCoverage, len(fixtures))
	for _, fixture := range fixtures {
		typ := reflect.TypeOf(fixture.payload)
		if typ == nil {
			t.Fatalf("fixture for event type %q has a nil payload", fixture.eventType)
		}
		hasWant := fixture.want != (Segment{})
		hasExemption := strings.TrimSpace(fixture.exemption) != ""
		if hasWant == hasExemption {
			t.Fatalf("fixture for event type %q (payload %s) must set exactly one of a non-empty want segment or an exemption", fixture.eventType, typ)
		}
		if _, duplicate := byType[typ]; duplicate {
			t.Fatalf("duplicate payload fixture for %s", typ)
		}
		byType[typ] = fixture
	}

	registered := make([]reflect.Type, 0, len(eventRenderers))
	for typ := range eventRenderers {
		registered = append(registered, typ)
	}
	sort.Slice(registered, func(i, j int) bool {
		return registered[i].String() < registered[j].String()
	})
	if len(registered) != len(byType) {
		t.Fatalf("registered renderer count = %d, fixture count = %d", len(registered), len(byType))
	}

	for _, typ := range registered {
		fixture, ok := byType[typ]
		if !ok {
			t.Errorf("missing payload fixture for registered renderer %s", typ)
			continue
		}
		t.Run(typ.String(), func(t *testing.T) {
			got := renderEvent(Event{Type: fixture.eventType, Payload: fixture.payload})
			if got != fixture.want {
				t.Errorf("renderEvent(%s) = %+v, want %+v", typ, got, fixture.want)
			}
		})
	}

	for typ := range byType {
		if _, ok := eventRenderers[typ]; !ok {
			t.Errorf("payload fixture for %s has no registered renderer", typ)
		}
	}
}

func TestFormatSegment(t *testing.T) {
	tests := []struct {
		segment  Segment
		wantText string
	}{
		{Segment{Label: "test", Text: "content"}, "test: content"},
		{Segment{Text: "content"}, "content"},
		{Segment{Label: "test", Text: ""}, ""},
		{Segment{Label: "test", Text: "   "}, ""},
	}

	for _, tt := range tests {
		result := formatSegment(tt.segment)
		if result != tt.wantText {
			t.Fatalf("result = %q, want %q", result, tt.wantText)
		}
	}
}

func TestRenderStopReasonEventUsageLimit(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantText  []string
		wantReset bool
	}{
		{
			name:      "with reset",
			err:       &provider.UsageLimitError{Kind: provider.UsageLimitKindUsage, Provider: "codex", Message: "slow down", ResetsAt: time.Now().Add(time.Hour)},
			wantText:  []string{"provider usage limit reached (codex)", "slow down"},
			wantReset: true,
		},
		{
			name:     "without reset",
			err:      &provider.UsageLimitError{Kind: provider.UsageLimitKindQuota, Provider: "openai", Message: "no credit"},
			wantText: []string{"provider quota exhausted (openai)", "no credit", "no reset time reported"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := evt.NewStopReasonEvent(2, "usage_limit", tt.err)
			p, ok := ev.Payload.(evt.StopReasonEvent)
			if !ok {
				t.Fatalf("payload type = %T", ev.Payload)
			}
			seg := renderStopReasonEvent(p)
			if seg.Channel != ChannelError {
				t.Errorf("Channel = %v, want ChannelError", seg.Channel)
			}
			// The reset tail renders the remaining time from the clock, so a second
			// Error() call can differ from the rendered one across a minute
			// boundary; assert the stable parts and the tail's shape instead.
			for _, want := range tt.wantText {
				if !strings.Contains(seg.Text, want) {
					t.Errorf("text %q missing %q", seg.Text, want)
				}
			}
			if tt.wantReset {
				if !strings.Contains(seg.Text, "resets ") || !strings.Contains(seg.Text, " local (in ") {
					t.Errorf("text %q missing a reset tail", seg.Text)
				}
			} else if !strings.Contains(seg.Text, "no reset time reported") {
				t.Errorf("text %q missing the no-reset tail", seg.Text)
			}
		})
	}
}
