package acp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

func commandStartPipe(t *testing.T, factory SessionFactory, client sdk.Client, cfg config.Config, loadSkills func(context.Context, string, config.Config) ([]SkillInfo, error)) (*sdk.ClientSideConnection, *connection) {
	t.Helper()
	opts := ServerOptions{
		Factory:    factory,
		LoadConfig: stubConfigLoader(t, cfg, nil, nil),
		LoadSkills: loadSkills,
	}
	sdkClient, conn, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	return sdkClient, conn
}

func commandUpdateMark(c *wiringClient) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.updates)
}

func commandWaitUpdateAfter(t *testing.T, c *wiringClient, mark int, sid sdk.SessionId, what string, pred func(sdk.SessionUpdate) bool) sdk.SessionNotification {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		c.mu.Lock()
		for i := mark; i < len(c.updates); i++ {
			notification := c.updates[i]
			if notification.SessionId == sid && pred(notification.Update) {
				c.mu.Unlock()
				return notification
			}
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
			return sdk.SessionNotification{}
		}
	}
}

func commandWaitUpdate(t *testing.T, c *wiringClient, sid sdk.SessionId, what string, pred func(sdk.SessionUpdate) bool) sdk.SessionNotification {
	t.Helper()
	return commandWaitUpdateAfter(t, c, 0, sid, what, pred)
}

func commandConfigUpdateHas(id sdk.SessionConfigId, value sdk.SessionConfigValueId) func(sdk.SessionUpdate) bool {
	return func(update sdk.SessionUpdate) bool {
		if update.ConfigOptionUpdate == nil {
			return false
		}
		selectOption := configOptionSelectByID(update.ConfigOptionUpdate.ConfigOptions, id)
		return selectOption != nil && selectOption.CurrentValue == value
	}
}

func commandCurrentModeUpdate(mode sdk.SessionModeId) func(sdk.SessionUpdate) bool {
	return func(update sdk.SessionUpdate) bool {
		return update.CurrentModeUpdate != nil && update.CurrentModeUpdate.CurrentModeId == mode
	}
}

func commandConfigHasOption(id sdk.SessionConfigId) func(sdk.SessionUpdate) bool {
	return func(update sdk.SessionUpdate) bool {
		if update.ConfigOptionUpdate == nil {
			return false
		}
		return configOptionSelectByID(update.ConfigOptionUpdate.ConfigOptions, id) != nil
	}
}

func TestProtocolSessionNewPublishesModesConfigAndCommands(t *testing.T) {
	root := raceSingleRoot(t)
	cfg := configOptionTestConfig(nil)
	client := newWiringClient()
	loadSkills := func(context.Context, string, config.Config) ([]SkillInfo, error) {
		return []SkillInfo{
			{Name: "review", Description: "Review changes"},
			{Name: "plan", Description: "Plan work"},
		}, nil
	}
	sdkClient, conn := commandStartPipe(t, &countingFactory{}, client, cfg, loadSkills)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if resp.Modes == nil || resp.Modes.CurrentModeId != sdk.SessionModeId(config.ExecutionModeBuild) {
		t.Fatalf("NewSession() Modes = %+v, want current build", resp.Modes)
	}
	if len(resp.Modes.AvailableModes) != 2 {
		t.Errorf("NewSession() available modes = %+v, want plan and build", resp.Modes.AvailableModes)
	}
	if got := configOptionIDs(resp.ConfigOptions); !slices.Equal(got, []sdk.SessionConfigId{
		configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration,
	}) {
		t.Fatalf("NewSession() config option ids = %v", got)
	}

	update := commandWaitUpdate(t, client, resp.SessionId, "available_commands_update", func(update sdk.SessionUpdate) bool {
		return update.AvailableCommandsUpdate != nil
	})
	commands := update.Update.AvailableCommandsUpdate.AvailableCommands
	var names []string
	for _, command := range commands {
		names = append(names, command.Name)
	}
	want := []string{"plan", "review", commandCompact, commandStop, commandCancelSubagents, commandProfile, commandModel}
	if !slices.Equal(names, want) {
		t.Fatalf("available commands = %v, want %v", names, want)
	}
	if commands[0].Description != "Plan work" || commands[1].Description != "Review changes" {
		t.Errorf("skill descriptions = %q, %q", commands[0].Description, commands[1].Description)
	}
	if commands[0].Input == nil || commands[0].Input.Unstructured == nil || commands[0].Input.Unstructured.Hint != skillArgumentHint {
		t.Errorf("plan command input = %+v, want arguments hint", commands[0].Input)
	}
	if desc, ok := conn.registry.lookup(string(resp.SessionId)); !ok || len(desc.availableCommands()) != len(want) {
		t.Fatalf("descriptor commands = %v, want %d", desc, len(want))
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: resp.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolConfigOptionsBeforeAndAfterHostBuild(t *testing.T) {
	root := raceSingleRoot(t)
	cfg := configOptionTestConfig(nil)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	runStarted := make(chan struct{}, 1)
	release := newRaceGate()
	t.Cleanup(release.release)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{
			configure: func(c *config.Config) { *c = cfg },
			choices:   configOptionTestChoices(),
			resolved:  configOptionTestResolved(),
			runner: func(_ *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
				select {
				case runStarted <- struct{}{}:
				default:
				}
				if !release.wait(ctx) {
					return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
				}
				return promptTestCompleted(in, "done"), nil
			},
		}
	})
	sdkClient, conn := commandStartPipe(t, factory, client, cfg, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId

	// Pre-host selections are validated against the configured option list.
	mark := commandUpdateMark(client)
	resp, err := sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
		SessionId: sid, ConfigId: configOptionModel, Value: "slow",
	}})
	if err != nil {
		t.Fatalf("pre-host SetSessionConfigOption(model) error = %v", err)
	}
	if selectOption := configOptionSelectByID(resp.ConfigOptions, configOptionModel); selectOption == nil || selectOption.CurrentValue != "slow" {
		t.Fatalf("pre-host model response = %+v, want slow", resp.ConfigOptions)
	}
	commandWaitUpdateAfter(t, client, mark, sid, "pre-host model config_option_update", commandConfigUpdateHas(configOptionModel, "slow"))

	mark = commandUpdateMark(client)
	if _, err := sdkClient.SetSessionMode(ctx, sdk.SetSessionModeRequest{SessionId: sid, ModeId: sdk.SessionModeId(config.ExecutionModePlan)}); err != nil {
		t.Fatalf("pre-host SetSessionMode(plan) error = %v", err)
	}
	commandWaitUpdateAfter(t, client, mark, sid, "pre-host mode current_mode_update", commandCurrentModeUpdate(sdk.SessionModeId(config.ExecutionModePlan)))
	commandWaitUpdateAfter(t, client, mark, sid, "pre-host mode config_option_update", commandConfigUpdateHas(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)))

	// The first prompt builds the host and reconciles pending options.
	mark = commandUpdateMark(client)
	promptCh := raceStartPrompt(ctx, sdkClient, sid, "CONFIGPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	awaitPromptValue(t, runStarted, "run start")
	reconciled := commandWaitUpdateAfter(t, client, mark, sid, "reconciled config_option_update", func(update sdk.SessionUpdate) bool {
		return commandConfigHasOption(configOptionThoughtLevel)(update) &&
			commandConfigUpdateHas(configOptionModel, "slow")(update) &&
			commandConfigUpdateHas(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))(update)
	})
	if selectOption := configOptionSelectByID(reconciled.Update.ConfigOptionUpdate.ConfigOptions, configOptionThoughtLevel); selectOption == nil {
		t.Fatal("reconciled config options missing thought_level")
	}
	if live.live.Mode() != config.ExecutionModePlan {
		t.Errorf("live mode after reconciliation = %q, want plan", live.live.Mode())
	}
	if got := live.live.CurrentModelAlias(); got != "slow" {
		t.Errorf("live model after reconciliation = %q, want slow", got)
	}
	desc, ok := conn.registry.lookup(string(sid))
	if !ok {
		t.Fatalf("session %q not registered", sid)
	}
	if got := desc.configCoord.store.pendingCount(); got != 0 {
		t.Errorf("pending config selections after host build = %d, want 0", got)
	}
	raceRequirePending(t, promptCh, "prompt while reconciled options apply")

	release.release()
	raceRequirePromptStopped(t, promptCh, "config prompt", sdk.StopReasonEndTurn)
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolConfigOptionUpdatesAfterEachSwitch(t *testing.T) {
	root := raceSingleRoot(t)
	cfg := configOptionTestConfig(nil)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{
			configure: func(c *config.Config) { *c = cfg },
			choices:   configOptionTestChoices(),
			resolved:  configOptionTestResolved(),
		}
	})
	sdkClient, _ := commandStartPipe(t, factory, client, cfg, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	warm := raceStartPrompt(ctx, sdkClient, sid, "WARMUPCONFIG")
	live := awaitPromptValue(t, lives, "live build")
	raceRequirePromptStopped(t, warm, "warmup prompt", sdk.StopReasonEndTurn)

	selections := []struct {
		id    sdk.SessionConfigId
		value sdk.SessionConfigValueId
	}{
		{configOptionModel, "slow"},
		{configOptionThoughtLevel, "high"},
		{configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow)},
		{configOptionProfile, "work"},
	}
	for _, selection := range selections {
		mark := commandUpdateMark(client)
		resp, err := sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
			SessionId: sid, ConfigId: selection.id, Value: selection.value,
		}})
		if err != nil {
			t.Fatalf("SetSessionConfigOption(%s=%s) error = %v", selection.id, selection.value, err)
		}
		if option := configOptionSelectByID(resp.ConfigOptions, selection.id); option == nil || option.CurrentValue != selection.value {
			t.Errorf("response option %s = %+v, want %q", selection.id, option, selection.value)
		}
		commandWaitUpdateAfter(t, client, mark, sid, fmt.Sprintf("config_option_update %s=%s", selection.id, selection.value),
			commandConfigUpdateHas(selection.id, selection.value))
	}

	mark := commandUpdateMark(client)
	if _, err := sdkClient.SetSessionMode(ctx, sdk.SetSessionModeRequest{SessionId: sid, ModeId: sdk.SessionModeId(config.ExecutionModePlan)}); err != nil {
		t.Fatalf("SetSessionMode(plan) error = %v", err)
	}
	commandWaitUpdateAfter(t, client, mark, sid, "current_mode_update plan", commandCurrentModeUpdate(sdk.SessionModeId(config.ExecutionModePlan)))
	commandWaitUpdateAfter(t, client, mark, sid, "config_option_update plan", commandConfigUpdateHas(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)))

	if live.live.Mode() != config.ExecutionModePlan {
		t.Errorf("live mode = %q, want plan", live.live.Mode())
	}
	if got := live.live.CurrentModelAlias(); got != "slow" {
		t.Errorf("live model = %q, want slow", got)
	}
	if got := live.live.CurrentEffective().ProfileName; got != "work" {
		t.Errorf("live profile = %q, want work", got)
	}
	if got := live.live.OrchestrationLevel(); got != config.OrchestrationLevelLow {
		t.Errorf("live orchestration = %q, want low", got)
	}
	if got := live.live.CurrentReasoningOverride(); got.Kind != provider.ReasoningOverrideEffort || got.Effort != "high" {
		t.Errorf("live reasoning override = %+v, want high", got)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolSetConfigOptionInvalidParams(t *testing.T) {
	root := raceSingleRoot(t)
	cfg := configOptionTestConfig(nil)
	client := newWiringClient()
	factory := wiringFactory(make(chan *wiringLive, 1), func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{configure: func(c *config.Config) { *c = cfg }}
	})
	sdkClient, _ := commandStartPipe(t, factory, client, cfg, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId

	_, err = sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
		SessionId: sid, ConfigId: "unknown", Value: "value",
	}})
	requireProtocolError(t, "unknown config option", err, -32602)

	_, err = sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
		SessionId: sid, ConfigId: configOptionModel, Value: "ghost",
	}})
	requireProtocolError(t, "invalid config option value", err, -32602)

	_, err = sdkClient.SetSessionMode(ctx, sdk.SetSessionModeRequest{SessionId: sid, ModeId: "invalid"})
	requireProtocolError(t, "invalid mode", err, -32602)

	_, err = sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{Boolean: &sdk.SetSessionConfigOptionBoolean{
		SessionId: sid, ConfigId: configOptionMode, Value: true,
	}})
	requireProtocolError(t, "boolean config option", err, -32602)

	_, err = sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
		SessionId: "missing", ConfigId: configOptionMode, Value: sdk.SessionConfigValueId(config.ExecutionModePlan),
	}})
	requireSessionError(t, "unknown session set_config_option", err, -32002, "missing")

	// Build the host and verify post-host validation maps the same error.
	warm := raceStartPrompt(ctx, sdkClient, sid, "VALIDATEHOST")
	raceRequirePromptStopped(t, warm, "host build prompt", sdk.StopReasonEndTurn)
	_, err = sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
		SessionId: sid, ConfigId: configOptionModel, Value: "ghost",
	}})
	requireProtocolError(t, "post-build invalid config option value", err, -32602)
	_, err = sdkClient.SetSessionMode(ctx, sdk.SetSessionModeRequest{SessionId: sid, ModeId: "invalid"})
	requireProtocolError(t, "post-build invalid mode", err, -32602)
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolSlashControlStopInterruptsAutonomousRun(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	var calls atomic.Int32
	autonomousStarted := make(chan struct{}, 1)
	interrupted := make(chan struct{}, 1)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			switch call := int(calls.Add(1)); call {
			case 1:
				return promptTestCompleted(in, "WARMUPDONE"), nil
			case 2:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "autonomous-work", output.ChunkSourceAssistant))
				autonomousStarted <- struct{}{}
				<-ctx.Done()
				interrupted <- struct{}{}
				live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonCancelled), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			default:
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
		}}
	})
	sdkClient, conn := commandStartPipe(t, factory, client, config.Config{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	warm := raceStartPrompt(ctx, sdkClient, sid, "WARMPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	completionSink := awaitPromptValue(t, live.completions, "completion sink")
	raceRequirePromptStopped(t, warm, "warmup prompt", sdk.StopReasonEndTurn)
	proto := raceLookupProtocol(t, conn, sid)

	completionSink.DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 1, AgentID: "child-stop", AgentType: "general", Status: "completed",
		ObjectivePreview: "auto", Body: `{"result":"AUTOBODY"}`,
	}})
	awaitPromptValue(t, autonomousStarted, "autonomous run start")
	run := raceStartPrompt(ctx, sdkClient, sid, "/stop", promptResourceLinkBlock(" "))
	raceRequirePromptStopped(t, run, "/stop with malformed ignored attachment", sdk.StopReasonEndTurn)
	client.waitAgentChunk(t, sid, "Stopped the active run.")
	awaitPromptValue(t, interrupted, "autonomous interruption")
	time.Sleep(20 * time.Millisecond)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("ownership after /stop = %+v, want no owner", snap)
	}
	wantAcceptances := []string{"user_input:acp-1:WARMPROMPT"}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolSlashControlCancelSubagents(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	canceller := &commandTestDelegateCanceller{}
	factory := wiringFactory(make(chan *wiringLive, 1), func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{delegateCanceller: canceller}
	})
	sdkClient, _ := commandStartPipe(t, factory, client, config.Config{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	warm := raceStartPrompt(ctx, sdkClient, sid, "WARMCANCEL")
	raceRequirePromptStopped(t, warm, "warmup prompt", sdk.StopReasonEndTurn)
	run := raceStartPrompt(ctx, sdkClient, sid, "/cancel-subagents")
	raceRequirePromptStopped(t, run, "/cancel-subagents", sdk.StopReasonEndTurn)
	client.waitAgentChunk(t, sid, "Cancelled all active sub-agents.")
	if got := canceller.cancelAllCalls(); got != 1 {
		t.Errorf("CancelAll calls = %d, want 1", got)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

type commandTestDelegateCanceller struct {
	mu    sync.Mutex
	calls int
}

func (c *commandTestDelegateCanceller) CancelAgent(string, bool) error { return nil }

func (c *commandTestDelegateCanceller) CancelAll() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return nil
}

func (c *commandTestDelegateCanceller) cancelAllCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestProtocolSkillCommandSwitchesMode(t *testing.T) {
	root := raceSingleRoot(t)
	cfg := configOptionTestConfig(nil)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	var sawPrompt atomic.Value
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{
			configure: func(c *config.Config) { *c = cfg },
			skills:    []string{"plan", "review"},
			choices:   configOptionTestChoices(),
			resolved:  configOptionTestResolved(),
			runner: func(_ *interactive.Session, _ context.Context, in interactive.RunInput) (interactive.RunResult, error) {
				sawPrompt.Store(promptTestLastUserMessage(in.Conversation))
				return promptTestCompleted(in, "planned"), nil
			},
		}
	})
	loadSkills := func(context.Context, string, config.Config) ([]SkillInfo, error) {
		return []SkillInfo{{Name: "plan", Description: "Plan work"}, {Name: "review", Description: "Review changes"}}, nil
	}
	sdkClient, conn := commandStartPipe(t, factory, client, cfg, loadSkills)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	_, err = sdkClient.Prompt(ctx, sdk.PromptRequest{SessionId: sid, Prompt: []sdk.ContentBlock{
		sdk.TextBlock("/plan fix the bug"),
		commandTextBlock("valid trailing block"),
		promptResourceLinkBlock(" "),
	}})
	var requestErr *sdk.RequestError
	if !errors.As(err, &requestErr) || requestErr.Code != -32602 {
		t.Fatalf("invalid skill prompt error = %v, want invalid params", err)
	}
	if strings.Contains(fmt.Sprint(requestErr.Data), "prompt content block 1:") || !strings.Contains(fmt.Sprint(requestErr.Data), "prompt content block 2:") {
		t.Errorf("invalid skill prompt detail = %v, want original block index 2", requestErr.Data)
	}
	desc, ok := conn.registry.lookup(string(sid))
	if !ok || desc.protocolSnapshot() != nil {
		t.Fatal("invalid skill prompt admitted a session protocol")
	}
	mark := commandUpdateMark(client)
	encoded, rawImage := pngPromptImage(t, 1, 1)
	promptCh := raceStartPrompt(ctx, sdkClient, sid, "/plan fix the bug", commandTextBlock("extra context"), promptResourceLinkBlock("file:///tmp/skill-spec.md"), promptImageBlock("image/png", encoded))
	live := awaitPromptValue(t, lives, "live build")
	raceRequirePromptStopped(t, promptCh, "skill prompt", sdk.StopReasonEndTurn)
	if live.live.Mode() != config.ExecutionModePlan {
		t.Errorf("live mode after /plan = %q, want plan", live.live.Mode())
	}
	if got := live.live.Skills(); !slices.Equal(got, []string{"plan"}) {
		t.Errorf("enabled skills after /plan = %v, want [plan]", got)
	}
	last, _ := sawPrompt.Load().(agent.Message)
	if !strings.Contains(last.Content, "/plan fix the bug") || !strings.Contains(last.Content, "extra context") || !strings.Contains(last.Content, "Referenced file: "+filepath.FromSlash("/tmp/skill-spec.md")) {
		t.Errorf("runner prompt = %+v, want invocation, attached text, and file reference", last)
	}
	if len(last.Images) != 1 || last.Images[0].MediaType != "image/png" || last.Images[0].SizeBytes != len(rawImage) {
		t.Errorf("runner prompt images = %+v, want converted PNG image", last.Images)
	}
	commandWaitUpdateAfter(t, client, mark, sid, "skill mode config_option_update", commandConfigUpdateHas(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)))
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolNonCommandSlashTextIsNormalPrompt(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	inputs := make(chan string, 2)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: func(_ *interactive.Session, _ context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			inputs <- promptTestLastUserMessage(in.Conversation).Content
			return promptTestCompleted(in, "plain"), nil
		}}
	})
	sdkClient, _ := commandStartPipe(t, factory, client, config.Config{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	for _, text := range []string{"/unknown-command arg", "/stopping"} {
		ch := raceStartPrompt(ctx, sdkClient, sid, text)
		raceRequirePromptStopped(t, ch, text, sdk.StopReasonEndTurn)
		got := awaitPromptValue(t, inputs, "runner input")
		if !strings.Contains(got, text) {
			t.Errorf("runner prompt = %q, want %q", got, text)
		}
	}
	if got := client.agentChunkTexts(sid); len(got) != 0 {
		t.Errorf("control replies = %v, want none", got)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolCompactWithoutSourceSettles(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	factory := wiringFactory(make(chan *wiringLive, 1), func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{}
	})
	sdkClient, conn := commandStartPipe(t, factory, client, config.Config{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	promptCh := raceStartPrompt(ctx, sdkClient, sid, "/compact")
	raceRequirePromptStopped(t, promptCh, "/compact no source", sdk.StopReasonEndTurn)
	proto := raceLookupProtocol(t, conn, sid)
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("ownership after /compact no source = %+v, want no owner", snap)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolCompactSettlesOnlyAfterCompletion(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	compactEntered := make(chan struct{}, 1)
	releaseCompact := newRaceGate()
	t.Cleanup(releaseCompact.release)
	sawSteering := make(chan string, 1)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{
			compact: func(ctx context.Context, conversation []agent.Message, _ agent.ConversationLineage, _ agent.LastMainRequest, _ []provider.ToolSpec, steering string) ([]agent.Message, bool, bool, error) {
				sawSteering <- steering
				select {
				case compactEntered <- struct{}{}:
				default:
				}
				select {
				case <-releaseCompact.ch:
					return conversation, false, false, nil
				case <-ctx.Done():
					return nil, false, false, ctx.Err()
				}
			},
		}
	})
	sdkClient, conn := commandStartPipe(t, factory, client, config.Config{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId

	// Two completed turns give manual compaction a source to compact.
	first := raceStartPrompt(ctx, sdkClient, sid, "FIRSTTURN")
	raceRequirePromptStopped(t, first, "first warmup prompt", sdk.StopReasonEndTurn)
	second := raceStartPrompt(ctx, sdkClient, sid, "SECONDTURN")
	raceRequirePromptStopped(t, second, "second warmup prompt", sdk.StopReasonEndTurn)

	proto := raceLookupProtocol(t, conn, sid)
	compactCh := raceStartPrompt(ctx, sdkClient, sid, "/compact focus on tests")
	awaitPromptValue(t, compactEntered, "compaction start")
	if got := awaitPromptValue(t, sawSteering, "compaction steering"); got != "focus on tests" {
		t.Errorf("compaction steering = %q, want focus on tests", got)
	}
	time.Sleep(20 * time.Millisecond)
	raceRequirePending(t, compactCh, "compact prompt while compaction runs")
	snap := raceOwnershipSnapshot(proto)
	if snap.ownerID == "" || !snap.acked || snap.cancelled {
		t.Fatalf("ownership during /compact = %+v, want acked, not cancelled owner", snap)
	}

	releaseCompact.release()
	raceRequirePromptStopped(t, compactCh, "/compact", sdk.StopReasonEndTurn)
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("ownership after /compact = %+v, want no owner", snap)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestProtocolCompactCancelSettlesCancelled(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	compactEntered := make(chan struct{}, 1)
	factory := wiringFactory(make(chan *wiringLive, 1), func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{
			compact: func(ctx context.Context, _ []agent.Message, _ agent.ConversationLineage, _ agent.LastMainRequest, _ []provider.ToolSpec, _ string) ([]agent.Message, bool, bool, error) {
				select {
				case compactEntered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil, false, false, ctx.Err()
			},
		}
	})
	sdkClient, conn := commandStartPipe(t, factory, client, config.Config{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sid := newResp.SessionId
	for _, prompt := range []string{"FIRSTTURN", "SECONDTURN"} {
		run := raceStartPrompt(ctx, sdkClient, sid, prompt)
		raceRequirePromptStopped(t, run, prompt, sdk.StopReasonEndTurn)
	}
	proto := raceLookupProtocol(t, conn, sid)
	compactCh := raceStartPrompt(ctx, sdkClient, sid, "/compact")
	awaitPromptValue(t, compactEntered, "compaction start")
	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: sid}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	raceRequirePromptStopped(t, compactCh, "cancelled /compact", sdk.StopReasonCancelled)
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("ownership after cancelled /compact = %+v, want no owner", snap)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sid}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}
