package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/tui"
)

func TestNewOneshotRunnerFactoryBuilderRetainsLiveEffectiveCallback(t *testing.T) {
	cmd := &cobra.Command{}
	flags := &cliFlags{}
	identity, err := oneshot.NewRunIdentity("fix the bug")
	if err != nil {
		t.Fatalf("NewRunIdentity() error = %v", err)
	}
	live := config.EffectiveModelAssignments{
		ProfileName:             "fast",
		DefaultModel:            "profile-default",
		ActiveOrchestratorModel: "active-model",
		OneShot:                 map[string]string{"plan": "plan-fast"},
	}
	builder := newOneshotRunnerFactoryBuilder(cmd, flags, t.TempDir(), output.NoopSink{}, func() config.EffectiveModelAssignments {
		return live
	}, nil, nil)

	factory, ok := builder(identity).(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", builder(identity))
	}
	params, err := factory.phaseParams(oneshot.PhasePlan, "plan-fast", nil, config.AdvisorConfig{})
	if err != nil {
		t.Fatalf("phaseParams() error = %v", err)
	}
	if params.CurrentEffective == nil {
		t.Fatal("phase params current effective callback is nil")
	}
	live.DefaultModel = "profile-default-updated"
	live.OneShot["plan"] = "plan-fast-updated"
	if got := params.CurrentEffective(); got.DefaultModel != "profile-default-updated" || got.OneShot["plan"] != "plan-fast-updated" {
		t.Fatalf("phase runner effective assignments = %#v, want updated live profile assignments", got)
	}
	if got := params.CurrentEffective().ActiveOrchestratorModel; got != "active-model" {
		t.Fatalf("phase runner active orchestrator = %q, want active-model", got)
	}
}

// TestBuildInteractiveAppConfigParamsProjectsRuntime pins the CLI-to-TUI param
// projection: the runtime config, warnings, session state, quota service, and
// the nil and non-nil diagnostics sink paths.
func TestBuildInteractiveAppConfigParamsProjectsRuntime(t *testing.T) {
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	cfg := testRuntimeConfig("test-model")
	cfg.Sandbox.Enabled = false
	cfg.Sandbox.DisabledBy = config.SandboxDisabledByCLISet
	quotaSvc := quota.NewService(quota.ServiceOptions{})
	t.Cleanup(quotaSvc.Close)
	rt := cliRuntime{
		cfg:            cfg,
		registry:       tool.NewRegistry(),
		workDir:        t.TempDir(),
		homeDir:        t.TempDir(),
		sandboxStatus:  "bypassed",
		configWarnings: []string{"config warning"},
		quotaService:   quotaSvc,
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	params := buildInteractiveAppConfigParams(cmd, &cliFlags{}, rt, sess)
	if !reflect.DeepEqual(params.Config, cfg) {
		t.Fatalf("params.Config = %#v, want runtime config", params.Config)
	}
	if !slices.Equal(params.ConfigWarnings, []string{"config warning"}) {
		t.Fatalf("ConfigWarnings = %v, want config warning", params.ConfigWarnings)
	}
	if params.SandboxStatus != "bypassed" || params.SandboxDetail != "" {
		t.Fatalf("sandbox status = %q, detail = %q", params.SandboxStatus, params.SandboxDetail)
	}
	if params.Controller != sess || params.InitialMode != string(sess.Mode()) {
		t.Fatal("controller and mode not projected from the session")
	}
	if params.Quota != quotaSvc {
		t.Fatalf("Quota = %v, want runtime quota service %v", params.Quota, quotaSvc)
	}
	if params.ModelEntriesUpdates == nil {
		t.Fatal("ModelEntriesUpdates = nil, want channel")
	}
	if params.SessionStore != nil {
		t.Fatalf("SessionStore = %#v, want nil for a runtime without a store", params.SessionStore)
	}
	if params.Diagnostics != nil || params.FrameStats != nil {
		t.Fatalf("diagnostics = %v, frame stats = %v, want nil", params.Diagnostics, params.FrameStats)
	}
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore: %v", err)
	}
	rt.sessionStore = store
	params = buildInteractiveAppConfigParams(cmd, &cliFlags{}, rt, sess)
	if params.SessionStore != store {
		t.Fatalf("SessionStore = %#v, want runtime store", params.SessionStore)
	}
	writer, err := diagnostics.New(diagnostics.Options{
		Dir:     t.TempDir(),
		Streams: diagnostics.Streams{TUI: true},
	})
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	rt.diagnostics = writer
	params = buildInteractiveAppConfigParams(cmd, &cliFlags{}, rt, sess)
	if params.Diagnostics != writer || params.FrameStats != writer {
		t.Fatalf("diagnostics = %v, frame stats = %v, want writer %v", params.Diagnostics, params.FrameStats, writer)
	}
}

func TestResetSandboxTmpEmitsWarning(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Lstat on blocker/tmp fails with ENOTDIR, which ResetTmp reports.
	sb := sandbox.New(config.SandboxConfig{}, config.PermissionsConfig{}, root, root, "", filepath.Join(blocker, "tmp"))
	var events []output.Event
	resetSandboxTmp(output.SinkFunc(func(event output.Event) { events = append(events, event) }), sb)
	if len(events) != 1 {
		t.Fatalf("resetSandboxTmp() emitted %d events, want one", len(events))
	}
	payload, ok := events[0].Payload.(output.ContextSessionHealthEvent)
	if !ok || len(payload.Notes) != 1 || !strings.Contains(payload.Notes[0], "sandbox tmp reset") {
		t.Fatalf("warning event = %#v, want sandbox tmp reset warning", events[0])
	}
}

func TestInteractiveOnResumeOptOut(t *testing.T) {
	if hook := interactiveOnResume(false); hook != nil {
		t.Fatal("interactiveOnResume(false) = non-nil, want nil to keep the default resume marker")
	}
	hook := interactiveOnResume(true)
	if hook == nil {
		t.Fatal("interactiveOnResume(true) = nil, want a non-nil no-op resume hook")
	}
	hook()
}

func TestBuildInteractiveRuntimeReappliesEnvOptionsAndPendingGuard(t *testing.T) {
	extraRoot := t.TempDir()
	wantExtraRoot, err := filepath.EvalSymlinks(extraRoot)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", extraRoot, err)
	}
	workDir := t.TempDir()
	homeDir := t.TempDir()
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	release := make(chan struct{})
	started := make(chan struct{})
	if _, _, err := sup.Spawn(context.Background(), delegation.ChildJob{
		AgentID:   "child-1",
		AgentType: delegation.AgentTypeExplore,
		Execute: func(ctx context.Context) (tool.ExecutionResult, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return tool.ExecutionResult{}, nil
		},
	}); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	var sess *interactive.Session
	t.Cleanup(func() {
		if sess != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			sess.Close(ctx)
			cancel()
		}
		close(release)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if report := sup.Shutdown(ctx, delegation.CancelCauseUser); len(report.Unjoined) > 0 {
			t.Errorf("children still running after shutdown: %+v", report.Unjoined)
		}
	})

	var envCalls int
	var capturedRoots []string
	rt := cliRuntime{
		cfg:          registryTestConfig(),
		workDir:      workDir,
		homeDir:      homeDir,
		events:       output.NoopSink{},
		sessionStore: store,
		extraRoots:   []string{extraRoot},
		toolEnvOptions: []func(*builtin.Env){func(env *builtin.Env) {
			envCalls++
			if env.PathPolicy != nil {
				capturedRoots = env.PathPolicy.ExtraRoots()
			}
		}},
		delegationSupervisor: sup,
	}
	sess, err = buildInteractiveSession(rt)
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	sup.SetCompletionSink(make(completionCapture, 1))
	rt = buildInteractiveRuntime(rt, sess)

	if envCalls != 1 {
		t.Fatalf("tool env option calls = %d, want 1 on the interactive registry rebuild", envCalls)
	}
	if len(capturedRoots) != 1 || capturedRoots[0] != wantExtraRoot {
		t.Fatalf("registry PathPolicy.ExtraRoots() = %q, want [%q] applied before the hooks", capturedRoots, wantExtraRoot)
	}
	def, ok := rt.registry.Get("workflow_handoff")
	if !ok {
		t.Fatal("interactive registry missing workflow_handoff")
	}
	_, err = def.Handler(context.Background(), map[string]any{"next": "implement", "target": "."})
	if err == nil || !strings.Contains(err.Error(), "outstanding") {
		t.Fatalf("workflow_handoff error = %v, want the pending sub-agent guard to run", err)
	}
}

func TestBuildInteractiveSessionCancelsThroughRuntimeSupervisor(t *testing.T) {
	controller := delegation.NewActiveController()
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, Controller: controller})
	observed, capture := spawnBlockedChild(t, sup, controller, "child-1")
	sess, err := buildInteractiveSession(cliRuntime{
		events:               output.NoopSink{},
		workDir:              t.TempDir(),
		homeDir:              t.TempDir(),
		delegationSupervisor: sup,
	})
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	sup.SetCompletionSink(capture)
	if err := sess.Handle(context.Background(), interactive.CancelDelegate{AgentID: "child-1"}); err != nil {
		t.Fatalf("Handle(CancelDelegate) error = %v", err)
	}
	select {
	case got := <-observed:
		if !got.quiet {
			t.Fatal("cancellation was not recorded as a user cause (completion not quiet)")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("interactive cancellation did not cancel the supervised child")
	}
}

func TestBuildInteractiveSessionKeepsProfileDefaultSeparateFromActiveModel(t *testing.T) {
	cfg := config.Config{Models: config.ModelsConfig{
		Effective: config.EffectiveModelAssignments{
			DefaultModel:            "profile-default",
			ActiveOrchestratorModel: "override-model",
		},
	}}
	sess, err := buildInteractiveSession(cliRuntime{
		cfg:     cfg,
		events:  output.NoopSink{},
		workDir: t.TempDir(),
		homeDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}

	sessionCfg := sess.Config()
	if got, want := sessionCfg.Models.Effective.DefaultModel, "profile-default"; got != want {
		t.Fatalf("session default model = %q, want %q for oneshot fallback", got, want)
	}
	if got, want := sess.CurrentModelAlias(), "override-model"; got != want {
		t.Fatalf("session current model alias = %q, want %q", got, want)
	}
}

func TestBuildInteractiveSessionForwardsThreadID(t *testing.T) {
	tests := []struct {
		name     string
		threadID string
	}{
		{name: "explicit runtime thread", threadID: "thread-1"},
		{name: "empty runtime thread defaults to session id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess, err := buildInteractiveSession(cliRuntime{
				threadID: tt.threadID,
				events:   output.NoopSink{},
				workDir:  t.TempDir(),
				homeDir:  t.TempDir(),
			})
			if err != nil {
				t.Fatalf("buildInteractiveSession() error = %v", err)
			}
			want := tt.threadID
			if want == "" {
				want = sess.SessionID()
			}
			if got := sess.ThreadID(); got != want {
				t.Fatalf("session thread ID = %q, want %q", got, want)
			}
		})
	}
}

func TestBuildInteractiveSessionVisionRouteFollowsProfileSwitch(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	flag := func(v bool) *bool { return &v }
	tests := []struct {
		name        string
		enabled     bool
		store       *agent.ImageStore
		definitions map[string]config.ModelConfig
		profiles    map[string]config.ModelProfile
		want        bool
	}{
		{
			name:    "inherited default incapable",
			enabled: true,
			store:   store,
			definitions: map[string]config.ModelConfig{
				"capable":   {Provider: "local", ID: "capable-id", Vision: flag(true)},
				"text-only": {Provider: "local", ID: "text-id", Vision: flag(false)},
			},
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "capable"},
				"target":  {DefaultModel: "text-only"},
			},
			want: false,
		},
		{
			name:    "explicit capable vision assignment",
			enabled: true,
			store:   store,
			definitions: map[string]config.ModelConfig{
				"text-only": {Provider: "local", ID: "text-id", Vision: flag(false)},
				"sighted":   {Provider: "local", ID: "sighted-id", Vision: flag(true)},
			},
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "text-only"},
				"target": {
					DefaultModel: "text-only",
					SubAgents:    map[string]string{"vision": "sighted"},
				},
			},
			want: true,
		},
		{
			name:    "explicit incapable vision assignment",
			enabled: true,
			store:   store,
			definitions: map[string]config.ModelConfig{
				"capable":   {Provider: "local", ID: "capable-id", Vision: flag(true)},
				"text-only": {Provider: "local", ID: "text-id", Vision: flag(false)},
			},
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "capable"},
				"target": {
					DefaultModel: "capable",
					SubAgents:    map[string]string{"vision": "text-only"},
				},
			},
			want: false,
		},
		{
			name:    "unknown route stays usable",
			enabled: true,
			store:   store,
			definitions: map[string]config.ModelConfig{
				"mystery": {Provider: "local", ID: "mystery-id"},
			},
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "mystery"},
				"target":  {DefaultModel: "mystery"},
			},
			want: true,
		},
		{
			name:    "delegation disabled",
			enabled: false,
			store:   store,
			definitions: map[string]config.ModelConfig{
				"sighted": {Provider: "local", ID: "sighted-id", Vision: flag(true)},
			},
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "sighted"},
				"target":  {DefaultModel: "sighted"},
			},
			want: false,
		},
		{
			name:    "image store missing",
			enabled: true,
			store:   nil,
			definitions: map[string]config.ModelConfig{
				"sighted": {Provider: "local", ID: "sighted-id", Vision: flag(true)},
			},
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "sighted"},
				"target":  {DefaultModel: "sighted"},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vision := agent.NewVisionCapabilities(true)
			rt := cliRuntime{
				cfg: config.Config{
					Providers: map[string]config.ProviderConfig{"local": {}},
					Models: config.ModelsConfig{
						Definitions: tt.definitions,
						Profiles:    tt.profiles,
						Effective: config.EffectiveModelAssignments{
							ProfileName:  "default",
							DefaultModel: tt.profiles["default"].DefaultModel,
						},
					},
					SubAgent: config.SubAgentConfig{Enabled: tt.enabled},
				},
				events:             output.NoopSink{},
				workDir:            t.TempDir(),
				homeDir:            t.TempDir(),
				imageStore:         tt.store,
				visionCapabilities: vision,
			}
			sess, err := buildInteractiveSession(rt)
			if err != nil {
				t.Fatalf("buildInteractiveSession() error = %v", err)
			}
			if err := sess.Handle(context.Background(), interactive.SwitchProfile{Name: "target"}); err != nil {
				t.Fatalf("Handle(target) = %v, want nil", err)
			}
			if got := vision.SubAgentConfigured(); got != tt.want {
				t.Fatalf("vision capability after successful profile switch = %t, want %t", got, tt.want)
			}
			if err := sess.Handle(context.Background(), interactive.SwitchProfile{Name: "missing"}); err == nil {
				t.Fatal("Handle(missing) = nil, want error")
			}
			if got := vision.SubAgentConfigured(); got != tt.want {
				t.Fatalf("vision capability after failed profile switch = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestMCPTUIStateEnabledMix(t *testing.T) {
	t.Parallel()
	fixtureBin := buildMCPFixture(t)

	cfg := config.Config{
		MCP: config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"bad":      {Enabled: true, Command: "/nonexistent/steiner-no-such-binary"},
				"good":     {Enabled: true, Command: fixtureBin, Env: mcpFixtureEnv(t, nil)},
				"switched": {Enabled: false},
			},
		},
	}

	mgr := mcp.Connect(context.Background(), cfg.MCP, config.LimitsConfig{}, nil, mcp.ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
	defer mgr.Close() //nolint:errcheck
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := mgr.WaitInit(ctx); err != nil {
		t.Fatalf("WaitInit: %v", err)
	}

	registry := tool.NewRegistry(mgr.ToolDefs()...)

	enabled, servers, origins := mcpTUIState(cfg, mgr, registry)
	if !enabled {
		t.Fatal("enabled = false, want true")
	}

	wantStates := mgr.ServerStates()
	if len(servers) != len(wantStates) {
		t.Fatalf("got %d servers, want %d", len(servers), len(wantStates))
	}
	for i, s := range wantStates {
		got := servers[i]
		if got.Name != s.Name || got.State != string(s.Status) || got.Transport != s.Transport || got.Error != s.Err {
			t.Errorf("server[%d] = %+v, want name=%s state=%s transport=%s err=%s", i, got, s.Name, s.Status, s.Transport, s.Err)
		}
		if len(got.Tools) != len(s.AdvertisedTools) {
			t.Errorf("server[%d] advertised tools = %d, want %d", i, len(got.Tools), len(s.AdvertisedTools))
			continue
		}
		for j, want := range s.AdvertisedTools {
			gotTool := got.Tools[j]
			if gotTool.Name != want.Name || gotTool.Outcome != mcpOutcomeLabel(want.Outcome) {
				t.Errorf("server[%d].Tools[%d] = %+v, want name=%s outcome=%s", i, j, gotTool, want.Name, mcpOutcomeLabel(want.Outcome))
			}
		}
	}

	for _, def := range registry.Definitions() {
		if def.MCP.Server == "" {
			continue
		}
		origin, ok := origins[def.Name]
		if !ok {
			t.Errorf("origins missing entry for %q", def.Name)
			continue
		}
		if origin.Server != def.MCP.Server || origin.Tool != def.MCP.ToolName {
			t.Errorf("origins[%q] = %+v, want server=%s tool=%s", def.Name, origin, def.MCP.Server, def.MCP.ToolName)
		}
	}
}

func TestMCPTUIStateDisabled(t *testing.T) {
	cfg := config.Config{
		MCP: config.MCPConfig{
			Enabled: false,
			Servers: map[string]config.MCPServerConfig{
				"one": {Enabled: true, Transport: "stdio"},
				"two": {Enabled: true},
			},
		},
	}

	registry := tool.NewRegistry()

	enabled, servers, origins := mcpTUIState(cfg, nil, registry)
	if enabled {
		t.Fatal("enabled = true, want false")
	}
	if len(servers) != 2 {
		t.Fatalf("got %d servers, want 2", len(servers))
	}
	for _, s := range servers {
		if s.State != string(mcp.ServerStatusDisabled) {
			t.Errorf("server %q state = %q, want %q", s.Name, s.State, mcp.ServerStatusDisabled)
		}
	}
	if len(origins) != 0 {
		t.Errorf("origins = %v, want empty", origins)
	}
}

func TestMCPTUIStateOriginsWithUnderscoreServerName(t *testing.T) {
	cfg := config.Config{MCP: config.MCPConfig{Enabled: false}}

	registry := tool.NewRegistry(tool.ToolDef{
		Name: "mcp__my_tool_srv__do_thing",
		MCP:  tool.MCPProvenance{Server: "my_tool_srv", ToolName: "do_thing"},
	})

	_, _, origins := mcpTUIState(cfg, nil, registry)

	origin, ok := origins["mcp__my_tool_srv__do_thing"]
	if !ok {
		t.Fatal("origins missing entry for underscore-named server tool")
	}
	if origin.Server != "my_tool_srv" {
		t.Errorf("origin.Server = %q, want %q", origin.Server, "my_tool_srv")
	}
	if origin.Tool != "do_thing" {
		t.Errorf("origin.Tool = %q, want %q", origin.Tool, "do_thing")
	}
}

func TestMCPStateProducerDualListeners(t *testing.T) {
	producer := &mcpStateProducer{}
	preListenerCalls := 0
	listenerCalls := 0
	producer.setPreListener(func() { preListenerCalls++ })
	producer.setListener(func() { listenerCalls++ })

	// Pre-arm: stateChanged invokes preListener only
	producer.stateChanged()
	if preListenerCalls != 1 {
		t.Fatalf("pre-arm stateChanged: preListener calls = %d, want 1", preListenerCalls)
	}
	if listenerCalls != 0 {
		t.Fatalf("pre-arm stateChanged: listener calls = %d, want 0", listenerCalls)
	}

	// Arm emits one full snapshot
	producer.arm()
	if preListenerCalls != 1 {
		t.Fatalf("after arm: preListener calls = %d, want still 1", preListenerCalls)
	}
	if listenerCalls != 1 {
		t.Fatalf("after arm: listener calls = %d, want 1", listenerCalls)
	}

	// Second arm is idempotent
	producer.arm()
	if listenerCalls != 1 {
		t.Fatalf("second arm: listener calls = %d, want still 1", listenerCalls)
	}

	// Post-arm: stateChanged invokes listener only
	producer.stateChanged()
	if preListenerCalls != 1 {
		t.Fatalf("post-arm stateChanged: preListener calls = %d, want still 1", preListenerCalls)
	}
	if listenerCalls != 2 {
		t.Fatalf("post-arm stateChanged: listener calls = %d, want 2", listenerCalls)
	}
}

func TestEmitMCPServerStatesSnapshot(t *testing.T) {
	t.Parallel()
	mgr := mcpFixtureManager(t)
	// Create a registry with MCP origins to verify they are NOT included
	registry := tool.NewRegistry(tool.ToolDef{
		Name: "mcp__fixture__echo",
		MCP:  tool.MCPProvenance{Server: "fixture", ToolName: "echo"},
	})
	rt := cliRuntime{
		cfg:        config.Config{MCP: config.MCPConfig{Enabled: true}},
		mcpManager: mgr,
		registry:   registry,
	}

	var got output.Event
	emitMCPServerStatesSnapshot(rt, output.SinkFunc(func(e output.Event) { got = e }))

	if got.Type != output.EventTypeMCPStatus {
		t.Fatalf("event type = %q, want %q", got.Type, output.EventTypeMCPStatus)
	}
	snap, ok := got.Payload.(output.MCPStatusEvent)
	if !ok {
		t.Fatalf("payload type = %T, want output.MCPStatusEvent", got.Payload)
	}
	if !snap.Enabled {
		t.Fatal("snapshot enabled = false, want true")
	}

	// Servers are populated
	srv, ok := snap.Servers["fixture"]
	if !ok {
		t.Fatalf("snapshot servers = %v, want fixture entry", snap.Servers)
	}
	if srv.State != string(mcp.ServerStatusConnected) {
		t.Fatalf("fixture state = %q, want %q", srv.State, mcp.ServerStatusConnected)
	}

	// Origins are empty (key difference from emitMCPStateSnapshot)
	if len(snap.Origins) != 0 {
		t.Errorf("snapshot origins = %v, want empty", snap.Origins)
	}
}

func TestEmitMCPStateSnapshot(t *testing.T) {
	t.Parallel()
	mgr := mcpFixtureManager(t)
	registry := tool.NewRegistry(mgr.ToolDefs()...)
	rt := cliRuntime{
		cfg:        config.Config{MCP: config.MCPConfig{Enabled: true}},
		mcpManager: mgr,
		registry:   registry,
	}

	var got output.Event
	emitMCPStateSnapshot(rt, output.SinkFunc(func(e output.Event) { got = e }))

	if got.Type != output.EventTypeMCPStatus {
		t.Fatalf("event type = %q, want %q", got.Type, output.EventTypeMCPStatus)
	}
	snap, ok := got.Payload.(output.MCPStatusEvent)
	if !ok {
		t.Fatalf("payload type = %T, want output.MCPStatusEvent", got.Payload)
	}
	if !snap.Enabled {
		t.Fatal("snapshot enabled = false, want true")
	}
	srv, ok := snap.Servers["fixture"]
	if !ok {
		t.Fatalf("snapshot servers = %v, want fixture entry", snap.Servers)
	}
	if srv.State != string(mcp.ServerStatusConnected) {
		t.Fatalf("fixture state = %q, want %q", srv.State, mcp.ServerStatusConnected)
	}
	if len(srv.Tools) != 6 {
		t.Fatalf("fixture advertised tools = %+v, want 6 registered tools", srv.Tools)
	}
	for i, want := range []string{"echo", "boom", "readonly_echo", "die", "sleep", "big_output"} {
		got := srv.Tools[i]
		if got.Name != want || got.Outcome != "registered" {
			t.Fatalf("fixture tool[%d] = %+v, want %s registered", i, got, want)
		}
	}
	if _, ok := snap.Origins["mcp__fixture__echo"]; !ok {
		t.Fatalf("snapshot origins = %v, want mcp__fixture__echo", snap.Origins)
	}
}

func TestConnectRuntimeMCPBlockingWaitsAndRegistersTools(t *testing.T) {
	t.Parallel()
	fixtureBin := buildMCPFixture(t)
	cfg := config.Config{
		MCP: config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"stall": {
					Enabled:        true,
					Command:        fixtureBin,
					Env:            mcpFixtureEnv(t, map[string]string{"STEINER_FIXTURE_STALL_HANDSHAKE": "1"}),
					ConnectTimeout: config.MustDuration("200ms"),
				},
				"good": {Enabled: true, Command: fixtureBin, Env: mcpFixtureEnv(t, nil)},
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	discard := output.SinkFunc(func(output.Event) {})
	mgr, producer := connectRuntimeMCP(ctx, cfg, nil, false, discard, io.Discard)
	defer mgr.Close() //nolint:errcheck

	// The blocking path waits for every server: the stall resolved to failed
	// and the good server connected before connectRuntimeMCP returned.
	if producer != nil {
		t.Fatal("blocking path returned a state producer, want nil")
	}
	states := mgr.ServerStates()
	if got := mcpServerStateByName(states, "stall"); got == nil || got.Status != mcp.ServerStatusFailed {
		t.Fatalf("stall state = %+v, want failed after blocking connect", got)
	}
	if got := mcpServerStateByName(states, "good"); got == nil || got.Status != mcp.ServerStatusConnected {
		t.Fatalf("good state = %+v, want connected after blocking connect", got)
	}

	// The blocking path freezes the complete tool list, so the registry the
	// `steiner tools` command renders includes the connected server's tools.
	registry := tool.NewRegistry(mgr.ToolDefs()...)
	for _, want := range []string{"mcp__good__echo", "mcp__good__boom"} {
		if _, ok := registry.Get(want); !ok {
			t.Fatalf("registry missing %q; names: %v", want, registry.Names())
		}
	}
}

func TestConnectRuntimeMCPAsyncReturnsBeforeServersResolve(t *testing.T) {
	fixtureBin := buildMCPFixture(t)
	cfg := config.Config{
		MCP: config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"stall": {
					Enabled:        true,
					Command:        fixtureBin,
					Env:            mcpFixtureEnv(t, map[string]string{"STEINER_FIXTURE_STALL_HANDSHAKE": "1"}),
					ConnectTimeout: config.MustDuration("30s"),
				},
				"good": {Enabled: true, Command: fixtureBin, Env: mcpFixtureEnv(t, nil)},
			},
		},
	}

	mgr, producer := connectRuntimeMCP(context.Background(), cfg, nil, true, output.SinkFunc(func(output.Event) {}), io.Discard)
	defer mgr.Close() //nolint:errcheck

	if producer == nil {
		t.Fatal("async path returned no state producer, want one")
	}
	// The async path returns before the stall resolves: it must still be
	// connecting, and the TUI paints while the connect proceeds.
	states := mgr.ServerStates()
	if got := mcpServerStateByName(states, "stall"); got == nil || got.Status != mcp.ServerStatusConnecting {
		t.Fatalf("stall state = %+v, want still connecting", got)
	}
}

func TestSessionRunnerRunWaitsForMCPInitAndRegistersDefs(t *testing.T) {
	t.Parallel()
	fixtureBin := buildMCPFixture(t)

	// Gate the stall server's launch instead of relying on it losing a startup
	// race: Connect builds each server command (and calls WrapFn) before that
	// server's connect timeout starts, so a wrap that blocks keeps the stall
	// server from timing out until this test lets it run.
	stallAtGate := make(chan struct{})
	stallGate := make(chan struct{})
	var atGateOnce, openOnce sync.Once
	openGate := func() { openOnce.Do(func() { close(stallGate) }) }
	wrap := func(cmd *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
		// The stall server is the one configured with the "stall" argument.
		if len(cmd.Args) > 1 && cmd.Args[1] == "stall" {
			atGateOnce.Do(func() { close(stallAtGate) })
			<-stallGate
		}
		cmd.Env = append(cmd.Env, extraEnv...)
		return cmd, nil
	}

	mgr := mcp.Connect(context.Background(), config.MCPConfig{
		Enabled: true,
		Servers: map[string]config.MCPServerConfig{
			"stall": {
				Enabled:        true,
				Command:        fixtureBin,
				Args:           []string{"stall"},
				Env:            mcpFixtureEnv(t, map[string]string{"STEINER_FIXTURE_STALL_HANDSHAKE": "1"}),
				ConnectTimeout: config.MustDuration("300ms"),
			},
			"good": {Enabled: true, Command: fixtureBin, Env: mcpFixtureEnv(t, nil)},
		},
	}, config.LimitsConfig{}, wrap, mcp.ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
	defer mgr.Close() //nolint:errcheck
	// Registered after mgr.Close so it runs first on the way out: a connect
	// goroutine still parked at the gate must be released before shutdown.
	defer openGate()

	// Wait until the stall server is parked at the gate, so releasing it below
	// deterministically starts its connect timeout rather than racing it.
	select {
	case <-stallAtGate:
	case <-time.After(5 * time.Second):
		t.Fatal("stall server never reached the launch gate")
	}

	// The interactive registry is built before all servers resolve. Fast servers
	// may already have contributed defs by construction time; the important
	// invariant is that Run() waits for every server and (re-)registers all defs.
	registry := runtimeRegistryWithSinkAndMode(registryTestConfig(), t.TempDir(), nil, false, nil, nil, mgr, nil)

	// Wait for the good server to connect while the stall server is still gated:
	// the manager holds the good server's defs (published with its connected
	// state) and none from the stall server, whose handshake has not started.
	deadline := time.Now().Add(5 * time.Second)
	for {
		states := mgr.ServerStates()
		good := mcpServerStateByName(states, "good")
		stall := mcpServerStateByName(states, "stall")
		if good != nil && good.Status == mcp.ServerStatusConnected && stall != nil && stall.Status == mcp.ServerStatusConnecting {
			break
		}
		if stall != nil && stall.Status != mcp.ServerStatusConnecting {
			t.Fatalf("stall resolved to %q before good connected; states=%+v", stall.Status, states)
		}
		if time.Now().After(deadline) {
			t.Fatalf("good server never connected while stall was connecting; states=%+v", states)
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, name := range mcpToolNames(mgr.ToolDefs()) {
		if strings.HasPrefix(name, "mcp__stall__") {
			t.Fatalf("manager registered %q while the stall server was still gated; defs: %v", name, mcpToolNames(mgr.ToolDefs()))
		}
	}

	producer := &mcpStateProducer{}
	snapshots := 0
	producer.setListener(func() { snapshots++ })

	rt := cliRuntime{
		// No such model: runner.Run fails fast right after the MCP init, which
		// keeps this test off the provider and discovery paths.
		cfg:        config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{DefaultModel: "nope", ActiveOrchestratorModel: "nope"}}},
		registry:   registry,
		mcpManager: mgr,
		mcpState:   producer,
	}
	sr := sessionRunner{runner: cliRunner{runtime: rt}, mcpInit: &mcpInitOnce{}}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// The good server is connected, so start the stall server and time Run from
	// just before the release: the stall server's 300ms connect timeout begins at
	// the release, so a Run that skipped the wait would return almost
	// immediately. Sampling the clock before the release means preemption in
	// between only lengthens the measurement, never shortens it.
	runStart := time.Now()
	openGate()
	if _, err := sr.Run(ctx, interactive.RunInput{}); err == nil {
		t.Fatal("Run() error = nil, want fast failure after MCP init")
	}
	if elapsed := time.Since(runStart); elapsed < 240*time.Millisecond {
		t.Fatalf("Run() returned %v after the gate release, want it to wait for the stalling server (300ms connect timeout)", elapsed)
	}

	// Both servers resolved: stall failed, good connected.
	states := mgr.ServerStates()
	if got := mcpServerStateByName(states, "stall"); got == nil || got.Status != mcp.ServerStatusFailed {
		t.Fatalf("stall state = %+v, want failed after Run", got)
	}
	if got := mcpServerStateByName(states, "good"); got == nil || got.Status != mcp.ServerStatusConnected {
		t.Fatalf("good state = %+v, want connected after Run", got)
	}

	// The good server's defs were registered in place during Run, with no
	// duplicates: exactly one def per tool.
	for _, want := range []string{"mcp__good__echo", "mcp__good__boom"} {
		if _, ok := registry.Get(want); !ok {
			t.Fatalf("registry missing %q after Run; names: %v", want, registry.Names())
		}
	}
	if got := mcpRegistryToolNames(registry); len(got) != len(mgr.ToolDefs()) {
		t.Fatalf("registry MCP defs = %v, want exactly the manager's %v", got, mcpToolNames(mgr.ToolDefs()))
	}

	// The producer was armed after WaitInit + registration: one snapshot.
	if snapshots != 1 {
		t.Fatalf("producer emitted %d snapshots, want 1", snapshots)
	}
}

func TestPruneWorktreesOnExitSkipsActiveRun(t *testing.T) {
	oldTimeout := worktreeCleanupJoinTimeout
	worktreeCleanupJoinTimeout = 10 * time.Millisecond
	defer func() { worktreeCleanupJoinTimeout = oldTimeout }()

	started := make(chan struct{})
	release := make(chan struct{})
	sess, err := interactive.NewSession(interactive.Dependencies{
		Runner: &blockedCleanupTestRunner{started: started, release: release},
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		if !sess.WaitRuns(context.Background()) {
			t.Error("WaitRuns returned false after releasing blocked run")
		}
	}()
	if err := sess.Handle(context.Background(), interactive.SubmitPrompt{Text: "blocked"}); err != nil {
		t.Fatalf("Handle(SubmitPrompt): %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("submitted prompt did not start")
	}

	pruned := false
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		pruned = true
		return 1, nil
	})
	plan.Request()
	var got output.Event
	rt := &cliRuntime{
		worktreeCleanup: plan,
		events:          output.SinkFunc(func(event output.Event) { got = event }),
	}
	cmd := &cobra.Command{}
	cmd.SetErr(&bytes.Buffer{})

	start := time.Now()
	pruneWorktreesOnExitWith(context.Background(), cmd.ErrOrStderr(), sess, rt)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("pruneWorktreesOnExitWith took %v, want prompt return", elapsed)
	}
	if pruned {
		t.Fatal("prune called while an active run was still finishing")
	}
	if got.Type != output.EventTypeContextDiagnostics {
		t.Fatalf("event type = %q, want %q", got.Type, output.EventTypeContextDiagnostics)
	}
	payload, ok := got.Payload.(output.ContextSessionHealthEvent)
	if !ok {
		t.Fatalf("payload type = %T, want output.ContextSessionHealthEvent", got.Payload)
	}
	if len(payload.Notes) != 1 || !strings.Contains(payload.Notes[0], "worktree cleanup: skipped because an active run was still finishing") {
		t.Fatalf("warning notes = %v, want active-run cleanup warning", payload.Notes)
	}
}

func TestPruneWorktreesOnExitWithoutIntent(t *testing.T) {
	pruned := false
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		pruned = true
		return 2, nil
	})
	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&stderr)

	pruneWorktreesOnExitWith(context.Background(), cmd.ErrOrStderr(), nil, &cliRuntime{worktreeCleanup: plan})

	if pruned {
		t.Fatal("prune called without cleanup intent")
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestPruneWorktreesOnExitReportsCount(t *testing.T) {
	pruned := 0
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		pruned++
		return 2, nil
	})
	plan.Request()
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&stderr)

	pruneWorktreesOnExitWith(context.Background(), cmd.ErrOrStderr(), sess, &cliRuntime{worktreeCleanup: plan})

	if pruned != 1 {
		t.Fatalf("prune calls = %d, want 1", pruned)
	}
	if got, want := stderr.String(), "\nCleaned up 2 worktree(s).\n\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestPruneWorktreesOnExitReportsWarning(t *testing.T) {
	wantErr := errors.New("prune failed")
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		return 0, wantErr
	})
	plan.Request()
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	var got output.Event
	cmd := &cobra.Command{}
	cmd.SetErr(&bytes.Buffer{})
	rt := &cliRuntime{
		worktreeCleanup: plan,
		events: output.SinkFunc(func(event output.Event) {
			got = event
		}),
	}

	pruneWorktreesOnExitWith(context.Background(), cmd.ErrOrStderr(), sess, rt)

	if got.Type != output.EventTypeContextDiagnostics {
		t.Fatalf("event type = %q, want %q", got.Type, output.EventTypeContextDiagnostics)
	}
	payload, ok := got.Payload.(output.ContextSessionHealthEvent)
	if !ok {
		t.Fatalf("payload type = %T, want output.ContextSessionHealthEvent", got.Payload)
	}
	if len(payload.Notes) != 1 || !strings.Contains(payload.Notes[0], "worktree cleanup: prune failed") {
		t.Fatalf("warning notes = %v, want cleanup error", payload.Notes)
	}
}

// blockingHistoryWriter blocks Record until release is closed, then signals
// recordDone. It lets a test hold a tracked history write open across shutdown.
type blockingHistoryWriter struct {
	recordStarted chan struct{}
	release       chan struct{}
	recordDone    chan struct{}
	startedOnce   sync.Once
	doneOnce      sync.Once
}

func (w *blockingHistoryWriter) Record(string) error {
	w.startedOnce.Do(func() { close(w.recordStarted) })
	<-w.release
	w.doneOnce.Do(func() { close(w.recordDone) })
	return nil
}

func (w *blockingHistoryWriter) Load() ([]string, error) { return nil, nil }

func TestAwaitSessionRunsWaitsForTrackedHistoryWrite(t *testing.T) {
	oldTimeout := sessionRunDrainTimeout
	sessionRunDrainTimeout = 5 * time.Second
	defer func() { sessionRunDrainTimeout = oldTimeout }()

	writer := &blockingHistoryWriter{
		recordStarted: make(chan struct{}),
		release:       make(chan struct{}),
		recordDone:    make(chan struct{}),
	}
	sess, err := interactive.NewSession(interactive.Dependencies{HistoryWriter: writer})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	var releaseOnce sync.Once
	releaseWrite := func() { releaseOnce.Do(func() { close(writer.release) }) }
	defer func() {
		releaseWrite()
		if !sess.WaitRuns(context.Background()) {
			t.Error("WaitRuns returned false after releasing the tracked write")
		}
	}()

	if err := sess.Handle(context.Background(), interactive.RecordPromptHistory{Text: "tracked"}); err != nil {
		t.Fatalf("Handle(RecordPromptHistory): %v", err)
	}
	select {
	case <-writer.recordStarted:
	case <-time.After(time.Second):
		t.Fatal("RecordPromptHistory did not reach HistoryWriter.Record")
	}

	cmd := &cobra.Command{}
	cmd.SetErr(&bytes.Buffer{})
	var got output.Event
	rt := &cliRuntime{events: output.SinkFunc(func(event output.Event) { got = event })}

	awaitDone := make(chan struct{})
	go func() {
		awaitSessionRuns(cmd, sess, rt)
		close(awaitDone)
	}()

	// The tracked write is still blocked, so awaitSessionRuns must not return.
	// A shutdown that skipped the run drain would close awaitDone immediately,
	// while a correct one stays blocked until releaseWrite frees the write below.
	select {
	case <-awaitDone:
		t.Fatal("awaitSessionRuns returned while the tracked history write was still pending")
	case <-time.After(200 * time.Millisecond):
	}

	releaseWrite()

	select {
	case <-awaitDone:
	case <-time.After(time.Second):
		t.Fatal("awaitSessionRuns did not return after the tracked write was released")
	}
	select {
	case <-writer.recordDone:
	default:
		t.Fatal("awaitSessionRuns returned before the tracked history write completed")
	}
	if got.Type != "" {
		t.Fatalf("awaitSessionRuns emitted %v on a clean drain, want no warning", got)
	}
}

func TestAwaitSessionRunsReportsTimeoutOnStuckWrite(t *testing.T) {
	oldTimeout := sessionRunDrainTimeout
	sessionRunDrainTimeout = 20 * time.Millisecond
	defer func() { sessionRunDrainTimeout = oldTimeout }()

	writer := &blockingHistoryWriter{
		recordStarted: make(chan struct{}),
		release:       make(chan struct{}),
		recordDone:    make(chan struct{}),
	}
	sess, err := interactive.NewSession(interactive.Dependencies{HistoryWriter: writer})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	var releaseOnce sync.Once
	releaseWrite := func() { releaseOnce.Do(func() { close(writer.release) }) }
	defer func() {
		releaseWrite()
		if !sess.WaitRuns(context.Background()) {
			t.Error("WaitRuns returned false after releasing the stuck write")
		}
	}()

	if err := sess.Handle(context.Background(), interactive.RecordPromptHistory{Text: "stuck"}); err != nil {
		t.Fatalf("Handle(RecordPromptHistory): %v", err)
	}
	select {
	case <-writer.recordStarted:
	case <-time.After(time.Second):
		t.Fatal("RecordPromptHistory did not reach HistoryWriter.Record")
	}

	cmd := &cobra.Command{}
	cmd.SetErr(&bytes.Buffer{})
	var got output.Event
	rt := &cliRuntime{events: output.SinkFunc(func(event output.Event) { got = event })}

	start := time.Now()
	awaitSessionRuns(cmd, sess, rt)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("awaitSessionRuns took %v with a stuck write, want a bounded return", elapsed)
	}
	if got.Type != output.EventTypeContextDiagnostics {
		t.Fatalf("event type = %q, want %q", got.Type, output.EventTypeContextDiagnostics)
	}
	payload, ok := got.Payload.(output.ContextSessionHealthEvent)
	if !ok {
		t.Fatalf("payload type = %T, want output.ContextSessionHealthEvent", got.Payload)
	}
	if len(payload.Notes) != 1 || !strings.Contains(payload.Notes[0], "session shutdown") {
		t.Fatalf("warning notes = %v, want session shutdown warning", payload.Notes)
	}
}

func TestRunInteractiveSessionDrainsTrackedWorkBeforeClose(t *testing.T) {
	oldTimeout := sessionRunDrainTimeout
	sessionRunDrainTimeout = 5 * time.Second
	defer func() { sessionRunDrainTimeout = oldTimeout }()

	oldRun := runTeaProgram
	oldQuit := quitTeaProgram
	t.Cleanup(func() {
		runTeaProgram = oldRun
		quitTeaProgram = oldQuit
	})
	// The stub returns immediately, so its goroutine cancels the session context
	// and shutdown proceeds to the tracked-work drain.
	runTeaProgram = func(*tea.Program) (tea.Model, error) { return nil, tea.ErrProgramKilled }
	quitTeaProgram = func(*tea.Program) {}

	writer := &blockingHistoryWriter{
		recordStarted: make(chan struct{}),
		release:       make(chan struct{}),
		recordDone:    make(chan struct{}),
	}
	sess, err := interactive.NewSession(interactive.Dependencies{HistoryWriter: writer})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	var releaseOnce sync.Once
	releaseWrite := func() { releaseOnce.Do(func() { close(writer.release) }) }
	defer releaseWrite()

	if err := sess.Handle(context.Background(), interactive.RecordPromptHistory{Text: "tracked"}); err != nil {
		t.Fatalf("Handle(RecordPromptHistory): %v", err)
	}
	select {
	case <-writer.recordStarted:
	case <-time.After(time.Second):
		t.Fatal("RecordPromptHistory did not reach HistoryWriter.Record")
	}

	var closed atomic.Bool
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	rt := &cliRuntime{
		events:  output.NoopSink{},
		closeFn: func() error { closed.Store(true); return nil },
	}

	done := make(chan error, 1)
	go func() { done <- runInteractiveSession(cmd, sess, nil, rt) }()

	// While the tracked write is blocked the runtime must stay open: the drain is
	// still waiting. If shutdown omitted or reordered the drain, closeRuntime
	// would already have run here.
	select {
	case err := <-done:
		t.Fatalf("runInteractiveSession returned (%v) before the tracked write finished", err)
	case <-time.After(50 * time.Millisecond):
	}
	if closed.Load() {
		t.Fatal("closeRuntime ran before the tracked write finished; drain is not wired before close")
	}

	releaseWrite()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runInteractiveSession error = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runInteractiveSession did not return after the tracked write was released")
	}
	if !closed.Load() {
		t.Fatal("closeRuntime did not run after the tracked write finished")
	}
}

func mcpRegistryToolNames(registry *tool.Registry) []string {
	var names []string
	for _, name := range registry.Names() {
		if strings.HasPrefix(name, "mcp__") {
			names = append(names, name)
		}
	}
	return names
}

func mcpToolNames(defs []tool.ToolDef) []string {
	names := make([]string, 0, len(defs))
	for _, def := range defs {
		names = append(names, def.Name)
	}
	return names
}

func mcpServerStateByName(states []mcp.ServerState, name string) *mcp.ServerState {
	for i := range states {
		if states[i].Name == name {
			return &states[i]
		}
	}
	return nil
}

func TestMCPInitOnceConcurrentRunsShareOneAttempt(t *testing.T) {
	t.Parallel()
	fixtureBin := buildMCPFixture(t)
	mgr := mcp.Connect(context.Background(), config.MCPConfig{
		Enabled: true,
		Servers: map[string]config.MCPServerConfig{
			"stall": {
				Enabled:        true,
				Command:        fixtureBin,
				Env:            mcpFixtureEnv(t, map[string]string{"STEINER_FIXTURE_STALL_HANDSHAKE": "1"}),
				ConnectTimeout: config.MustDuration("10s"),
			},
			"good": {Enabled: true, Command: fixtureBin, Env: mcpFixtureEnv(t, nil)},
		},
	}, config.LimitsConfig{}, nil, mcp.ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
	defer mgr.Close() //nolint:errcheck

	registry := runtimeRegistryWithSinkAndMode(registryTestConfig(), t.TempDir(), nil, false, nil, nil, mgr, nil)

	producer := &mcpStateProducer{}
	rt := cliRuntime{
		cfg:        config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{DefaultModel: "nope", ActiveOrchestratorModel: "nope"}}},
		registry:   registry,
		mcpManager: mgr,
		mcpState:   producer,
	}

	init := &mcpInitOnce{}

	// Both callers wait on the same initialization; the second waits for the
	// first attempt to finish before it may retry.
	var wg sync.WaitGroup
	var firstErr, secondErr error
	wg.Add(2)

	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		firstErr = init.wait(ctx, rt)
	}()

	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		secondErr = init.wait(ctx, rt)
	}()

	wg.Wait()

	// The stall server outlives both contexts, so each caller observes its own
	// timeout and neither attempt is final.
	if firstErr == nil || secondErr == nil {
		t.Fatalf("wait errors = (%v, %v), want a timeout error for both callers", firstErr, secondErr)
	}
	if init.done {
		t.Fatal("cancelled attempts marked the initialization done, want retryable")
	}

	// Error path means producer was NOT armed (stays unarmed indefinitely)
	// Verify by checking armed state indirectly: call stateChanged and verify
	// it only triggers preListener, not listener
	if producer.preListener == nil {
		// Setup a listener to verify it's not called
		preListenerCalled := false
		listenerCalled := false
		producer.setPreListener(func() { preListenerCalled = true })
		producer.setListener(func() { listenerCalled = true })
		producer.stateChanged()
		if listenerCalled {
			t.Fatal("listener was called after error path, want producer to stay unarmed")
		}
		if !preListenerCalled {
			t.Fatal("preListener was not called, want states-only mode on error path")
		}
	}
}

type blockedCleanupTestRunner struct {
	started chan struct{}
	release chan struct{}
}

func (r *blockedCleanupTestRunner) Run(context.Context, interactive.RunInput) (interactive.RunResult, error) {
	close(r.started)
	<-r.release
	return interactive.RunResult{}, nil
}

func (r *blockedCleanupTestRunner) CompactWithLineage(_ context.Context, conversation []agent.Message, _ agent.ConversationLineage, _ agent.LastMainRequest, _ []provider.ToolSpec, _ string) ([]agent.Message, bool, bool, error) {
	return conversation, false, true, nil
}

// lastRequestContents joins the message contents of the most recent provider
// request.
func lastRequestContents(t *testing.T, p *fakeProvider) string {
	t.Helper()
	if len(p.requests) == 0 {
		t.Fatal("provider received no request")
	}
	var contents []string
	for _, message := range p.requests[len(p.requests)-1].Messages {
		contents = append(contents, message.Content)
	}
	return strings.Join(contents, "\n")
}

// TestSessionRunnerForwardsNilStaticSkillNames proves the interactive adapter
// never populates the static skill set: driving the same cliRunner through
// sessionRunner (whose Run and CompactWithLineage pass nil skill names) omits a
// skill that the same runner includes when the name is passed explicitly.
func TestSessionRunnerForwardsNilStaticSkillNames(t *testing.T) {
	skillsRoot := filepath.Join(t.TempDir(), ".config", "steiner", "skills")
	mustMkdirAll(t, filepath.Join(skillsRoot, "review"))
	writeFile(t, filepath.Join(skillsRoot, "review", "SKILL.md"), "review skill instructions")

	providerStub := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "answer"}, FinishReason: "stop"},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "answer"}, FinishReason: "stop"},
	}}
	runner := cliRunner{
		runtime: cliRuntime{
			cfg:      testRuntimeConfig("test-model"),
			provider: providerStub,
			registry: tool.NewRegistry(),
			workDir:  t.TempDir(),
			homeDir:  filepath.Dir(filepath.Dir(filepath.Dir(skillsRoot))),
			events:   output.NoopSink{},
		},
	}
	adapter := sessionRunner{runner: runner}
	conversation := []agent.Message{{Role: agent.MessageRoleUser, Content: "fix the bug"}}

	if _, err := adapter.Run(context.Background(), interactive.RunInput{Conversation: conversation}); err != nil {
		t.Fatalf("sessionRunner.Run() error = %v", err)
	}
	if got := lastRequestContents(t, providerStub); strings.Contains(got, "review skill instructions") {
		t.Fatalf("interactive Run forwarded static skill names; request included skill content:\n%s", got)
	}

	// Control: the same cliRunner with an explicit skill name does include it,
	// so the omission above proves the nil forwarding, not a missing skill.
	if _, err := runner.RunWithHooks(context.Background(), conversation, []string{"review"}, runHooks{}); err != nil {
		t.Fatalf("cliRunner.RunWithHooks() error = %v", err)
	}
	if got := lastRequestContents(t, providerStub); !strings.Contains(got, "review skill instructions") {
		t.Fatalf("control run missing static skill content:\n%s", got)
	}
}

func TestWireInteractiveRunnerSetsHostGitPolicy(t *testing.T) {
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	runner := wireInteractiveRunner(cliRuntime{}, sess)
	options := runner.newDelegateDeps(runnerSetup{}, nil, nil, nil, "").HostGitOptions
	if !options.DisableHooksAndFSMonitor {
		t.Fatal("interactive runner did not enable host Git hardening")
	}
	if options.Env == nil {
		t.Fatal("interactive runner did not preserve host environment")
	}
}

func TestSessionRunnerReturnsTokenCountAndStopReason(t *testing.T) {
	providerStub := &fakeProvider{responses: []provider.ChatResponse{
		{
			Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "answer"},
			FinishReason: "stop",
			Usage:        &provider.UsageStats{CompletionTokens: 7, TotalTokens: 7},
		},
	}}
	adapter := sessionRunner{runner: cliRunner{runtime: cliRuntime{
		cfg:      testRuntimeConfig("test-model"),
		provider: providerStub,
		registry: tool.NewRegistry(),
		workDir:  t.TempDir(),
		homeDir:  t.TempDir(),
		events:   output.NoopSink{},
	}}}
	result, err := adapter.Run(context.Background(), interactive.RunInput{Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("sessionRunner.Run() error = %v", err)
	}
	if result.TokenCount != 7 || result.StopReason != agent.StopReasonComplete {
		t.Fatalf("result = {TokenCount:%d StopReason:%q}, want {7 %q}", result.TokenCount, result.StopReason, agent.StopReasonComplete)
	}
}

func TestSessionRunnerForwardsExactDelegationGroupScope(t *testing.T) {
	t.Parallel()
	supervisor := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	explicit, releaseExplicit := supervisor.OpenGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
	cfg := testRuntimeConfig("test-model")
	cfg.SubAgent.Enabled = true
	cfg.SubAgent.MaxParallel = 1
	// This test asserts group-scope forwarding, not context budgeting, so give it
	// room for the parent prompt instead of tuning the shared fixture.
	model := cfg.Models.Definitions["test-model"]
	model.Advanced.Limits.ContextWindow = 200_000
	cfg.Models.Definitions["test-model"] = model
	script := newAsyncScript("scope forwarding")
	script.parent = []func(provider.ChatRequest) provider.ChatResponse{
		step(toolCallsResponse(subAgentCall("call-group", "scope forwarding", "interactive-group"))),
		step(textResponse("done")),
	}
	rt := cliRuntime{
		cfg: cfg, provider: script, registry: tool.NewRegistry(), workDir: t.TempDir(), homeDir: t.TempDir(), events: output.NoopSink{},
		delegationSupervisor:   supervisor,
		providerFactory:        func(provider.ResolvedModel, string) (provider.Provider, error) { return script, nil },
		delegationSessionStore: delegation.NewSessionStore(), delegationCacheKeyStore: delegation.NewCacheKeyStore(),
		delegationActiveController: delegation.NewActiveController(),
	}
	// Registered after the temp dirs above so these run before their removal
	// (cleanups are LIFO): the scripted child parks on its gate, and while it
	// lives its tool-call trace file is open, which Windows cannot delete.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if report := supervisor.Shutdown(ctx, delegation.CancelCauseUser); len(report.Unjoined) > 0 {
			t.Errorf("children still running after shutdown: %+v", report.Unjoined)
		}
	})
	t.Cleanup(func() { script.release("scope forwarding") })
	t.Cleanup(releaseExplicit)
	result, err := (sessionRunner{runner: cliRunner{runtime: rt, runMode: "interactive"}}).Run(context.Background(), interactive.RunInput{
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "dispatch"}}, DelegationGroupScope: explicit,
	})
	if err != nil {
		t.Fatalf("sessionRunner.Run() error = %v", err)
	}
	if result.StopReason != agent.StopReasonComplete {
		t.Fatalf("stop reason = %q, want complete", result.StopReason)
	}
	recvStarted(t, script, "scope forwarding")
	if got := supervisor.SnapshotGroupLedger(explicit).Names; len(got) != 1 || got[0] != "interactive-group" {
		t.Fatalf("explicit scope names = %v, want [interactive-group]", got)
	}
}
