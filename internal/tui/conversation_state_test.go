package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

// applyConversationStateUnstampedEvent applies an unstamped (Epoch 0) conversation state event.
func applyConversationStateUnstampedEvent(t *testing.T, m *Model, state string, held bool, pending int, budget bool) {
	t.Helper()
	m.applyEvent(output.NewConversationStateEvent(state, held, pending, budget))
}

// TestApplyConversationStateEventPayload pins the helper's stale filter and
// the applyEvent early return for a typed payload.
func TestApplyConversationStateEventPayload(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m.controller = &epochController{testController: &testController{}, epoch: 2}

	stale := output.ConversationStateEvent{State: conversationStateWaiting, Held: true, Pending: 3, Epoch: 1}
	m.applyConversationStateEvent(stale)
	if m.convStateSeen || m.convState != (output.ConversationStateEvent{}) {
		t.Fatalf("stale payload reached state: %+v seen=%v", m.convState, m.convStateSeen)
	}

	fresh := output.ConversationStateEvent{State: conversationStateWaiting, Held: true, Pending: 3, Epoch: 2}
	m.applyConversationStateEvent(fresh)
	if !m.convStateSeen || m.convState != fresh {
		t.Fatalf("convState = %+v seen=%v, want %+v", m.convState, m.convStateSeen, fresh)
	}

	seqBefore := m.syncDebounceSeq
	if cmd := m.applyEvent(output.NewConversationStateEvent(conversationStateWaiting, true, 3, false)); cmd != nil {
		t.Errorf("applyEvent(conversation state) returned cmd %v, want nil early return", cmd)
	}
	if m.syncDebounceSeq != seqBefore {
		t.Errorf("syncDebounceSeq = %d, want %d: conversation state ran the shared tail", m.syncDebounceSeq, seqBefore)
	}
}

// applyConversationStateEpochEvent applies a conversation state event stamped with epoch.
func applyConversationStateEpochEvent(t *testing.T, m *Model, state string, held bool, pending int, budget bool, epoch uint64) {
	t.Helper()
	event := output.NewConversationStateEvent(state, held, pending, budget)
	payload := event.Payload.(output.ConversationStateEvent)
	payload.Epoch = epoch
	event.Payload = payload
	m.applyEvent(event)
}

// epochController is a testController that reports the live conversation
// driver's epoch.
type epochController struct {
	*testController
	epoch uint64
}

func (c *epochController) ConversationEpoch() uint64 { return c.epoch }

// The production controller reports the live epoch, so the stale filter applies
// to real sessions.
var _ conversationEpochController = (*interactive.Session)(nil)

func TestConversationStateEpochFiltering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		controller  interactive.Controller
		eventEpoch  uint64
		wantApplied bool
	}{
		{name: "stale epoch dropped", controller: &epochController{testController: &testController{}, epoch: 2}, eventEpoch: 1},
		{name: "live epoch applied", controller: &epochController{testController: &testController{}, epoch: 2}, eventEpoch: 2, wantApplied: true},
		{name: "unstamped event applied", controller: &epochController{testController: &testController{}, epoch: 2}, wantApplied: true},
		{name: "controller without epochs applied", controller: &testController{}, eventEpoch: 1, wantApplied: true},
		{name: "no controller applied", eventEpoch: 1, wantApplied: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m.controller = tt.controller
			applyConversationStateEpochEvent(t, m, conversationStateWaiting, true, 2, false, tt.eventEpoch)
			if m.convStateSeen != tt.wantApplied {
				t.Fatalf("convStateSeen = %v, want %v", m.convStateSeen, tt.wantApplied)
			}
			if !tt.wantApplied {
				if m.convState != (output.ConversationStateEvent{}) || m.activity.label != "" {
					t.Fatalf("stale state reached the UI: state=%+v label=%q", m.convState, m.activity.label)
				}
				return
			}
			if m.convState.State != conversationStateWaiting || !m.convState.Held || m.convState.Pending != 2 {
				t.Fatalf("convState = %+v, want waiting held with 2 pending", m.convState)
			}
			if !strings.Contains(m.activity.label, "2 results waiting") {
				t.Fatalf("activity label = %q, want the held waiting label", m.activity.label)
			}
		})
	}
}

func TestStaleEpochStateCannotRestoreClearedUI(t *testing.T) {
	t.Parallel()
	ctrl := &epochController{testController: &testController{}, epoch: 4}
	m := newModel(Config{}, nil)
	m.controller = ctrl
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	applyConversationStateEpochEvent(t, m, conversationStateWaiting, true, 1, false, 4)
	if !m.heldWaitingWithoutDelegations() {
		t.Fatal("setup: live held waiting state was not applied")
	}

	m.input.SetValue("/clear")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := ctrl.countByType(interactive.ClearConversation{}); got != 1 {
		t.Fatalf("clear actions = %d, want 1", got)
	}
	if m.convStateSeen || m.convState != (output.ConversationStateEvent{}) {
		t.Fatalf("conversation state after clear = %+v seen=%v, want reset", m.convState, m.convStateSeen)
	}

	// The retired driver's state event reaches the UI after the clear.
	applyConversationStateEpochEvent(t, m, conversationStateWaiting, true, 1, false, 3)
	if m.convStateSeen || m.convState != (output.ConversationStateEvent{}) {
		t.Fatalf("stale state after clear = %+v seen=%v, want ignored", m.convState, m.convStateSeen)
	}
	if m.activity.label != "" {
		t.Fatalf("activity label after stale state = %q, want empty", m.activity.label)
	}
}

func TestConversationStateWaitingLabels(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		held    bool
		budget  bool
		pending int
	}{
		{name: "waiting", pending: 3},
		{name: "held", held: true, pending: 4},
		{name: "budget exhausted", budget: true, pending: 5},
	}
	seen := map[string]bool{}
	for _, tt := range tests {
		m := newModel(Config{}, nil)
		applyConversationStateUnstampedEvent(t, m, "waiting", tt.held, tt.pending, tt.budget)
		label := m.activity.label
		if label == "" || !strings.Contains(label, string(rune('0'+tt.pending))) {
			t.Errorf("%s: label %q does not carry the pending count", tt.name, label)
		}
		if seen[label] {
			t.Errorf("%s: label %q duplicates another state's label", tt.name, label)
		}
		seen[label] = true
		if tt.held || tt.budget {
			if m.activity.busy() {
				t.Errorf("%s: held/budget label must not spin", tt.name)
			}
		} else if !m.activity.busy() {
			t.Errorf("%s: ordinary waiting label must spin", tt.name)
		}
	}
}

func TestConversationWaitingSpinnerRestoresAfterRunTerminalEvents(t *testing.T) {
	t.Parallel()
	for _, event := range []output.Event{
		output.NewRunFinishedEvent(1, "complete", "", "", nil),
		output.NewStopReasonEvent(1, "cancelled", nil),
	} {
		m := newModel(Config{}, nil)
		applyConversationStateUnstampedEvent(t, m, conversationStateWaiting, false, 2, false)
		m.activity = m.activity.static("stopped", "")
		m.applyEvent(event)
		if !m.activity.busy() || m.activity.label != conversationWaitingLabel(m.convState) {
			t.Errorf("after %s: activity = %+v, want restored conversation spinner", event.Type, m.activity)
		}
	}
}

func TestConversationWaitingKeepsInputChromeIdle(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	applyConversationStateUnstampedEvent(t, m, conversationStateWaiting, false, 1, false)
	if m.status.streaming {
		t.Fatal("status.streaming = true while only waiting on sub-agents")
	}
	if got, want := m.input.Placeholder, "ask steiner — / for commands, @ for files"; got != want {
		t.Fatalf("placeholder = %q, want %q", got, want)
	}
}

func TestConversationStateLeavingWaitingClearsLabel(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	applyConversationStateUnstampedEvent(t, m, "waiting", false, 2, false)
	if m.activity.label == "" {
		t.Fatal("waiting did not set a label")
	}
	applyConversationStateUnstampedEvent(t, m, "idle", false, 0, false)
	if m.activity.busy() {
		t.Error("activity still spinning after idle")
	}
	if m.activity.label != "" {
		t.Errorf("label after idle = %q, want empty", m.activity.label)
	}
}

func TestChildAPIResponseDoesNotChangeParentActivity(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	applyConversationStateUnstampedEvent(t, m, "waiting", false, 1, false)
	want := m.activity
	m.applyEvent(output.WithAgentScope(output.NewAPIResponseEvent(nil, nil, "stop", nil), "child-1"))
	m.applyEvent(output.WithAgentScope(output.NewAPIResponseEvent(nil, nil, "stop", nil), "child-1"))
	if m.activity.label != want.label || m.activity.detail != want.detail || m.activity.spinning != want.spinning {
		t.Errorf("activity = %+v, want unchanged %+v", m.activity, want)
	}
}

func TestQueuedDelegationOpensModalOnEsc(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m.applyEvent(output.NewDelegationQueuedEvent(callOcc("call-1", "agent-1"), "explore", "look around"))
	if !m.content.HasActiveDelegations() {
		t.Fatal("queued delegation is not counted as active")
	}
	rows := m.content.ActiveDelegateRows()
	if len(rows) != 1 || rows[0].agentID != "agent-1" || !rows[0].queued {
		t.Fatalf("rows = %+v, want one queued agent-1 row", rows)
	}
	if !m.sessionBusy() {
		t.Error("queued delegation must make the session busy")
	}
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.delegateCancelModal.IsOpen() {
		t.Fatal("Esc did not open the delegate cancel modal for a queued segment")
	}

	m.applyEvent(output.NewDelegationStartedEvent(callOcc("call-1", "agent-1"), "look around", "", "explore"))
	rows = m.content.ActiveDelegateRows()
	if len(rows) != 1 || rows[0].queued {
		t.Fatalf("rows after start = %+v, want one non-queued row", rows)
	}
	segments := 0
	for _, seg := range m.content.segments {
		if seg.kind == segmentDelegation || seg.kind == segmentDelegationGroup {
			segments++
		}
	}
	if segments != 1 {
		t.Errorf("delegation segments = %d, want 1 (started must bind the queued segment)", segments)
	}
}

func TestDelegationStallMarking(t *testing.T) {
	saved := timeNow
	defer func() { timeNow = saved }()
	now := time.Unix(1_800_000_000, 0)
	timeNow = func() time.Time { return now }

	m := newModel(Config{}, nil)
	m.applyEvent(output.NewDelegationStartedEvent(callOcc("call-1", "agent-1"), "task", "", "explore"))
	stalled := func() int { return m.content.ActiveDelegateRows()[0].stalledMin }

	now = now.Add(delegationStallThreshold - time.Second)
	if got := stalled(); got != 0 {
		t.Errorf("stalledMin just under threshold = %d, want 0", got)
	}
	now = now.Add(time.Second)
	if got := stalled(); got != 5 {
		t.Errorf("stalledMin at threshold = %d, want 5", got)
	}
	now = now.Add(2 * time.Minute)
	if got := stalled(); got != 7 {
		t.Errorf("stalledMin = %d, want 7", got)
	}
	m.applyEvent(output.WithAgentScope(output.NewAPIResponseEvent(nil, nil, "stop", nil), "agent-1"))
	if got := stalled(); got != 0 {
		t.Errorf("stalledMin after child activity = %d, want 0", got)
	}
}

func TestParentCancelledStopFinalisesDelegationsOnlyInSyncMode(t *testing.T) {
	t.Parallel()
	cancelled := output.NewStopReasonEvent(1, "cancelled", nil)
	tests := []struct {
		name       string
		async      bool
		scoped     bool
		wantActive bool
	}{
		{name: "sync parent cancel finalises", wantActive: false},
		{name: "async parent cancel keeps delegations", async: true, wantActive: true},
		{name: "scoped cancel never finalises", scoped: true, wantActive: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			if tt.async {
				applyConversationStateUnstampedEvent(t, m, "generating", false, 1, false)
			}
			m.applyEvent(output.NewDelegationStartedEvent(callOcc("call-1", "agent-1"), "task", "", "explore"))
			ev := cancelled
			if tt.scoped {
				ev = output.WithAgentScope(ev, "other-agent")
			}
			m.applyEvent(ev)
			if got := m.content.HasActiveDelegations(); got != tt.wantActive {
				t.Errorf("HasActiveDelegations = %v, want %v", got, tt.wantActive)
			}
			if tt.wantActive {
				m.applyEvent(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{DelegationOccurrence: callOcc("call-1", "agent-1"), Status: "completed"}))
				if m.content.HasActiveDelegations() {
					t.Error("the delegation's own complete event must still finish it")
				}
			}
		})
	}
}

func TestInterruptedFilterKeepsAsyncDelegateEventsFlowing(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	applyConversationStateUnstampedEvent(t, m, "generating", false, 1, false)
	m.applyEvent(output.NewDelegationStartedEvent(callOcc("call-1", "agent-1"), "task", "", "explore"))
	m.interruptPending = true
	m.applyEvent(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{DelegationOccurrence: callOcc("call-1", "agent-1"), Status: "completed"}))
	if m.content.HasActiveDelegations() {
		t.Error("delegate completion was swallowed by the interrupt filter")
	}
	applyConversationStateUnstampedEvent(t, m, "waiting", true, 1, false)
	if !m.convState.Held {
		t.Error("conversation state was swallowed by the interrupt filter")
	}
}

func TestCompactGuardUsesDriverState(t *testing.T) {
	t.Parallel()
	tests := []struct {
		state       string
		wantRefused bool
	}{
		{state: "waiting"},
		{state: "generating", wantRefused: true},
	}
	for _, tt := range tests {
		t.Run(tt.state, func(t *testing.T) {
			t.Parallel()
			ctrl := &testController{}
			m := newModel(Config{}, nil)
			m.controller = ctrl
			m.applyEvent(output.NewDelegationStartedEvent(callOcc("call-1", "agent-1"), "task", "", "explore"))
			applyConversationStateUnstampedEvent(t, m, tt.state, false, 1, false)
			m.executeCompactAction(inputAction{})
			ctrl.mu.Lock()
			triggered := 0
			for _, a := range ctrl.actions {
				if _, ok := a.(interactive.TriggerManualCompaction); ok {
					triggered++
				}
			}
			ctrl.mu.Unlock()
			if refused := triggered == 0; refused != tt.wantRefused {
				t.Errorf("compact refused = %v, want %v", refused, tt.wantRefused)
			}
		})
	}
}

func TestSessionMutationsRefusedWhileResultsPending(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	applyConversationStateUnstampedEvent(t, m, "waiting", true, 2, false)
	if !m.sessionBusy() {
		t.Error("sessionBusy = false while results are pending")
	}
	applyConversationStateUnstampedEvent(t, m, "idle", false, 0, false)
	if m.sessionBusy() {
		t.Error("sessionBusy = true when the driver is idle")
	}
}
