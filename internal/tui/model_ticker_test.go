package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/output"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestNeedsTickingReturnsTrueWhenMCPConnecting(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		sidebar: sidebarState{
			mcpConnecting: true,
			styles:        styles,
		},
		content: contentBuffer{styles: styles},
	}
	if !m.needsTicking() {
		t.Errorf("needsTicking() = false, want true when mcpConnecting is true")
	}
}

func TestNeedsTickingReturnsFalseWhenMCPSettled(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		sidebar: sidebarState{
			mcpConnecting: false,
			styles:        styles,
		},
		content: contentBuffer{styles: styles},
	}
	if m.needsTicking() {
		t.Errorf("needsTicking() = true, want false when mcpConnecting is false and no other tick conditions")
	}
}

func TestNeedsTickingReturnsTrueForActiveRegularToolCall(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	td := &toolCallSegment{active: true, callID: "call-1"}
	m := &Model{
		styles: styles,
		content: contentBuffer{
			styles:          styles,
			activeToolCalls: map[string]toolCallLocator{"call-1": {seg: 0, td: td}},
		},
	}
	if !m.needsTicking() {
		t.Fatal("needsTicking() = false, want true for active regular tool call")
	}
}

func TestHandleTickMsgAdvancesSidebarTickCountWhenMCPConnecting(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := Model{
		styles: styles,
		sidebar: sidebarState{
			mcpConnecting: true,
			tickCount:     0,
			styles:        styles,
		},
		content: contentBuffer{styles: styles, tickCount: 0},
	}

	msg := tickMsg{}
	updated, _ := m.Update(msg)
	m2 := updated.(*Model)

	// After tick, sidebar tickCount should be advanced
	if m2.sidebar.tickCount != 1 {
		t.Errorf("sidebar.tickCount = %d, want 1 after tick", m2.sidebar.tickCount)
	}

	// needsTicking should still be true while mcpConnecting
	if !m2.needsTicking() {
		t.Errorf("needsTicking() = false, want true when mcpConnecting is still true")
	}
}

func TestConversationWaitingTickerLifecycleThroughEvents(t *testing.T) {
	t.Parallel()
	m := newActivityTestModel(t)
	m.ticking = false

	updated, cmd := m.Update(runtimeEventMsg{Event: output.NewConversationStateEvent(conversationStateWaiting, false, 1, false)})
	m = updated.(*Model)
	if cmd == nil || !m.ticking {
		t.Fatal("waiting event did not start ticker")
	}
	waitingRow := stripANSI(m.renderActivityRow(m.contentWidth()))
	if spinner := stripANSI(m.activity.spinner.View()); !strings.Contains(waitingRow, spinner) {
		t.Fatalf("waiting activity row %q lacks MiniDot spinner %q", waitingRow, spinner)
	}
	before := m.activity.spinner.View()

	updated, cmd = m.Update(tickMsg{})
	m = updated.(*Model)
	if cmd == nil || !m.ticking {
		t.Fatal("tick during conversation wait did not schedule another tick")
	}
	if after := m.activity.spinner.View(); after == before {
		t.Fatalf("conversation spinner frame = %q after event-driven tick, want it to advance", after)
	}

	updated, _ = m.Update(runtimeEventMsg{Event: output.NewConversationStateEvent(conversationStateIdle, false, 0, false)})
	m = updated.(*Model)
	updated, cmd = m.Update(tickMsg{})
	m = updated.(*Model)
	if cmd != nil || m.ticking {
		t.Fatalf("idle tick ticker = (cmd %v, ticking %v), want stopped", cmd != nil, m.ticking)
	}

	for _, tt := range []struct {
		name   string
		held   bool
		budget bool
	}{
		{name: "held", held: true},
		{name: "budget", budget: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newActivityTestModel(t)
			m.ticking = false
			updated, _ := m.Update(runtimeEventMsg{Event: output.NewConversationStateEvent(conversationStateWaiting, tt.held, 1, tt.budget)})
			m = updated.(*Model)
			updated, cmd := m.Update(tickMsg{})
			m = updated.(*Model)
			if cmd != nil || m.ticking || m.activity.busy() {
				t.Fatalf("%s wait unexpectedly spins: cmd=%v ticking=%v activity=%+v", tt.name, cmd != nil, m.ticking, m.activity)
			}
			if got := stripANSI(m.renderActivityRow(m.contentWidth())); !strings.Contains(got, m.activity.label) {
				t.Fatalf("%s activity row = %q, want static label %q", tt.name, got, m.activity.label)
			}
		})
	}
}

func TestHandleTickMsgAdvancesRegularToolSpinnerAndStopsAfterFinish(t *testing.T) {
	originalNanoNow := nanoNow
	now := int64(70_000_000_000)
	nanoNow = func() int64 { return now }
	defer func() { nanoNow = originalNanoNow }()

	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles:  styles,
		ticking: true,
		content: contentBuffer{styles: styles},
		sidebar: sidebarState{styles: styles},
	}
	m.content.AppendEvent(output.NewToolCallStartedEvent(1, "read", "call-1", map[string]any{"path": "main.go"}))
	loc := m.content.activeToolCalls["call-1"]
	if loc.td == nil {
		t.Fatal("active regular tool call missing")
	}

	m.handleTickMsg(tickMsg{})
	if loc.td.spinnerFrame != 1 {
		t.Fatalf("spinnerFrame = %d after model tick, want 1", loc.td.spinnerFrame)
	}
	if !m.needsTicking() {
		t.Fatal("needsTicking() = false while regular tool call is active")
	}

	now += 100_000_000
	m.content.AppendEvent(output.NewToolCallFinishedEvent(1, "read", "call-1", "done", nil))
	m.handleTickMsg(tickMsg{})
	if m.needsTicking() {
		t.Fatal("needsTicking() = true after final regular tool call finished")
	}
	if m.ticking {
		t.Fatal("ticking = true after final regular tool call finished")
	}
}

// TestHandleTickMsgAdvancesCompactionSpinner proves a tick drives the spinner
// of an in-progress compaction banner.
func TestHandleTickMsgAdvancesCompactionSpinner(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles:  styles,
		content: contentBuffer{styles: styles},
		sidebar: sidebarState{styles: styles},
	}
	cd := &compactionBannerData{label: "Compacting", startTime: 1}
	m.content.segments = []contentSegment{{kind: segmentCompactionBanner, compactionData: cd}}
	if !m.content.HasActiveCompactions() {
		t.Fatal("setup: compaction banner is not active")
	}

	m.handleTickMsg(tickMsg{})
	if want := 1 % len(spinnerFrames); cd.spinnerFrame != want {
		t.Fatalf("compaction spinnerFrame = %d after tick, want %d", cd.spinnerFrame, want)
	}
}

func TestNeedsTickingStopsAfterParentDelegationCancellation(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{content: contentBuffer{styles: styles}}
	m.content.AppendEvent(output.NewDelegationStartedEvent(agentOcc("child-1"), "first task", "", ""))
	m.content.AppendEvent(output.NewDelegationStartedEvent(agentOcc("child-2"), "second task", "", ""))

	if !m.needsTicking() {
		t.Fatal("needsTicking() = false while delegations are active")
	}
	m.content.AppendEvent(output.NewStopReasonEvent(1, "cancelled", nil))
	if m.needsTicking() {
		t.Fatal("needsTicking() = true after parent delegation cancellation")
	}
}

func TestSessionTickIntervalIsOneSecond(t *testing.T) {
	t.Parallel()
	if sessionTickInterval != time.Second {
		t.Errorf("sessionTickInterval = %v, want 1s cadence", sessionTickInterval)
	}
}

func TestSyncSidebarComputesRuntimeSeconds(t *testing.T) {
	t.Parallel()
	m := &Model{sidebar: sidebarState{styles: testStyles(theme.AccentAmber)}}
	m.startSessionClock(time.Now().Add(-(67*time.Minute + 30*time.Second)))

	m.syncSidebar()

	if !m.sidebar.runtimeActive {
		t.Fatal("sidebar.runtimeActive = false, want true")
	}
	if m.sidebar.runtimeElapsedSec < 4050 {
		t.Errorf("sidebar.runtimeElapsedSec = %d, want at least 4050", m.sidebar.runtimeElapsedSec)
	}
	if m.sidebar.runtimeElapsedSec > 4080 {
		t.Errorf("sidebar.runtimeElapsedSec = %d, want at most 4080", m.sidebar.runtimeElapsedSec)
	}
	if m.sidebar.startedLocal == "" {
		t.Error("sidebar.startedLocal is empty, want the session start timestamp")
	}
}

func TestSessionTickArmsAndStopsBySessionStart(t *testing.T) {
	t.Parallel()

	// With a session start, a sessionTickMsg re-arms the session timer.
	active := &Model{}
	active.startSessionClock(time.Now())
	updated, cmd := active.Update(sessionTickMsg{gen: active.sessionTickGen})
	if cmd == nil {
		t.Fatal("Update(sessionTickMsg{}) with sessionStartedAt set returned nil cmd, want an arming sessionTickCmd")
	}
	if got := updated.(*Model).sidebar.runtimeActive; !got {
		t.Errorf("sidebar.runtimeActive = false after tick, want true")
	}

	// After a reset (sessionStartedAt nil), the tick stops chaining.
	idle := &Model{}
	updated, cmd = idle.Update(sessionTickMsg{gen: idle.sessionTickGen})
	if cmd != nil {
		t.Errorf("Update(sessionTickMsg{}) with sessionStartedAt nil returned non-nil cmd, want nil to stop the timer")
	}
	if got := updated.(*Model).sidebar.runtimeActive; got {
		t.Errorf("sidebar.runtimeActive = true after reset, want false")
	}
}
func TestSyncSidebarResetsAndDetectsMCPConnecting(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		mcpServers: []MCPServerStatus{
			{Name: "server1", State: "connecting"},
			{Name: "server2", State: "connected"},
		},
		sidebar: sidebarState{styles: styles},
	}
	m.syncSidebar()

	if !m.sidebar.mcpConnecting {
		t.Errorf("sidebar.mcpConnecting = false, want true when a server is connecting")
	}
	if m.sidebar.mcpTotal != 2 {
		t.Errorf("sidebar.mcpTotal = %d, want 2", m.sidebar.mcpTotal)
	}
	if m.sidebar.mcpConnected != 1 {
		t.Errorf("sidebar.mcpConnected = %d, want 1", m.sidebar.mcpConnected)
	}
}

func TestSyncSidebarDetectsReconnecting(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		mcpServers: []MCPServerStatus{
			{Name: "server1", State: "reconnecting"},
		},
		sidebar: sidebarState{styles: styles},
	}
	m.syncSidebar()

	if !m.sidebar.mcpConnecting {
		t.Errorf("sidebar.mcpConnecting = false, want true when a server is reconnecting")
	}
}

func TestSyncSidebarClearsMCPConnectingWhenSettled(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		mcpServers: []MCPServerStatus{
			{Name: "server1", State: "connected"},
		},
		sidebar: sidebarState{mcpConnecting: true, styles: styles},
	}
	m.syncSidebar()

	if m.sidebar.mcpConnecting {
		t.Errorf("sidebar.mcpConnecting = true, want false when all servers are settled")
	}
}

func TestSyncSidebarExcludesDisabledServers(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		mcpServers: []MCPServerStatus{
			{Name: "server1", State: "disabled"},
			{Name: "server2", State: "connecting"},
		},
		sidebar: sidebarState{styles: styles},
	}
	m.syncSidebar()

	if m.sidebar.mcpTotal != 1 {
		t.Errorf("sidebar.mcpTotal = %d, want 1 (disabled excluded)", m.sidebar.mcpTotal)
	}
	if !m.sidebar.mcpConnecting {
		t.Errorf("sidebar.mcpConnecting = false, want true (connecting server included)")
	}
}

func TestNewModelHasTickingTrue(t *testing.T) {
	t.Parallel()
	m := newModel(Config{Model: "test"}, nil)
	if !m.ticking {
		t.Errorf("newModel() ticking = false, want true")
	}
}

func TestUsageRefreshTickerLifecycle(t *testing.T) {
	t.Parallel()
	m := newUsageTestModel(newUsageTestService(&usageTestFetcher{}), 0)
	_ = m.openUsageOverlay()
	m.ticking = false

	updated, cmd := m.Update(tickMsg{})
	m = updated.(*Model)
	if cmd == nil || !m.ticking {
		t.Fatal("tick during an open overlay refresh did not schedule another tick")
	}

	m.usageOverlay.inFlight = 0
	updated, cmd = m.Update(tickMsg{})
	m = updated.(*Model)
	if cmd != nil || m.ticking {
		t.Fatalf("tick after the overlay refresh settled = (cmd %v, ticking %v), want stopped", cmd != nil, m.ticking)
	}
}

func TestUsageOverlayOpenStartsIdleTicker(t *testing.T) {
	t.Parallel()
	m := newUsageTestModel(newUsageTestService(&usageTestFetcher{}), 0)
	m.ticking = false

	updated, cmd := m.Update(usageCtrlO())
	m = updated.(*Model)
	if !m.usageOverlay.IsOpen() {
		t.Fatal("ctrl+o did not open the overlay")
	}
	if cmd == nil || !m.ticking {
		t.Fatalf("opening the overlay with a refresh = (cmd %v, ticking %v), want ticker started", cmd != nil, m.ticking)
	}
}

func TestUsageOverlayRKeyStartsIdleTicker(t *testing.T) {
	t.Parallel()
	m := newUsageTestModel(newUsageTestService(&usageTestFetcher{}), 0)
	_ = m.openUsageOverlay()
	m.ticking = false

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	m = updated.(*Model)
	if cmd == nil || !m.ticking {
		t.Fatalf("r refresh with an idle ticker = (cmd %v, ticking %v), want ticker started", cmd != nil, m.ticking)
	}
}

func TestUsageOverlayCloseDoesNotStartTicker(t *testing.T) {
	t.Parallel()
	for _, key := range []tea.KeyPressMsg{usageCtrlO(), {Code: tea.KeyEsc}} {
		m := newUsageTestModel(newUsageTestService(&usageTestFetcher{}), 0)
		_ = m.openUsageOverlay()
		m.ticking = false

		updated, _ := m.Update(key)
		m = updated.(*Model)
		if m.usageOverlay.IsOpen() || m.ticking {
			t.Errorf("closing the overlay during a refresh: open %v, ticking %v, want closed and not ticking", m.usageOverlay.IsOpen(), m.ticking)
		}
	}
}

func TestEnsureTickingReturnsNilWhenTickingAlreadyTrue(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles:  styles,
		ticking: true,
		sidebar: sidebarState{styles: styles},
		content: contentBuffer{styles: styles},
	}
	cmd := m.ensureTicking()
	if cmd != nil {
		t.Errorf("ensureTicking() returned %v, want nil when ticking already true", cmd)
	}
}
