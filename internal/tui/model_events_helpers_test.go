package tui

import (
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/output"
)

func TestApplyDeferredHandoffContract(t *testing.T) {
	t.Parallel()
	chunk := output.NewAssistantChunkEventWithSource(2, "chunk", output.ChunkSourceAssistant)
	state := output.NewConversationStateEvent(conversationStateWaiting, false, 1, false)
	cases := []struct {
		name         string
		pending      bool
		interrupt    bool
		event        output.Event
		wantDeferred bool
		wantQueued   int
	}{
		{name: "without pending settlement applies event", event: chunk},
		{name: "pending settlement defers event", pending: true, event: chunk, wantDeferred: true, wantQueued: 1},
		{name: "pending settlement defers handoff stop", pending: true, event: output.NewStopReasonEvent(1, "workflow_handoff", nil), wantDeferred: true, wantQueued: 1},
		{name: "pending settlement applies non-handoff stop", pending: true, event: output.NewStopReasonEvent(1, "cancelled", nil)},
		{name: "pending settlement drops interrupted event", pending: true, interrupt: true, event: chunk, wantDeferred: true},
		{name: "pending settlement keeps conversation state during interrupt", pending: true, interrupt: true, event: state, wantDeferred: true, wantQueued: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			if tc.pending {
				m.pendingWorkflowHandoffLaunch = &workflowHandoffLaunch{waiting: true}
			}
			m.interruptPending = tc.interrupt

			if got := m.applyDeferredHandoff(tc.event); got != tc.wantDeferred {
				t.Fatalf("applyDeferredHandoff = %v, want %v", got, tc.wantDeferred)
			}
			if len(m.workflowHandoffDeferredEvents) != tc.wantQueued {
				t.Fatalf("deferred events = %d, want %d", len(m.workflowHandoffDeferredEvents), tc.wantQueued)
			}
			if tc.wantQueued == 1 && m.workflowHandoffDeferredEvents[0].Type != tc.event.Type {
				t.Errorf("deferred event type = %q, want %q", m.workflowHandoffDeferredEvents[0].Type, tc.event.Type)
			}
		})
	}
}

func TestShouldDropInterruptedEventContract(t *testing.T) {
	t.Parallel()
	chunk := output.NewAssistantChunkEventWithSource(1, "chunk", output.ChunkSourceAssistant)
	cases := []struct {
		name      string
		interrupt bool
		flushing  bool
		event     output.Event
		want      bool
	}{
		{name: "no interrupt pending keeps event", event: chunk},
		{name: "interrupt pending drops ordinary event", interrupt: true, event: chunk, want: true},
		{name: "interrupt pending keeps exempt stop reason", interrupt: true, event: output.NewStopReasonEvent(1, "complete", nil)},
		{name: "deferred flush keeps ordinary event", interrupt: true, flushing: true, event: chunk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m.interruptPending = tc.interrupt
			m.flushingDeferredEvents = tc.flushing
			if got := m.shouldDropInterruptedEvent(tc.event); got != tc.want {
				t.Fatalf("shouldDropInterruptedEvent = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestApplyContextReportEventContract(t *testing.T) {
	t.Parallel()
	t.Run("agent report without sidebar is consumed and dropped", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		payload := output.ContextReportEvent{
			Title:   "Context Report",
			Content: "agent report",
			Display: output.ContextReportDisplayOverlay,
			Agent:   &output.ContextReportAgent{ID: "agent-1"},
		}
		if !m.applyContextReportEvent(payload) {
			t.Fatal("applyContextReportEvent = false, want consumed")
		}
		if m.contextOverlay.IsOpen() || len(m.contextOverlay.reports) != 0 {
			t.Fatalf("overlay open=%v reports=%v, want dropped report", m.contextOverlay.IsOpen(), m.contextOverlay.reports)
		}
	})

	t.Run("agent report caches an unselected agent", func(t *testing.T) {
		t.Parallel()
		m := contextAgentRosterModel(t, 130, map[string]*rosterEntry{
			"agent-1": rosterAgent("agent-1", "review", rosterRunning, 10, 0, 1),
		})
		payload := output.ContextReportEvent{
			Title:   "Context Report",
			Content: "agent report",
			Display: output.ContextReportDisplayOverlay,
			Agent:   &output.ContextReportAgent{ID: "agent-1"},
		}
		if !m.applyContextReportEvent(payload) {
			t.Fatal("applyContextReportEvent = false, want consumed")
		}
		if got := m.contextOverlay.reports["agent-1"]; got != "agent report" {
			t.Errorf("cached report = %q, want %q", got, "agent report")
		}
		if m.contextOverlay.content != contextOverlayPlaceholder {
			t.Errorf("pane content = %q, want the loading placeholder", m.contextOverlay.content)
		}
	})

	t.Run("selected agent report fills the pane", func(t *testing.T) {
		t.Parallel()
		m := contextAgentRosterModel(t, 130, map[string]*rosterEntry{
			"agent-1": rosterAgent("agent-1", "review", rosterRunning, 10, 0, 1),
		})
		payload := output.ContextReportEvent{
			Title:   "Context Report",
			Content: "orchestrator report",
			Display: output.ContextReportDisplayOverlay,
			Agent:   &output.ContextReportAgent{},
		}
		if !m.applyContextReportEvent(payload) {
			t.Fatal("applyContextReportEvent = false, want consumed")
		}
		if m.contextOverlay.content != "orchestrator report" {
			t.Errorf("pane content = %q, want %q", m.contextOverlay.content, "orchestrator report")
		}
	})

	t.Run("overlay display opens the overlay", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
		payload := output.ContextReportEvent{
			Title:   "Context Report",
			Content: "line one\nline two",
			Display: output.ContextReportDisplayOverlay,
		}
		if !m.applyContextReportEvent(payload) {
			t.Fatal("applyContextReportEvent = false, want consumed")
		}
		if !m.contextOverlay.IsOpen() {
			t.Fatal("contextOverlay = closed, want open after overlay report")
		}
		if got := m.contextOverlay.title; got != "Context Report" {
			t.Errorf("contextOverlay title = %q, want Context Report", got)
		}
	})

	t.Run("inline display falls through", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		payload := output.ContextReportEvent{
			Title:   "Context Report",
			Content: "short",
			Display: output.ContextReportDisplayInline,
		}
		if m.applyContextReportEvent(payload) {
			t.Fatal("applyContextReportEvent = true, want false for inline report")
		}
		if m.contextOverlay.IsOpen() {
			t.Error("inline report opened the overlay")
		}
	})
}

func TestCancelSupersededWorkflowHandoffContract(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		event         output.Event
		waiting       bool
		wantCancelled bool
	}{
		{name: "agent scoped stop is ignored", event: output.WithAgentScope(output.NewStopReasonEvent(1, "complete", nil), "child-1")},
		{name: "agent scoped stop is ignored for a waiting settlement", event: output.WithAgentScope(output.NewStopReasonEvent(1, "complete", nil), "child-1"), waiting: true},
		{name: "non stop event is ignored", event: output.NewAssistantChunkEventWithSource(1, "chunk", output.ChunkSourceAssistant)},
		{name: "handoff stop keeps the settlement", event: output.NewStopReasonEvent(1, "workflow_handoff", nil)},
		{name: "handoff stop keeps a waiting settlement", event: output.NewStopReasonEvent(1, "workflow_handoff", nil), waiting: true},
		{name: "other stop cancels the settlement", event: output.NewStopReasonEvent(1, "cancelled", nil), wantCancelled: true},
		{name: "stop with unexpected payload cancels", event: output.Event{Type: output.EventTypeStopReason, Payload: output.ConversationStateEvent{}}, wantCancelled: true},
		{name: "other stop cancels a waiting settlement and keeps it attached", event: output.NewStopReasonEvent(1, "cancelled", nil), waiting: true, wantCancelled: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			cancelled := false
			launch := &workflowHandoffLaunch{waiting: tc.waiting, cancel: func() { cancelled = true }}
			m.pendingWorkflowHandoffLaunch = launch
			m.suppressWorkflowHandoffRun = true

			m.cancelSupersededWorkflowHandoff(tc.event)

			if cancelled != tc.wantCancelled || launch.cancelled != tc.wantCancelled {
				t.Fatalf("cancelled=%v launch.cancelled=%v, want %v", cancelled, launch.cancelled, tc.wantCancelled)
			}
			wantAttached := !tc.wantCancelled || tc.waiting
			if wantAttached {
				if m.pendingWorkflowHandoffLaunch != launch {
					t.Error("pending launch detached from the settlement")
				}
			} else if m.pendingWorkflowHandoffLaunch != nil {
				t.Error("pending launch stayed attached after cancellation")
			}
			if m.suppressWorkflowHandoffRun != !tc.wantCancelled {
				t.Errorf("suppressWorkflowHandoffRun = %v, want %v", m.suppressWorkflowHandoffRun, !tc.wantCancelled)
			}
		})
	}
}

func TestApplyPayloadEventDoneContract(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		event       output.Event
		wantDone    bool
		wantCmd     bool
		wantHandoff bool
		check       func(t *testing.T, m *Model)
	}{
		{name: "history loaded returns done without command", event: output.NewHistoryLoadedEvent([]string{"first"}), wantDone: true},
		{name: "workflow handoff request returns done without command", event: output.NewWorkflowHandoffRequestedEvent("build", "build", "", ""), wantDone: true, wantHandoff: true},
		{name: "workflow handoff accepted falls through", event: output.NewWorkflowHandoffAcceptedEvent("build", "build", ""), wantDone: false},
		{name: "phase transition completed returns done without command", event: output.NewPhaseTransitionEvent(output.PhaseTransitionEventParams{
			RunID: "run-1", From: "plan", To: "build", Status: "completed",
		}), wantDone: true},
		{name: "phase transition starting returns done with command", event: output.NewPhaseTransitionEvent(output.PhaseTransitionEventParams{
			RunID: "run-1", From: "plan", To: "build", Status: "starting",
		}), wantDone: true, wantCmd: true},
		{
			name:     "activity payload is consumed before the switch",
			event:    output.NewModelCallStartedEvent(1, "model", 0),
			wantDone: false,
			check: func(t *testing.T, m *Model) {
				if m.activity.label != "waiting" {
					t.Errorf("activity label = %q, want waiting: pre-switch activity helper did not run", m.activity.label)
				}
			},
		},
		{
			name:     "diagnostic payload is consumed before the switch",
			event:    output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{Kind: output.DiagnosticKindRetry, Message: "retrying", Attempt: 2, MaxAttempts: 5}),
			wantDone: false,
			check: func(t *testing.T, m *Model) {
				if want := retryLabel(2, 5); m.activity.retry != want {
					t.Errorf("activity retry = %q, want %q: pre-switch diagnostic helper did not run", m.activity.retry, want)
				}
			},
		},
		{name: "unrelated payload falls through the switch", event: output.NewUserInputEvent("hello", "interactive", nil), wantDone: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			cmd, done := m.applyPayloadEvent(tc.event)
			if done != tc.wantDone {
				t.Fatalf("applyPayloadEvent done = %v, want %v", done, tc.wantDone)
			}
			if (cmd != nil) != tc.wantCmd {
				t.Errorf("applyPayloadEvent cmd non-nil = %t, want %t", cmd != nil, tc.wantCmd)
			}
			if tc.wantCmd {
				if msg := cmd(); msg != nil {
					t.Errorf("phase transition command returned %T, want nil without controller", msg)
				}
			}
			if m.workflowHandoff.IsOpen() != tc.wantHandoff {
				t.Errorf("workflowHandoff open = %t, want %t", m.workflowHandoff.IsOpen(), tc.wantHandoff)
			}
			if tc.check != nil {
				tc.check(t, m)
			}
		})
	}
}

func TestApplyHistoryLoadedEventContract(t *testing.T) {
	t.Parallel()
	t.Run("empty snapshot keeps existing history", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			prompts []string
		}{
			{name: "nil", prompts: nil},
			{name: "empty", prompts: []string{}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := newModel(Config{}, nil)
				m.fileHistory = []string{"previous"}
				m.fileHistoryIdx = 1

				m.applyHistoryLoadedEvent(output.HistoryLoadedEvent{Prompts: tc.prompts})

				if !reflect.DeepEqual(m.fileHistory, []string{"previous"}) {
					t.Errorf("fileHistory = %v, want [previous]", m.fileHistory)
				}
				if m.fileHistoryIdx != 1 {
					t.Errorf("fileHistoryIdx = %d, want 1", m.fileHistoryIdx)
				}
			})
		}
	})

	t.Run("non-empty snapshot stores a reversed copy", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		prompts := []string{"one", "two", "three"}

		m.applyHistoryLoadedEvent(output.HistoryLoadedEvent{Prompts: prompts})

		want := []string{"three", "two", "one"}
		if !reflect.DeepEqual(m.fileHistory, want) {
			t.Errorf("fileHistory = %v, want %v", m.fileHistory, want)
		}
		if m.fileHistoryIdx != -1 {
			t.Errorf("fileHistoryIdx = %d, want -1", m.fileHistoryIdx)
		}
		if !reflect.DeepEqual(prompts, []string{"one", "two", "three"}) {
			t.Errorf("source slice mutated = %v, want [one two three]", prompts)
		}
	})
}

func TestApplyOneshotFinishedEventRestoresState(t *testing.T) {
	t.Parallel()
	m := newModel(Config{Model: "ordinary", CurrentModelAlias: "ordinary", ModelNames: []string{"ordinary", "phase"}}, nil)
	m.oneshotRunning = true
	m.oneshotPhase = "plan"
	m.status.oneshotPhase = "plan"
	m.sidebar.oneshotPhase = "plan"
	m.applyModelSelection("phase", "")
	m.pendingVisionChangeDuringTurn = true
	if m.primaryModel != "phase" {
		t.Fatalf("setup: primaryModel = %q, want phase", m.primaryModel)
	}

	m.applyOneshotFinishedEvent()

	if m.oneshotRunning {
		t.Error("oneshotRunning = true, want false")
	}
	for _, got := range []struct {
		name  string
		value string
	}{
		{name: "oneshotPhase", value: m.oneshotPhase},
		{name: "status.oneshotPhase", value: m.status.oneshotPhase},
		{name: "sidebar.oneshotPhase", value: m.sidebar.oneshotPhase},
	} {
		if got.value != "" {
			t.Errorf("%s = %q, want empty", got.name, got.value)
		}
	}
	if m.pendingVisionChangeDuringTurn {
		t.Error("pendingVisionChangeDuringTurn = true, want false")
	}
	if m.primaryModel != "ordinary" || m.currentModelAlias != "ordinary" {
		t.Errorf("model = (%q, %q), want ordinary", m.primaryModel, m.currentModelAlias)
	}
}

func TestApplyActivityPayloadContract(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		payload      any
		wantHandled  bool
		wantLabel    string
		wantDetail   string
		wantRetry    string
		wantSpinning bool
	}{
		{name: "model call started", payload: output.ModelCallStartedEvent{Turn: 1}, wantHandled: true, wantLabel: "waiting", wantRetry: "retry", wantSpinning: true},
		{name: "api request", payload: output.APIRequestEvent{Turn: 1}, wantHandled: true, wantLabel: "waiting", wantRetry: "retry", wantSpinning: true},
		{name: "tool call started", payload: output.ToolCallStartedEvent{Turn: 1, Tool: "bash"}, wantHandled: true, wantLabel: "running tool", wantDetail: "bash", wantSpinning: true},
		{name: "tool call finished", payload: output.ToolCallFinishedEvent{Turn: 1, Tool: " bash "}, wantHandled: true, wantLabel: "tool complete", wantDetail: "bash", wantRetry: "retry"},
		{name: "assistant chunk clears retry", payload: output.AssistantChunkEvent{Turn: 1, Content: "hi"}, wantHandled: true, wantLabel: "before", wantDetail: "keep"},
		{name: "thinking chunk clears retry", payload: output.ThinkingChunkEvent{Turn: 1, Content: "hm"}, wantHandled: true, wantLabel: "before", wantDetail: "keep"},
		{name: "unrelated payload falls through", payload: output.ConfigWarningEvent{Message: "warn"}, wantLabel: "before", wantDetail: "keep", wantRetry: "retry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m.activity.label = "before"
			m.activity.detail = "keep"
			m.activity.retry = "retry"

			if got := m.applyActivityPayload(tc.payload); got != tc.wantHandled {
				t.Fatalf("applyActivityPayload = %v, want %v", got, tc.wantHandled)
			}
			if m.activity.label != tc.wantLabel || m.activity.detail != tc.wantDetail || m.activity.retry != tc.wantRetry || m.activity.spinning != tc.wantSpinning {
				t.Errorf("activity = %+v, want label=%q detail=%q retry=%q spinning=%v", m.activity, tc.wantLabel, tc.wantDetail, tc.wantRetry, tc.wantSpinning)
			}
		})
	}
}

func TestApplyDiagnosticPayloadContract(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		payload    any
		want       bool
		wantRetry  string
		wantOutput string
	}{
		{name: "retry diagnostic sets retry label", payload: output.ProviderDiagnosticEvent{Kind: output.DiagnosticKindRetry, Message: "retrying", Attempt: 2, MaxAttempts: 5}, want: true, wantRetry: retryLabel(2, 5)},
		{name: "reset diagnostic without message keeps retry label", payload: output.ProviderDiagnosticEvent{Kind: output.DiagnosticKindRetry, Message: "", Attempt: 2, MaxAttempts: 5}, want: true, wantRetry: "retrying 1/3"},
		{name: "config warning appends notice", payload: output.ConfigWarningEvent{Message: "config warning"}, want: true, wantRetry: "retrying 1/3", wantOutput: "⚠ config warning"},
		{name: "skill truncated appends notice", payload: output.SkillTruncatedEvent{Name: "docs", SizeBytes: 2048, CapBytes: 1024}, want: true, wantRetry: "retrying 1/3", wantOutput: "warning: skill docs is 2048 bytes, over the 1024-byte skill cap; truncated to 1024 bytes"},
		{name: "skill state appends status", payload: output.SkillStateEvent{Name: "docs", State: output.SkillStateDisabled}, want: true, wantRetry: "retrying 1/3", wantOutput: "skill docs disabled"},
		{name: "unrelated payload falls through", payload: output.ModelCallStartedEvent{Turn: 1}, want: false, wantRetry: "retrying 1/3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m.activity.retry = "retrying 1/3"

			if got := m.applyDiagnosticPayload(tc.payload); got != tc.want {
				t.Fatalf("applyDiagnosticPayload = %v, want %v", got, tc.want)
			}
			if m.activity.retry != tc.wantRetry {
				t.Errorf("activity.retry = %q, want %q", m.activity.retry, tc.wantRetry)
			}
			got := strings.TrimSpace(stripANSI(m.content.String(200)))
			switch {
			case tc.wantOutput == "":
				if got != "" {
					t.Errorf("transcript output = %q, want none", got)
				}
			case !strings.Contains(got, tc.wantOutput):
				t.Errorf("transcript output = %q, want it to contain %q", got, tc.wantOutput)
			}
		})
	}
}
