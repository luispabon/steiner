package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestApplyEventScopedWorktreeDisposal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		event output.Event
		want  string
	}{
		{
			name:  "unscoped discarded",
			event: output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("child-1", true, ""), "child-1"),
			want:  "worktree discarded for child-1",
		},
		{
			name:  "unscoped discard failed",
			event: output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("child-1", false, "prune failed"), "child-1"),
			want:  "worktree discard failed for child-1: prune failed",
		},
		{
			name:  "unscoped nothing to discard",
			event: output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("child-1", false, ""), "child-1"),
			want:  "no worktree to discard for child-1",
		},
		{
			name:  "code discarded",
			event: output.WithAgentTypeScope(output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("child-2", true, ""), "child-2"), "code"),
			want:  "code worktree discarded for child-2",
		},
		{
			name:  "documentor discarded",
			event: output.WithAgentTypeScope(output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("doc-1", true, ""), "doc-1"), "documentor"),
			want:  "documentor worktree discarded for doc-1",
		},
		{
			name:  "documentor nothing to discard",
			event: output.WithAgentTypeScope(output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("doc-1", false, ""), "doc-1"), "documentor"),
			want:  "no documentor worktree to discard for doc-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			_ = m.applyEvent(tc.event)

			if len(m.content.segments) != 1 {
				t.Fatalf("segments count = %d, want 1", len(m.content.segments))
			}
			seg := m.content.segments[0]
			if seg.kind != segmentStatus {
				t.Fatalf("segment kind = %v, want segmentStatus", seg.kind)
			}
			if seg.text != tc.want {
				t.Errorf("segment text = %q, want %q", seg.text, tc.want)
			}
		})
	}
}

func TestApplyEventScopedWorktreeDisposalAfterDelegateFinished(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	_ = m.applyEvent(output.NewDelegationStartedEvent(agentOcc("child-1"), "inspect docs", "", ""))
	_ = m.applyEvent(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{DelegationOccurrence: agentOcc("child-1"), Status: "complete"}))
	if len(m.content.activeDelegations) != 0 {
		t.Fatal("active delegation remains after completion")
	}

	_ = m.applyEvent(output.WithAgentScope(output.NewDelegationWorktreeDisposalEvent("child-1", true, ""), "child-1"))

	matches := 0
	for _, seg := range m.content.segments {
		if seg.kind == segmentStatus && seg.text == "worktree discarded for child-1" {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("disposal status lines = %d, want 1", matches)
	}
}

func TestApplyEventOneshotFinishedClearsState(t *testing.T) {
	t.Parallel()
	q := agent.NewSteerQueue()
	q.Add(agent.SteerMessage{Text: "test"})

	m := &Model{
		oneshotRunning: true,
		oneshotPhase:   "plan",
		steers:         q,
	}
	m.status.oneshotPhase = "plan"
	m.sidebar.oneshotPhase = "plan"

	event := output.NewOneshotFinishedEvent("run-x", nil)
	_ = m.applyEvent(event)

	if m.oneshotRunning {
		t.Error("oneshotRunning = true, want false")
	}
	if m.oneshotPhase != "" {
		t.Errorf("oneshotPhase = %q, want empty", m.oneshotPhase)
	}
	if got := q.Len(); got != 1 {
		t.Errorf("steer queue len = %d, want 1 (OneshotFinished must not touch the queue)", got)
	}
	if m.status.oneshotPhase != "" {
		t.Errorf("status.oneshotPhase = %q, want empty", m.status.oneshotPhase)
	}
	if m.sidebar.oneshotPhase != "" {
		t.Errorf("sidebar.oneshotPhase = %q, want empty", m.sidebar.oneshotPhase)
	}
}

func TestOneshotFinishedRestoresOrdinaryModelAfterPhase(t *testing.T) {
	m := newModel(Config{Model: "ordinary", CurrentModelAlias: "ordinary", ModelNames: []string{"ordinary", "phase"}}, nil)
	m.oneshotRunning = true
	m.applyModelSelection("phase", "")
	if m.primaryModel != "phase" {
		t.Fatalf("phase model = %q, want phase", m.primaryModel)
	}
	_ = m.applyEvent(output.NewOneshotFinishedEvent("run-x", nil))
	if m.primaryModel != "ordinary" || m.currentModelAlias != "ordinary" {
		t.Fatalf("model after oneshot finish = (%q, %q), want ordinary", m.primaryModel, m.currentModelAlias)
	}
}

func TestOneshotKeepsPendingVisionChangeUntilFinished(t *testing.T) {
	m := newModel(Config{Model: "small", CurrentModelAlias: "small", ModelNames: []string{"small", "large"}}, nil)
	m.oneshotRunning = true
	m.commitModelSwitch("large", nil)
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("setup: pendingVisionChangeDuringTurn = false, want latched")
	}

	m.applyEvent(output.NewRunFinishedEvent(1, "complete", "", "", nil))
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("RunFinishedEvent cleared the image latch during a oneshot run")
	}
	if !m.oneshotRunning {
		t.Fatal("RunFinishedEvent ended the oneshot run")
	}
	if got := m.ordinaryModelAlias; got != "large" {
		t.Fatalf("ordinaryModelAlias after RunFinishedEvent = %q, want large", got)
	}

	m.applyEvent(output.NewStopReasonEvent(1, "complete", nil))
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("StopReasonEvent cleared the image latch during a oneshot run")
	}

	m.applyEvent(output.NewOneshotFinishedEvent("run-x", nil))
	if m.pendingVisionChangeDuringTurn {
		t.Fatal("OneshotFinishedEvent did not clear the image latch")
	}
}

func TestApplyEventPromotesQueuedStandaloneApprovalPill(t *testing.T) {
	t.Parallel()
	first := &approvalPillData{tool: "bash", approvalRequest: approvalRequest{mode: "prompt", preview: `{"command":"pwd"}`}}
	second := &approvalPillData{tool: "read", approvalRequest: approvalRequest{mode: "prompt", preview: `{"path":"note.txt"}`}}
	m := newModel(Config{}, nil)
	m.content.segments = []contentSegment{
		{kind: segmentApprovalPill, approvalData: first},
		{kind: segmentApprovalPill, approvalData: second},
	}

	first.resolved = true
	if !m.promoteNextApproval(promoteApprovalOptions{}) {
		t.Fatal("promoteNextApproval() = false, want true")
	}
	if second.resolved {
		t.Fatal("queued approval = resolved, want unresolved")
	}
	if !m.approval.active || m.approval.tool != second.tool {
		t.Fatalf("active approval = %#v, want queued %q", m.approval, second.tool)
	}
	if m.status.mode != "approval" {
		t.Fatalf("status.mode = %q, want approval", m.status.mode)
	}
}

// TestPendingApprovalInSegmentSkipsNilSegmentData pins the nil guards: a
// segment kind without its matching payload carries no pending request and
// must not panic.
func TestPendingApprovalInSegmentSkipsNilSegmentData(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		seg  contentSegment
	}{
		{name: "tool call group with nil data", seg: contentSegment{kind: segmentToolCallGroup}},
		{name: "tool call group with no entries", seg: contentSegment{kind: segmentToolCallGroup, toolGroupData: &toolCallGroupSegment{}}},
		{name: "tool call with nil data", seg: contentSegment{kind: segmentToolCall}},
		{name: "approval pill with nil data", seg: contentSegment{kind: segmentApprovalPill}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, ok := pendingApprovalInSegment(&tc.seg, ""); ok {
				t.Errorf("pendingApprovalInSegment(%s) ok = true, want false", tc.name)
			}
		})
	}
}

func TestApplyEventConfigWarningAppendsWithoutTouchingSandbox(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
	}
	m.sidebar.sandboxStatus = "unavailable"
	m.status.sandboxStatus = "unavailable"

	_ = m.applyEvent(output.NewConfigWarningEvent("project_context.max_tokens is deprecated"))

	if m.sidebar.sandboxStatus != "unavailable" {
		t.Errorf("sidebar.sandboxStatus = %q, want %q", m.sidebar.sandboxStatus, "unavailable")
	}
	if m.status.sandboxStatus != "unavailable" {
		t.Errorf("status.sandboxStatus = %q, want %q", m.status.sandboxStatus, "unavailable")
	}
	if len(m.content.segments) != 1 {
		t.Fatalf("segments count = %d, want 1", len(m.content.segments))
	}
	seg := m.content.segments[0]
	if !strings.Contains(seg.text, "max_tokens is deprecated") {
		t.Errorf("segment text = %q, want config warning text", seg.text)
	}
}

func TestApplyEventSkillTruncatedAppendsWarning(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		styles: styles,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
	}

	_ = m.applyEvent(output.NewSkillTruncatedEvent("docs", 2048, 1024))

	if len(m.content.segments) != 1 {
		t.Fatalf("segments count = %d, want 1", len(m.content.segments))
	}
	seg := m.content.segments[0]
	for _, want := range []string{"docs", "2048", "1024"} {
		if !strings.Contains(seg.text, want) {
			t.Errorf("segment text = %q, want it to contain %q", seg.text, want)
		}
	}
}

func TestApplyEventSkillStateAppendsStatus(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)

	_ = m.applyEvent(output.NewSkillStateEvent("docs", output.SkillStateDisabled))

	var found bool
	for _, seg := range m.content.segments {
		if seg.kind == segmentStatus && seg.text == "skill docs disabled" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no status segment %q; segments=%v", "skill docs disabled", m.content.segments)
	}
}

func TestConfigureModelStateSeedsConfigWarnings(t *testing.T) {
	t.Parallel()
	m := newModel(Config{ConfigWarnings: []string{"project_context.max_tokens is deprecated"}}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

	var found bool
	for _, seg := range m.content.segments {
		if strings.Contains(seg.text, "max_tokens is deprecated") {
			found = true
		}
	}
	if !found {
		t.Fatalf("content segments = %+v, want a seeded config warning line", m.content.segments)
	}
}

func TestApplyEventModeChangedUpdatesStateAndTranscript(t *testing.T) {
	t.Parallel()
	m := &Model{
		mode: "build",
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
		},
	}

	event := output.NewModeChangedEvent("plan")
	_ = m.applyEvent(event)

	if m.mode != "plan" {
		t.Errorf("mode = %q, want %q", m.mode, "plan")
	}
	if m.sidebar.execMode != "plan" {
		t.Errorf("sidebar.execMode = %q, want %q", m.sidebar.execMode, "plan")
	}
	if m.status.execMode != "plan" {
		t.Errorf("status.execMode = %q, want %q", m.status.execMode, "plan")
	}

	if len(m.content.segments) != 1 {
		t.Fatalf("segments count = %d, want 1", len(m.content.segments))
	}
	seg := m.content.segments[0]
	if seg.kind != segmentStatus {
		t.Fatalf("segment kind = %v, want segmentStatus", seg.kind)
	}
	if seg.text != "mode → plan" {
		t.Errorf("segment text = %q, want %q", seg.text, "mode → plan")
	}
}

func TestApplyEventOrchestrationLevelChangedUpdatesStateAndTranscript(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		subAgentsEnabled bool
		initialSidebar   string
		wantSidebar      string
	}{
		{
			name:             "sub-agents enabled updates sidebar",
			subAgentsEnabled: true,
			initialSidebar:   "standard",
			wantSidebar:      "low",
		},
		{
			name:             "sub-agents disabled leaves sidebar unchanged",
			subAgentsEnabled: false,
			initialSidebar:   "",
			wantSidebar:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := &Model{
				subAgentsEnabled: tt.subAgentsEnabled,
				content: contentBuffer{
					segments:      make([]contentSegment, 0),
					collapseState: make(map[int]bool),
				},
			}
			m.sidebar.orchestrationLevel = tt.initialSidebar

			event := output.NewOrchestrationLevelChangedEvent("low")
			_ = m.applyEvent(event)

			if m.orchestrationLevel != config.OrchestrationLevelLow {
				t.Errorf("orchestrationLevel = %q, want %q", m.orchestrationLevel, config.OrchestrationLevelLow)
			}
			if m.sidebar.orchestrationLevel != tt.wantSidebar {
				t.Errorf("sidebar.orchestrationLevel = %q, want %q", m.sidebar.orchestrationLevel, tt.wantSidebar)
			}

			if len(m.content.segments) != 1 {
				t.Fatalf("segments count = %d, want 1", len(m.content.segments))
			}
			seg := m.content.segments[0]
			if seg.kind != segmentStatus {
				t.Fatalf("segment kind = %v, want segmentStatus", seg.kind)
			}
			if seg.text != "orchestration → low" {
				t.Errorf("segment text = %q, want %q", seg.text, "orchestration → low")
			}
		})
	}
}

func TestApplyEventContextCompactionFinishedRefreshesBudget(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

	m.sidebar.promptUsed = 9000
	m.sidebar.budgetUsed = 9000
	m.sidebar.contextBudget = 10000

	event := output.Event{
		Type: output.EventTypeContextDiagnostics,
		Payload: output.ContextCompactionEvent{
			Severity:        "done",
			PromptTokens:    1200,
			RawPromptTokens: 1800,
			ContextTokens:   10000,
			TotalTokens:     1200,
			ContextWindow:   10000,
			Status:          "ok",
		},
	}
	_ = m.applyEvent(event)

	if m.sidebar.promptUsed != 1800 {
		t.Errorf("sidebar.promptUsed = %d, want 1800", m.sidebar.promptUsed)
	}
	if m.sidebar.budgetUsed != 1200 {
		t.Errorf("sidebar.budgetUsed = %d, want 1200", m.sidebar.budgetUsed)
	}
	if m.sidebar.contextBudget != 10000 {
		t.Errorf("sidebar.contextBudget = %d, want 10000", m.sidebar.contextBudget)
	}
}

func TestApplyEventContextBudgetSynchronizesFooterAndPreservesItForByteDiagnostics(t *testing.T) {
	t.Parallel()
	m := newModel(Config{
		Model:         "gpt-test",
		ModelContexts: map[string]int{"gpt-test": 4096},
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

	_ = m.applyEvent(output.NewContextTokenBudgetEvent("conversation", 1, 120, 240, 4096, 3, 70, 32, 180, "ok", false))
	if m.sidebar.promptUsed != 240 || m.sidebar.budgetUsed != 180 || m.sidebar.contextBudget != 4096 {
		t.Fatalf("sidebar occupancy = %d/%d/%d, want 240/180/4096", m.sidebar.promptUsed, m.sidebar.budgetUsed, m.sidebar.contextBudget)
	}
	if m.status.promptUsed != 240 || m.status.contextBudget != 4096 {
		t.Fatalf("status occupancy = %d/%d, want 240/4096", m.status.promptUsed, m.status.contextBudget)
	}

	_ = m.applyEvent(output.NewContextTokenBudgetEvent("conversation", 1, 110, 260, 4096, 3, 70, 32, 180, "ok", false))
	if m.sidebar.promptUsed != 260 || m.status.promptUsed != 260 {
		t.Fatalf("occupancy after calibrated decline = %d/%d, want 260/260", m.sidebar.promptUsed, m.status.promptUsed)
	}

	_ = m.applyEvent(output.NewContextBudgetEvent("project_context", 2, 2000, 2000, true))
	if m.sidebar.promptUsed != 260 || m.sidebar.budgetUsed != 180 || m.sidebar.contextBudget != 4096 {
		t.Fatalf("sidebar occupancy after byte diagnostic = %d/%d/%d, want 260/180/4096", m.sidebar.promptUsed, m.sidebar.budgetUsed, m.sidebar.contextBudget)
	}
	if m.status.promptUsed != 260 || m.status.contextBudget != 4096 {
		t.Fatalf("status occupancy after byte diagnostic = %d/%d, want 260/4096", m.status.promptUsed, m.status.contextBudget)
	}
	if m.sidebar.currentTurn != 2 {
		t.Fatalf("sidebar.currentTurn = %d, want 2 after byte diagnostic", m.sidebar.currentTurn)
	}
}

func TestApplyEventMCPStatusRefreshesSnapshotAndWarnsOnce(t *testing.T) {
	t.Parallel()
	m := newModel(Config{MCPEnabled: true}, nil)

	// Async connect: startup snapshot shows every server connecting.
	connecting := output.NewMCPStatusEvent(true, map[string]output.MCPServerState{
		"srv-a": {State: "connecting", Transport: "stdio"},
		"srv-b": {State: "connecting", Transport: "stdio"},
	}, nil)
	_ = m.applyEvent(connecting)
	if m.sidebar.mcpTotal != 2 || m.sidebar.mcpConnected != 0 || m.sidebar.mcpFailed {
		t.Fatalf("sidebar mcp = %d/%d failed=%t, want 0/2 not failed", m.sidebar.mcpConnected, m.sidebar.mcpTotal, m.sidebar.mcpFailed)
	}

	// srv-a connects, srv-b fails: one warning line, sorted snapshot.
	failed := output.NewMCPStatusEvent(true, map[string]output.MCPServerState{
		"srv-a": {State: "connected", Transport: "stdio", Tools: []output.MCPAdvertisedTool{{Name: "echo", Outcome: "registered"}}},
		"srv-b": {State: "failed", Transport: "stdio", Error: "boom"},
	}, nil)
	_ = m.applyEvent(failed)
	if m.sidebar.mcpTotal != 2 || m.sidebar.mcpConnected != 1 || !m.sidebar.mcpFailed {
		t.Fatalf("sidebar mcp = %d/%d failed=%t, want 1/2 failed", m.sidebar.mcpConnected, m.sidebar.mcpTotal, m.sidebar.mcpFailed)
	}
	if len(m.mcpServers) != 2 || m.mcpServers[0].Name != "srv-a" || m.mcpServers[1].Name != "srv-b" {
		t.Fatalf("mcpServers = %+v, want sorted srv-a, srv-b", m.mcpServers)
	}
	if len(m.content.segments) != 1 {
		t.Fatalf("warning segments = %d, want 1", len(m.content.segments))
	}
	if got := m.content.segments[0].text; !strings.Contains(got, `MCP server "srv-b" failed to connect: boom`) {
		t.Fatalf("warning text = %q, want failure line", got)
	}

	// The same failure on the next event must not warn again.
	_ = m.applyEvent(failed)
	if len(m.content.segments) != 1 {
		t.Fatalf("warning segments = %d after repeat event, want still 1", len(m.content.segments))
	}

	// srv-b recovers to connected: the warned flag clears, so a later failure
	// (post-reconnect) warns again.
	recovered := output.NewMCPStatusEvent(true, map[string]output.MCPServerState{
		"srv-a": {State: "connected", Transport: "stdio", Tools: []output.MCPAdvertisedTool{{Name: "echo", Outcome: "registered"}}},
		"srv-b": {State: "connected", Transport: "stdio", Tools: []output.MCPAdvertisedTool{{Name: "echo", Outcome: "registered"}}},
	}, nil)
	_ = m.applyEvent(recovered)
	if m.sidebar.mcpConnected != 2 || m.sidebar.mcpFailed {
		t.Fatalf("sidebar mcp = %d/%d failed=%t, want 2/2 not failed", m.sidebar.mcpConnected, m.sidebar.mcpTotal, m.sidebar.mcpFailed)
	}
	_ = m.applyEvent(failed)
	// The post-recovery failure matches the adjacent warning, so it collapses
	// into that notice (count 2) instead of adding a second segment.
	if len(m.content.segments) != 1 || m.content.segments[0].noticeCount != 2 {
		t.Fatalf("warning segments = %#v after post-recovery failure, want one notice with count 2", m.content.segments)
	}
}

func TestApplyEventMCPStatusRefreshesOrigins(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)

	event := output.NewMCPStatusEvent(false, nil, map[string]output.MCPToolOrigin{
		"mcp__srv_a__echo": {Server: "srv-a", Tool: "echo"},
	})
	_ = m.applyEvent(event)

	if m.mcpEnabled {
		t.Fatal("mcpEnabled = true, want false")
	}
	origin, ok := m.mcpToolOrigins["mcp__srv_a__echo"]
	if !ok || origin.Server != "srv-a" || origin.Tool != "echo" {
		t.Fatalf("mcpToolOrigins = %+v, want srv-a/echo entry", m.mcpToolOrigins)
	}
	// When origins arrive (post-arm full snapshot), both m.mcpToolOrigins and
	// m.content.mcpToolOrigins are refreshed so transcript attribution catches up.
	contentOrigin, ok := m.content.mcpToolOrigins["mcp__srv_a__echo"]
	if !ok || contentOrigin.Server != "srv-a" || contentOrigin.Tool != "echo" {
		t.Fatalf("content.mcpToolOrigins = %v, want srv-a/echo entry", m.content.mcpToolOrigins)
	}
}

func TestApplyEventMCPStatusPreservesOriginsOnEmptySnapshot(t *testing.T) {
	t.Parallel()
	m := newModel(Config{
		MCPToolOrigins: map[string]MCPToolOrigin{
			"mcp__srv_a__echo": {Server: "srv-a", Tool: "echo"},
		},
	}, nil)
	m.content.mcpToolOrigins = m.mcpToolOrigins

	// Pre-arm states-only snapshot has no origins.
	event := output.NewMCPStatusEvent(true, map[string]output.MCPServerState{
		"srv-a": {State: "connecting"},
	}, nil)
	_ = m.applyEvent(event)

	// Both m.mcpToolOrigins and m.content.mcpToolOrigins should preserve the
	// startup snapshot when the payload carries no origins.
	origin, ok := m.mcpToolOrigins["mcp__srv_a__echo"]
	if !ok || origin.Server != "srv-a" || origin.Tool != "echo" {
		t.Fatalf("mcpToolOrigins = %v, want preserved", m.mcpToolOrigins)
	}
	contentOrigin, ok := m.content.mcpToolOrigins["mcp__srv_a__echo"]
	if !ok || contentOrigin.Server != "srv-a" || contentOrigin.Tool != "echo" {
		t.Fatalf("content.mcpToolOrigins = %v, want preserved", m.content.mcpToolOrigins)
	}
}

func TestRandomAccentResolves(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	msg := setAccentMsg{preset: "random"}
	next, _ := m.handleSetAccentMsg(msg)
	m = next.(*Model)

	if got := m.accentPreset; got != "random" {
		t.Errorf("accentPreset = %q, want random (persisted)", got)
	}

	resolved := resolveAccentPreset("random", func(_ int) int { return 0 })
	if resolved == "" {
		t.Fatal("resolveAccentPreset(random) returned empty, want valid hex")
	}

	isValid := false
	for _, hex := range theme.AccentPresets {
		if resolved == hex {
			isValid = true
			break
		}
	}
	if !isValid {
		t.Errorf("resolved accent %q not found in AccentPresets", resolved)
	}
}

func TestAdvisorFlagResetOnInterruptedRunCompletion(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m.content.showThinking = true

	// Advisor starts (interrupt not pending yet).
	_ = m.applyEvent(output.NewAdvisorStartedEvent("advisor-model", 1, 1, "", nil))
	if m.content.activeAdvisorSegment == 0 {
		t.Fatal("activeAdvisorSegment = 0 after AdvisorStarted, want > 0")
	}

	// User interrupts (e.g., presses ESC) — now interruptPending is true.
	m.interruptPending = true

	// AdvisorComplete arrives while interruptPending is true.
	// Before the fix, this would be suppressed.
	// After the fix, it should NOT be suppressed and should reset the flag.
	_ = m.applyEvent(output.NewAdvisorCompleteEvent(output.AdvisorCompleteParams{Model: "advisor-model", UseNumber: 1, MaxUses: 1, Note: "some note"}))

	// AdvisorComplete should have cleared the flag via appendAdvisorEvent → handleAdvisorComplete.
	if m.content.activeAdvisorSegment != 0 {
		t.Fatalf("activeAdvisorSegment = %d after AdvisorComplete, want 0 (should be cleared by handler)", m.content.activeAdvisorSegment)
	}

	// Simulate the run finishing: emit RunFinishedEvent which calls resetTopLevelTerminalState.
	// This is extra protection — even if the flag were somehow stale, resetTopLevelTerminalState would clear it.
	_ = m.applyEvent(output.NewRunFinishedEvent(0, "complete", "done", "", nil))
	if m.content.activeAdvisorSegment != 0 {
		t.Fatalf("activeAdvisorSegment = %d after RunFinishedEvent, want 0 (reset on run finish)", m.content.activeAdvisorSegment)
	}

	// Now emit a primary-model thinking chunk and verify it does NOT land in
	// the advisor box (which should have been closed).
	_ = m.applyEvent(output.NewThinkingChunkEventWithSource(0, "primary thinking", output.ChunkSourceAssistant))

	// The advisor box (if it exists) should have no new entries.
	for i := 0; i < len(m.content.segments); i++ {
		if m.content.segments[i].kind == segmentDelegation && m.content.segments[i].delegData != nil && m.content.segments[i].delegData.isAdvisor {
			if len(m.content.segments[i].delegData.entries) != 0 {
				t.Fatalf("advisor box has entries = %d, want 0 (primary thinking should not route to advisor)", len(m.content.segments[i].delegData.entries))
			}
		}
	}

	// Verify a thinking segment was created for the primary thinking.
	foundThinking := false
	for _, seg := range m.content.segments {
		if seg.kind == segmentThinkingBlock {
			foundThinking = true
			break
		}
	}
	if !foundThinking {
		t.Fatal("thinking segment not found (primary thinking should create normal segment)")
	}
}

func TestAdvisorPendingInvestigationsSurvivesInterrupt(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m.interruptPending = true

	event := output.NewAdvisorPendingInvestigationsEvent([]string{"explore abc123"})
	if m.shouldSuppressInterruptedRunEvent(event) {
		t.Fatal("pending-investigations event suppressed while an interrupt is pending")
	}
	_ = m.applyEvent(event)

	for _, seg := range m.content.segments {
		if seg.kind == segmentDelegation && seg.delegData != nil && seg.delegData.status == "pending_investigations" {
			return
		}
	}
	t.Fatalf("pending-investigations warning card missing from %d segments", len(m.content.segments))
}

func TestApplyEventModelWaitingStateOmitsModelDetail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		event output.Event
	}{
		{name: "model call started", event: output.NewModelCallStartedEvent(1, "gpt-test", 2)},
		{name: "api request", event: output.NewAPIRequestEvent("gpt-test", nil, nil, nil, nil, prompt.ModelTokenBudget{}, 0, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			_ = m.applyEvent(tc.event)
			if m.activity.label != "waiting" {
				t.Errorf("activity.label = %q, want %q", m.activity.label, "waiting")
			}
			if m.activity.detail != "" {
				t.Errorf("activity.detail = %q, want empty", m.activity.detail)
			}
			if !m.activity.spinning {
				t.Error("activity.spinning = false, want true")
			}
		})
	}
}

func TestApplyEventSteerReceivedAppendsAttachedImages(t *testing.T) {
	t.Parallel()
	t.Run("with images appends attachment segment", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		m.sidebar.workingDir = "/home/user/project"
		m.sidebar.homeDir = "/home/user"

		_ = m.applyEvent(output.NewSteerReceivedEvent("describe this", []output.ImageBlock{{
			ID:        "img-1",
			FilePath:  "/home/user/project/shot.png",
			MediaType: "image/png",
			Width:     100,
			Height:    50,
			SizeBytes: 2048,
		}}))

		var userText string
		var attached *imagesAttachedData
		for i := range m.content.segments {
			switch seg := m.content.segments[i]; seg.kind {
			case segmentUserMarkdown:
				userText = seg.text
			case segmentImagesAttached:
				attached = seg.imagesAttachedData
			}
		}
		if userText != "describe this" {
			t.Errorf("user segment text = %q, want %q", userText, "describe this")
		}
		if attached == nil || len(attached.rows) != 1 {
			t.Fatalf("images attached data = %+v, want one row", attached)
		}
	})
	t.Run("without images appends only the user segment", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)

		_ = m.applyEvent(output.NewSteerReceivedEvent("plain steer", nil))

		var userText string
		var attached int
		for i := range m.content.segments {
			switch seg := m.content.segments[i]; seg.kind {
			case segmentUserMarkdown:
				userText = seg.text
			case segmentImagesAttached:
				attached++
			}
		}
		if userText != "plain steer" {
			t.Errorf("user segment text = %q, want %q", userText, "plain steer")
		}
		if attached != 0 {
			t.Errorf("images attached segments = %d, want 0", attached)
		}
	})
}
