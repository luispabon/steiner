package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/usagestats"
)

type blockedWorkflowHandoffController struct {
	testController
	entered   chan struct{}
	release   chan struct{}
	waitFalse bool
}

func (c *blockedWorkflowHandoffController) WaitRuns(ctx context.Context) bool {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	select {
	case <-c.release:
		return !c.waitFalse
	case <-ctx.Done():
		return false
	}
}

func (c *blockedWorkflowHandoffController) SettleWorkflowHandoff(ctx context.Context, launch interactive.WorkflowHandoffLaunch) error {
	if !c.WaitRuns(ctx) {
		err := ctx.Err()
		if err == nil {
			err = errors.New("run waiter refused to settle")
		}
		return &interactive.WorkflowHandoffError{Stage: interactive.WorkflowHandoffStageWait, Err: err}
	}
	return c.testController.SettleWorkflowHandoff(ctx, launch)
}

type oneshotRefusingWorkflowHandoffController struct {
	testController
}

func (c *oneshotRefusingWorkflowHandoffController) SettleWorkflowHandoff(context.Context, interactive.WorkflowHandoffLaunch) error {
	return &interactive.WorkflowHandoffError{
		Stage: interactive.WorkflowHandoffStageValidate,
		Err:   errors.New("cannot hand off while oneshot is active"),
	}
}

type warningWorkflowHandoffController struct {
	testController
	settleErr error
}

func (c *warningWorkflowHandoffController) SettleWorkflowHandoff(context.Context, interactive.WorkflowHandoffLaunch) error {
	return c.settleErr
}

func workflowHandoffConfig() config.Config {
	return config.Config{Providers: map[string]config.ProviderConfig{"local": {}}, Models: config.ModelsConfig{Definitions: map[string]config.ModelConfig{
		"current": {Provider: "local", ID: "current"}, "selected": {Provider: "local", ID: "selected"},
	}}}
}

func handoffAcceptedModel(t *testing.T, ctrl interactive.Controller, modelAlias string) *Model {
	t.Helper()
	return handoffAcceptedModelFor(t, ctrl, modelAlias, "")
}

func handoffAcceptedModelFor(t *testing.T, ctrl interactive.Controller, modelAlias, submission string) *Model {
	t.Helper()
	m := newModel(Config{Model: "current", Controller: ctrl, ModelNames: []string{"current", "selected"}, SkillNames: []string{"review"}}, nil)
	m.content.AppendLine("old transcript")
	m.workflowHandoff = openWorkflowHandoffModal(80, 24, output.WorkflowHandoffEvent{Next: "review", Target: "plans/step", Submission: submission}, interactive.WorkflowHandoffModelSelection{ModelAlias: modelAlias})
	next, _ := m.acceptWorkflowHandoff()
	return next.(*Model)
}

func settleMessage(t *testing.T, m *Model) *Model {
	t.Helper()
	cmd := m.applyEvent(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	if cmd == nil {
		t.Fatal("handoff stop returned no settlement command")
	}
	return updateModel(t, m, cmd())
}

func startBlockedWorkflowHandoffSettlement(t *testing.T, m *Model, ctrl *blockedWorkflowHandoffController) <-chan tea.Msg {
	t.Helper()
	waitCmd := m.applyEvent(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	if waitCmd == nil {
		t.Fatal("handoff stop returned no settlement command")
	}
	result := make(chan tea.Msg, 1)
	go func() { result <- waitCmd() }()
	<-ctrl.entered
	return result
}

func TestWorkflowHandoffWaitsBeforeClearAndLaunch(t *testing.T) {
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	m.recorder = newUsageRecorder(t, nil)
	m.recorder.Record(usagestats.Observation{Source: usagestats.SourceParent, PromptTokens: 7})
	m.convState = output.ConversationStateEvent{State: "generating"}
	m.convStateSeen = true
	m.convLabelShown = true
	if got := m.content.String(m.viewport.Width()); !strings.Contains(got, "old transcript") || m.pendingWorkflowHandoffLaunch == nil {
		t.Fatal("accept cleared transcript or lost pending launch")
	}
	if !m.sessionBusy() {
		t.Fatal("sessionBusy = false while handoff waits")
	}
	if len(ctrl.rotateSessionActions()) != 0 {
		t.Fatal("accept rotated session")
	}
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewToolCallFinishedEvent(1, "workflow_handoff", "call", "", nil)})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{Turn: 1, ToolCalls: 1})})
	if !strings.Contains(m.content.String(m.viewport.Width()), "old transcript") {
		t.Fatal("late finish events cleared transcript before settlement")
	}
	if ctrl.countSubmitPrompt() != 0 {
		t.Fatal("prompt submitted while waiting")
	}
	close(ctrl.release)
	m = updateModel(t, m, <-waitResult)
	if strings.Contains(m.content.String(m.viewport.Width()), "old transcript") {
		t.Fatal("old transcript remained after clear")
	}
	if ctrl.countSubmitPrompt() != 1 || ctrl.countByType(interactive.ClearConversation{}) != 1 || len(ctrl.rotateSessionActions()) != 0 {
		t.Fatalf("prompt=%d clear=%d rotates=%d", ctrl.countSubmitPrompt(), ctrl.countByType(interactive.ClearConversation{}), len(ctrl.rotateSessionActions()))
	}
	if m.recorder.SessionReport().Requests != 0 || m.convStateSeen || m.convLabelShown || m.convState.State != "" {
		t.Fatal("successful settlement left recorder or conversation labels stale")
	}
	if got := ctrl.settleCallsSnapshot(); len(got) != 1 {
		t.Fatalf("settlement calls = %#v, want one", got)
	}
}

func TestWorkflowHandoffDefersEventsUntilOutcomeApplied(t *testing.T) {
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)

	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(2, "first new-turn ", output.ChunkSourceAssistant)})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(2, "second new-turn", output.ChunkSourceAssistant)})
	before := stripANSI(m.content.String(m.viewport.Width()))
	if !strings.Contains(before, "old transcript") {
		t.Fatalf("content while waiting = %q, want old transcript", before)
	}
	if strings.Contains(before, "first new-turn") || strings.Contains(before, "second new-turn") {
		t.Fatalf("content while waiting = %q, want new-turn events deferred", before)
	}
	if m.pendingWorkflowHandoffLaunch == nil {
		t.Fatal("pending launch cleared while events were deferred")
	}

	close(ctrl.release)
	m = updateModel(t, m, <-waitResult)
	got := stripANSI(m.content.String(m.viewport.Width()))
	if strings.Contains(got, "old transcript") {
		t.Fatalf("content after settlement = %q, want old transcript cleared", got)
	}
	promptIdx := strings.Index(got, "/review plans/step")
	firstIdx := strings.Index(got, "first new-turn")
	secondIdx := strings.Index(got, "second new-turn")
	if promptIdx < 0 || firstIdx < 0 || secondIdx < 0 {
		t.Fatalf("content after settlement = %q, want prompt and deferred events", got)
	}
	if promptIdx > firstIdx || firstIdx > secondIdx {
		t.Fatalf("content after settlement = %q, want prompt then deferred events in order", got)
	}
	if !m.enabledSkills["review"] || m.input.Value() != "" {
		t.Fatalf("post-settlement UI: enabledSkills=%v input=%q", m.enabledSkills, m.input.Value())
	}
}

func TestWorkflowHandoffStaleAndDuplicateSettlementIgnored(t *testing.T) {
	t.Parallel()
	ctrl := &testController{config: workflowHandoffConfig()}
	m := handoffAcceptedModel(t, ctrl, "")
	old := m.pendingWorkflowHandoffLaunch
	m = settleMessage(t, m)
	if _, secondCancel := m.acceptWorkflowHandoff(); secondCancel != nil {
		t.Fatal("new acceptance returned unexpected command")
	}
	current := m.pendingWorkflowHandoffLaunch
	_, _ = m.handleWorkflowHandoffSettled(workflowHandoffSettledMsg{launch: old})
	if m.pendingWorkflowHandoffLaunch != current {
		t.Fatal("stale settlement consumed newer launch")
	}
	_, _ = m.handleWorkflowHandoffSettled(workflowHandoffSettledMsg{launch: &workflowHandoffLaunch{}})
	if m.pendingWorkflowHandoffLaunch != current || ctrl.countByType(interactive.ClearConversation{}) != 1 || ctrl.countSubmitPrompt() != 1 {
		t.Fatal("stale settlement consumed current launch")
	}
	m = settleMessage(t, m)
	if ctrl.countByType(interactive.ClearConversation{}) != 2 || ctrl.countSubmitPrompt() != 2 {
		t.Fatal("second valid handoff did not clear and launch once")
	}
	_, _ = m.handleWorkflowHandoffSettled(workflowHandoffSettledMsg{launch: current})
	if ctrl.countByType(interactive.ClearConversation{}) != 2 || ctrl.countSubmitPrompt() != 2 {
		t.Fatal("duplicate settlement repeated clear or launch")
	}
	if got := ctrl.settleCallsSnapshot(); len(got) != 2 {
		t.Fatalf("settlement calls = %d, want 2", len(got))
	}
}

func TestWorkflowHandoffWaitRefusalDoesNotLaunch(t *testing.T) {
	t.Parallel()
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{}), waitFalse: true}
	m := handoffAcceptedModel(t, ctrl, "")
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
	close(ctrl.release)
	m = updateModel(t, m, <-waitResult)
	if ctrl.countSubmitPrompt() != 0 || ctrl.countByType(interactive.ClearConversation{}) != 0 || m.pendingWorkflowHandoffLaunch != nil {
		t.Fatal("WaitRuns refusal cleared or launched")
	}
	if !strings.Contains(m.content.String(m.viewport.Width()), "run waiter refused to settle") {
		t.Fatal("wait refusal not visible")
	}
	if m.input.Value() != "/review plans/step" {
		t.Fatalf("composer = %q", m.input.Value())
	}
}

func TestWorkflowHandoffOneshotRefusalDoesNotClear(t *testing.T) {
	t.Parallel()
	ctrl := &oneshotRefusingWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}}
	m := handoffAcceptedModel(t, ctrl, "selected")
	m.oneshotRunning = true
	m = settleMessage(t, m)
	if ctrl.countByType(interactive.ClearConversation{}) != 0 || len(ctrl.switchModelActions()) != 0 || ctrl.countSubmitPrompt() != 0 || !strings.Contains(m.content.String(m.viewport.Width()), "oneshot is active") {
		t.Fatal("oneshot handoff refusal cleared, switched, launched, or omitted error")
	}
	if !strings.Contains(m.content.String(m.viewport.Width()), "old transcript") || m.input.Value() != "/review plans/step" {
		t.Fatalf("oneshot refusal did not preserve transcript and composer: input=%q", m.input.Value())
	}
}

func TestWorkflowHandoffClearRefusalPreservesState(t *testing.T) {
	ctrl := &testController{config: workflowHandoffConfig(), clearConversationErr: errors.New("clear refused")}
	m := handoffAcceptedModel(t, ctrl, "")
	m.fileHistory = []string{"recent"}
	m.imageMarkers = []imageMarker{{label: "[img]"}}
	m.recorder = newUsageRecorder(t, nil)
	m.recorder.Record(usagestats.Observation{Source: usagestats.SourceParent, PromptTokens: 10})
	m = settleMessage(t, m)
	if !strings.Contains(m.content.String(m.viewport.Width()), "old transcript") || m.fileHistory[0] != "recent" || len(m.imageMarkers) != 1 || m.recorder.SessionReport().Requests != 1 {
		t.Fatal("refused clear changed preserved state")
	}
	if !strings.Contains(m.content.String(m.viewport.Width()), "clear refused") {
		t.Fatal("clear refusal not visible")
	}
	if m.input.Value() != "/review plans/step" || ctrl.countSubmitPrompt() != 0 || ctrl.countByType(interactive.ClearConversation{}) != 1 {
		t.Fatalf("clear refusal state: composer=%q prompts=%d clears=%d content=%q", m.input.Value(), ctrl.countSubmitPrompt(), ctrl.countByType(interactive.ClearConversation{}), m.content.String(m.viewport.Width()))
	}
}

func TestWorkflowHandoffMissingSettlementCapabilityRefusesBeforeAccept(t *testing.T) {
	t.Parallel()
	ctrl := &clearTransactionController{}
	m := newModel(Config{Controller: ctrl}, nil)
	m.workflowHandoff = openWorkflowHandoffModal(80, 24, output.WorkflowHandoffEvent{Next: "review"}, interactive.WorkflowHandoffModelSelection{})
	m.acceptWorkflowHandoff()
	if !m.workflowHandoff.IsOpen() || ctrl.calls != 0 || !strings.Contains(m.content.String(m.viewport.Width()), "settlement-capable controller") {
		t.Fatalf("missing capability refusal: modal=%v calls=%d content=%q", m.workflowHandoff.IsOpen(), ctrl.calls, m.content.String(m.viewport.Width()))
	}
}

func TestWorkflowHandoffInvalidModelDoesNotClear(t *testing.T) {
	t.Parallel()
	ctrl := &testController{config: workflowHandoffConfig()}
	m := settleMessage(t, handoffAcceptedModel(t, ctrl, "missing-model"))
	if ctrl.countByType(interactive.ClearConversation{}) != 0 || len(ctrl.switchModelActions()) != 0 || ctrl.countSubmitPrompt() != 0 || m.primaryModel != "current" || !strings.Contains(m.content.String(m.viewport.Width()), "invalid selected handoff model") {
		t.Fatalf("invalid-model outcome: clears=%d switches=%v prompts=%d model=%s content=%q", ctrl.countByType(interactive.ClearConversation{}), ctrl.switchModelActions(), ctrl.countSubmitPrompt(), m.primaryModel, m.content.String(m.viewport.Width()))
	}
	if !strings.Contains(m.content.String(m.viewport.Width()), "old transcript") || m.input.Value() != "/review plans/step" {
		t.Fatalf("invalid model did not preserve transcript and restore composer: input=%q", m.input.Value())
	}
	if got := ctrl.settleCallsSnapshot(); len(got) != 1 {
		t.Fatalf("settlement calls = %#v, want one", got)
	}
}

func TestWorkflowHandoffUnexpectedSwitchFailureReportsPartialClear(t *testing.T) {
	t.Parallel()
	ctrl := &testController{config: workflowHandoffConfig(), switchModelErr: errors.New("switch rejected")}
	m := handoffAcceptedModel(t, ctrl, "selected")
	m.input.SetValue("old draft")
	m = settleMessage(t, m)
	if ctrl.countByType(interactive.ClearConversation{}) != 1 || len(ctrl.switchModelActions()) != 1 || ctrl.countSubmitPrompt() != 0 || m.primaryModel != "current" || !strings.Contains(m.content.String(m.viewport.Width()), "conversation was cleared") {
		t.Fatalf("switch-failure outcome: clears=%d switches=%v prompts=%d model=%s content=%q", ctrl.countByType(interactive.ClearConversation{}), ctrl.switchModelActions(), ctrl.countSubmitPrompt(), m.primaryModel, m.content.String(m.viewport.Width()))
	}
	got := m.content.String(m.viewport.Width())
	if strings.Contains(got, "old transcript") {
		t.Fatalf("cleared outcome kept the transcript: %q", got)
	}
	if strings.Contains(got, "/review plans/step") {
		t.Fatalf("failed switch rendered the prompt as submitted: %q", got)
	}
	if m.input.Value() != "/review plans/step" {
		t.Fatalf("composer = %q, want the restored handoff draft", m.input.Value())
	}
	if m.rootTurnActive || m.sessionStartedAt != nil {
		t.Fatalf("cleared outcome left turn state active: rootTurnActive=%v sessionStartedAt=%v", m.rootTurnActive, m.sessionStartedAt)
	}
}

func TestWorkflowHandoffLaunchFailureAfterClearResetsUI(t *testing.T) {
	t.Parallel()
	ctrl := &testController{config: workflowHandoffConfig(), err: errors.New("launch rejected")}
	m := handoffAcceptedModelFor(t, ctrl, "", "do the next thing")
	m.input.SetValue("old draft")
	m = settleMessage(t, m)
	got := m.content.String(m.viewport.Width())
	if strings.Contains(got, "old transcript") || m.input.Value() != "do the next thing" || !strings.Contains(got, "launch rejected") {
		t.Fatalf("launch failure after clear: input=%q content=%q", m.input.Value(), got)
	}
	if strings.Contains(got, "do the next thing") {
		t.Fatalf("failed launch rendered as submitted prompt: %q", got)
	}
	if m.rootTurnActive || m.sessionStartedAt != nil {
		t.Fatalf("launch failure left turn state active: rootTurnActive=%v sessionStartedAt=%v", m.rootTurnActive, m.sessionStartedAt)
	}
	if ctrl.countByType(interactive.ClearConversation{}) != 1 {
		t.Fatalf("clear count = %d, want one", ctrl.countByType(interactive.ClearConversation{}))
	}
}

func TestWorkflowHandoffLaunchWarningAppliesAcceptedLaunch(t *testing.T) {
	t.Parallel()
	warnErr := &interactive.SkillInvocationQueuedError{Err: errors.New("load skill review: missing")}
	cases := []struct {
		name              string
		modelAlias        string
		warning           *interactive.WorkflowHandoffLaunchWarning
		wantModel         string
		wantOldTranscript bool
	}{
		{
			name:       "cleared with model switch",
			modelAlias: "selected",
			warning: &interactive.WorkflowHandoffLaunchWarning{
				Cleared: true, ModelSwitched: true, Err: warnErr,
			},
			wantModel: "selected",
		},
		{
			name:       "cleared without model switch",
			modelAlias: "",
			warning: &interactive.WorkflowHandoffLaunchWarning{
				Cleared: true, ModelSwitched: false, Err: warnErr,
			},
			wantModel: "current",
		},
		{
			name:       "metadata without clear keeps transcript and model",
			modelAlias: "selected",
			warning: &interactive.WorkflowHandoffLaunchWarning{
				Cleared: false, ModelSwitched: false, Err: warnErr,
			},
			wantModel:         "current",
			wantOldTranscript: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &warningWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, settleErr: tc.warning}
			m := handoffAcceptedModel(t, ctrl, tc.modelAlias)
			m.input.SetValue("old draft")
			m = settleMessage(t, m)

			got := stripANSI(m.content.String(m.viewport.Width()))
			if strings.Contains(got, "old transcript") != tc.wantOldTranscript {
				t.Fatalf("content = %q, want old transcript kept=%v", got, tc.wantOldTranscript)
			}
			if !strings.Contains(got, "workflow handoff launch accepted with warnings") || !strings.Contains(got, "load skill review: missing") {
				t.Fatalf("content = %q, want the accepted launch warning", got)
			}
			if !strings.Contains(got, "/review plans/step") {
				t.Fatalf("content = %q, want the accepted prompt presented", got)
			}
			if !m.enabledSkills["review"] {
				t.Fatalf("enabled skills = %v, want review selected", m.enabledSkills)
			}
			if m.input.Value() != "" {
				t.Fatalf("composer = %q, want no restored draft after an accepted warning", m.input.Value())
			}
			if m.primaryModel != tc.wantModel {
				t.Fatalf("primaryModel = %q, want %q", m.primaryModel, tc.wantModel)
			}
			if !m.rootTurnActive || m.sessionStartedAt == nil {
				t.Fatalf("accepted warning did not begin the launch turn: rootTurnActive=%v sessionStartedAt=%v", m.rootTurnActive, m.sessionStartedAt)
			}
		})
	}
}

func TestWorkflowHandoffCancellationInvalidatesWait(t *testing.T) {
	for _, name := range []string{"interrupt", "exit", "bridge", "error stop"} {
		t.Run(name, func(t *testing.T) {
			ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
			m := handoffAcceptedModel(t, ctrl, "")
			waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
			switch name {
			case "interrupt":
				m.executeInterruptAction()
			case "exit":
				m.doExit()
			case "bridge":
				m.handleBridgeClosedMsg(bridgeClosedMsg{})
			case "error stop":
				m.applyEvent(output.NewStopReasonEvent(2, "error", errors.New("driver error")))
			}
			var settled tea.Msg
			select {
			case settled = <-waitResult:
			case <-time.After(time.Second):
				t.Fatal("cancel did not unblock WaitRuns")
			}
			if m.pendingWorkflowHandoffLaunch == nil || !m.pendingWorkflowHandoffLaunch.cancelled || ctrl.countSubmitPrompt() != 0 || ctrl.countByType(interactive.ClearConversation{}) != 0 {
				t.Fatal("cancelled handoff dropped its launch identity or mutated session")
			}
			m = updateModel(t, m, settled)
			if m.pendingWorkflowHandoffLaunch != nil || ctrl.countSubmitPrompt() != 0 || ctrl.countByType(interactive.ClearConversation{}) != 0 {
				t.Fatal("cancelled settlement left launch pending or mutated session")
			}
		})
	}
}

// clearThenBlockWorkflowHandoffController commits the clear, then blocks until
// the settlement context is cancelled and reports the post-clear launch stage
// the way Session.SettleWorkflowHandoff does.
type clearThenBlockWorkflowHandoffController struct {
	testController
	cleared chan struct{}
}

func (c *clearThenBlockWorkflowHandoffController) SettleWorkflowHandoff(ctx context.Context, _ interactive.WorkflowHandoffLaunch) error {
	if err := c.Handle(ctx, interactive.ClearConversation{}); err != nil {
		return &interactive.WorkflowHandoffError{Stage: interactive.WorkflowHandoffStageClear, Err: err}
	}
	close(c.cleared)
	<-ctx.Done()
	return &interactive.WorkflowHandoffError{Stage: interactive.WorkflowHandoffStageLaunch, Cleared: true, Err: ctx.Err()}
}

func awaitSettledMsg(t *testing.T, result <-chan tea.Msg) tea.Msg {
	t.Helper()
	select {
	case msg := <-result:
		return msg
	case <-time.After(time.Second):
		t.Fatal("cancel did not unblock the settlement")
	}
	return nil
}

func TestWorkflowHandoffCancelBeforeClearKeepsTranscript(t *testing.T) {
	t.Parallel()
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
	m.executeInterruptAction()
	m = updateModel(t, m, awaitSettledMsg(t, waitResult))
	if got := stripANSI(m.content.String(m.viewport.Width())); !strings.Contains(got, "old transcript") {
		t.Fatalf("content = %q, want old transcript kept when cancel wins before clear", got)
	}
	if ctrl.countByType(interactive.ClearConversation{}) != 0 || ctrl.countSubmitPrompt() != 0 {
		t.Fatal("cancel before clear still cleared or launched")
	}
	if m.pendingWorkflowHandoffLaunch != nil || m.input.Value() != "" {
		t.Fatalf("pending launch=%v composer=%q, want settled with no restored draft", m.pendingWorkflowHandoffLaunch != nil, m.input.Value())
	}
}

func TestWorkflowHandoffCancelAfterClearReconcilesUI(t *testing.T) {
	t.Parallel()
	ctrl := &clearThenBlockWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, cleared: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitCmd := m.applyEvent(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	if waitCmd == nil {
		t.Fatal("handoff stop returned no settlement command")
	}
	result := make(chan tea.Msg, 1)
	go func() { result <- waitCmd() }()
	select {
	case <-ctrl.cleared:
	case <-time.After(time.Second):
		t.Fatal("settlement did not clear the conversation")
	}
	m.executeInterruptAction()
	m = updateModel(t, m, awaitSettledMsg(t, result))
	if got := stripANSI(m.content.String(m.viewport.Width())); strings.Contains(got, "old transcript") || strings.Contains(got, "/review plans/step") {
		t.Fatalf("content = %q, want reset transcript and no continuation after a committed clear", got)
	}
	if ctrl.countByType(interactive.ClearConversation{}) != 1 || ctrl.countSubmitPrompt() != 0 {
		t.Fatalf("clear=%d submit=%d, want one clear and no continuation", ctrl.countByType(interactive.ClearConversation{}), ctrl.countSubmitPrompt())
	}
	if m.pendingWorkflowHandoffLaunch != nil || m.input.Value() != "" {
		t.Fatalf("pending launch=%v composer=%q, want settled with no restored draft", m.pendingWorkflowHandoffLaunch != nil, m.input.Value())
	}
}

func TestWorkflowHandoffAcceptedCancelDeliversDeferredCommands(t *testing.T) {
	t.Parallel()
	// The committed clear resets interruptPending before the buffered events apply.
	ctrl := &clearThenAcceptWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, cleared: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitCmd := m.applyEvent(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	if waitCmd == nil {
		t.Fatal("handoff stop returned no settlement command")
	}
	waitResult := make(chan tea.Msg, 1)
	go func() { waitResult <- waitCmd() }()
	select {
	case <-ctrl.cleared:
	case <-time.After(time.Second):
		t.Fatal("settlement did not clear the conversation")
	}
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantMessageEvent(2, "assistant", "deferred reply")})
	if strings.Contains(stripANSI(m.content.String(m.viewport.Width())), "deferred reply") {
		t.Fatal("event applied while settlement was in flight, want it deferred")
	}
	m.executeInterruptAction()
	if strings.Contains(stripANSI(m.content.String(m.viewport.Width())), "deferred reply") {
		t.Fatal("cancel applied the buffered event before the settlement outcome")
	}
	settled, ok := awaitSettledMsg(t, waitResult).(workflowHandoffSettledMsg)
	if !ok {
		t.Fatal("settlement did not return a workflowHandoffSettledMsg")
	}
	if _, cmd := m.handleWorkflowHandoffSettled(settled); cmd == nil {
		t.Fatal("settled outcome dropped the deferred event commands")
	}
	if got := stripANSI(m.content.String(m.viewport.Width())); !strings.Contains(got, "deferred reply") {
		t.Fatalf("content = %q, want buffered event applied after settlement", got)
	}
	if _, again := m.handleWorkflowHandoffSettled(settled); again != nil {
		t.Fatal("duplicate settled message returned commands again")
	}
}

func TestWorkflowHandoffRefusedCancelDeliversDeferredCommands(t *testing.T) {
	t.Parallel()
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantMessageEvent(2, "assistant", "deferred reply")})
	if strings.Contains(stripANSI(m.content.String(m.viewport.Width())), "deferred reply") {
		t.Fatal("event applied while settlement was in flight, want it deferred")
	}
	m.executeInterruptAction()
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantMessageEvent(2, "assistant", "tail reply")})
	settled, ok := awaitSettledMsg(t, waitResult).(workflowHandoffSettledMsg)
	if !ok {
		t.Fatal("settlement did not return a workflowHandoffSettledMsg")
	}
	_, cmd := m.handleWorkflowHandoffSettled(settled)
	if cmd == nil {
		t.Fatal("refused settlement dropped the commands of the buffered events")
	}
	got := stripANSI(m.content.String(m.viewport.Width()))
	if !strings.Contains(got, "deferred reply") {
		t.Fatalf("content = %q, want pre-interrupt buffered event applied after refused settlement", got)
	}
	if strings.Contains(got, "tail reply") {
		t.Fatalf("content = %q, want post-interrupt event filtered", got)
	}
	if _, again := m.handleWorkflowHandoffSettled(settled); again != nil {
		t.Fatal("duplicate settled message returned commands again")
	}
}

func TestWorkflowHandoffNonHandoffStopKeepsComposerDraft(t *testing.T) {
	t.Parallel()
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
	m.input.SetValue("typed draft [img-1]")
	m.imageMarkers = []imageMarker{{label: "[img-1]"}}
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewStopReasonEvent(1, "cancelled", nil)})
	if pending := m.pendingWorkflowHandoffLaunch; pending == nil || !pending.cancelled {
		t.Fatal("non-handoff stop did not cancel the waiting settlement")
	}
	if m.input.Value() != "typed draft [img-1]" || len(m.imageMarkers) != 1 {
		t.Fatalf("composer=%q markers=%d, want draft and image kept after a non-handoff stop", m.input.Value(), len(m.imageMarkers))
	}
	m = updateModel(t, m, awaitSettledMsg(t, waitResult))
	if m.input.Value() != "typed draft [img-1]" || len(m.imageMarkers) != 1 {
		t.Fatalf("composer=%q markers=%d, want draft and image kept after the refused settlement", m.input.Value(), len(m.imageMarkers))
	}
}

func TestWorkflowHandoffCancelDeferredIdleStateLeavesGenerating(t *testing.T) {
	t.Parallel()
	ctrl := &blockedWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewConversationStateEvent("generating", false, 0, false)})
	waitResult := startBlockedWorkflowHandoffSettlement(t, m, ctrl)
	m.executeInterruptAction()
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewConversationStateEvent("idle", false, 0, false)})
	m = updateModel(t, m, awaitSettledMsg(t, waitResult))
	if m.driverGenerating() {
		t.Fatal("driver still generating after a deferred idle state, want it applied when the settlement resolves")
	}
}

// clearThenAcceptWorkflowHandoffController commits the clear, then reports a
// launch that ran even though the settlement was cancelled after the clear.
type clearThenAcceptWorkflowHandoffController struct {
	testController
	cleared chan struct{}
}

func (c *clearThenAcceptWorkflowHandoffController) SettleWorkflowHandoff(ctx context.Context, _ interactive.WorkflowHandoffLaunch) error {
	if err := c.Handle(ctx, interactive.ClearConversation{}); err != nil {
		return &interactive.WorkflowHandoffError{Stage: interactive.WorkflowHandoffStageClear, Err: err}
	}
	close(c.cleared)
	<-ctx.Done()
	return nil
}

func TestWorkflowHandoffCancelKeepsAcceptedContinuationEvents(t *testing.T) {
	t.Parallel()
	ctrl := &clearThenAcceptWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, cleared: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitCmd := m.applyEvent(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	if waitCmd == nil {
		t.Fatal("handoff stop returned no settlement command")
	}
	result := make(chan tea.Msg, 1)
	go func() { result <- waitCmd() }()
	select {
	case <-ctrl.cleared:
	case <-time.After(time.Second):
		t.Fatal("settlement did not clear the conversation")
	}
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantMessageEvent(2, "assistant", "accepted reply")})
	m.executeInterruptAction()
	m.input.SetValue("later draft [img-3]")
	m.imageMarkers = []imageMarker{{label: "[img-3]"}}
	m = updateModel(t, m, awaitSettledMsg(t, result))
	got := stripANSI(m.content.String(m.viewport.Width()))
	if strings.Contains(got, "old transcript") {
		t.Fatalf("content = %q, want old transcript reset after a committed clear", got)
	}
	promptIdx := strings.Index(got, "/review plans/step")
	replyIdx := strings.Index(got, "accepted reply")
	if promptIdx < 0 || replyIdx < 0 || promptIdx > replyIdx {
		t.Fatalf("content = %q, want launched prompt then its buffered reply after cancel", got)
	}
	if m.input.Value() != "later draft [img-3]" || len(m.imageMarkers) != 1 {
		t.Fatalf("composer=%q markers=%d, want draft and image typed after cancel kept", m.input.Value(), len(m.imageMarkers))
	}
}

func TestWorkflowHandoffCancelAfterClearKeepsLaterDraftAndImages(t *testing.T) {
	t.Parallel()
	ctrl := &clearThenBlockWorkflowHandoffController{testController: testController{config: workflowHandoffConfig()}, cleared: make(chan struct{})}
	m := handoffAcceptedModel(t, ctrl, "")
	waitCmd := m.applyEvent(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	if waitCmd == nil {
		t.Fatal("handoff stop returned no settlement command")
	}
	result := make(chan tea.Msg, 1)
	go func() { result <- waitCmd() }()
	select {
	case <-ctrl.cleared:
	case <-time.After(time.Second):
		t.Fatal("settlement did not clear the conversation")
	}
	m.input.SetValue("pre-cancel draft [img-1]")
	m.imageMarkers = []imageMarker{{label: "[img-1]"}}
	m.imageRecoveries = []imageRecoveryBatch{{}}
	m.executeInterruptAction()
	m.input.SetValue("typed after cancel [img-2]")
	// Ctrl+C leaves image markers in place; the attachment typed after cancel replaces them.
	m.imageMarkers = []imageMarker{{label: "[img-2]"}}
	m = updateModel(t, m, awaitSettledMsg(t, result))
	if got := stripANSI(m.content.String(m.viewport.Width())); strings.Contains(got, "old transcript") {
		t.Fatalf("content = %q, want reset transcript after a committed clear", got)
	}
	if got := m.input.Value(); got != "typed after cancel [img-2]" {
		t.Fatalf("composer = %q, want only the draft typed after cancel", got)
	}
	if len(m.imageMarkers) != 1 || m.imageMarkers[0].label != "[img-2]" {
		t.Fatalf("image markers = %v, want only the image attached after cancel", m.imageMarkers)
	}
	if len(m.imageRecoveries) != 0 {
		t.Fatalf("image recoveries = %d, want session-owned recovery dropped", len(m.imageRecoveries))
	}
	if ctrl.countByType(interactive.ClearConversation{}) != 1 || ctrl.countSubmitPrompt() != 0 {
		t.Fatal("cleared-then-cancelled handoff must clear once and not submit")
	}
}
