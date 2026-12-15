package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

func TestRunWithRunSignals(t *testing.T) {
	runErr := errors.New("run failed")
	tests := []struct {
		name            string
		skip            bool
		fnErr           error
		wantNotifyCalls int
		wantStopCalls   int
		wantDerivedCtx  bool
	}{
		{name: "default installs and tears down the signal handler", wantNotifyCalls: 1, wantStopCalls: 1, wantDerivedCtx: true},
		{name: "default tears down the signal handler on run error", fnErr: runErr, wantNotifyCalls: 1, wantStopCalls: 1, wantDerivedCtx: true},
		{name: "opt out runs with the caller context and no handler", skip: true, wantNotifyCalls: 0, wantStopCalls: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			type markerKey struct{}
			parent := context.WithValue(context.Background(), markerKey{}, "parent")
			derived := context.WithValue(parent, markerKey{}, "derived")

			var notifyCalls, stopCalls, stopDuringFn int
			var gotParent, fnCtx context.Context
			var gotSignals []os.Signal
			notify := func(ctx context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
				notifyCalls++
				gotParent = ctx
				gotSignals = signals
				return derived, func() { stopCalls++ }
			}
			result, err := runWithRunSignals(parent, tc.skip, notify, func(ctx context.Context) (runResult, error) {
				fnCtx = ctx
				stopDuringFn = stopCalls
				return runResult{TokenCount: 42}, tc.fnErr
			})

			if !errors.Is(err, tc.fnErr) {
				t.Fatalf("error = %v, want %v", err, tc.fnErr)
			}
			if result.TokenCount != 42 {
				t.Fatalf("result.TokenCount = %d, want 42 propagated from fn", result.TokenCount)
			}
			if notifyCalls != tc.wantNotifyCalls {
				t.Fatalf("notify calls = %d, want %d", notifyCalls, tc.wantNotifyCalls)
			}
			if stopCalls != tc.wantStopCalls {
				t.Fatalf("stop calls = %d, want %d", stopCalls, tc.wantStopCalls)
			}
			if stopDuringFn != 0 {
				t.Fatalf("stop calls during fn = %d, want 0 (deferred until fn returns)", stopDuringFn)
			}
			if tc.wantDerivedCtx {
				if fnCtx != derived {
					t.Fatal("fn context = caller context, want the notifier-derived context")
				}
				if gotParent != parent {
					t.Fatal("notify parent = wrong context, want the caller context")
				}
				if len(gotSignals) != 1 || gotSignals[0] != os.Interrupt {
					t.Fatalf("notify signals = %v, want [os.Interrupt]", gotSignals)
				}
			} else if fnCtx != parent {
				t.Fatal("fn context = notifier-derived context, want the unchanged caller context")
			}
		})
	}
}

func TestBuildRunRequestUsesCapturedDelegationGroupScope(t *testing.T) {
	supervisor := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	explicitScope, releaseExplicitscope := supervisor.OpenGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
	t.Cleanup(releaseExplicitscope)
	runner := cliRunner{runtime: cliRuntime{delegationSupervisor: supervisor}}
	setup := runnerSetup{delegationGroupScope: explicitScope}
	deps := runner.newDelegateDeps(setup, nil, nil, nil, "")
	if deps.GroupScope != explicitScope {
		t.Fatalf("DelegateDeps.GroupScope = %q, want explicit scope %q", deps.GroupScope, explicitScope)
	}

	request := buildRunRequest(runner, setup, tool.NewRegistry(), nil, runHooks{})
	if request.Sealer != supervisor || request.GroupScope != explicitScope {
		t.Fatalf("request Sealer/GroupScope = %v/%q, want the supervisor and %q", request.Sealer, request.GroupScope, explicitScope)
	}
	testJob := func(id, group string) delegation.ChildJob {
		return delegation.ChildJob{AgentID: id, Group: group, GroupScope: explicitScope, Execute: func(context.Context) (tool.ExecutionResult, error) {
			return tool.ExecutionResult{}, nil
		}}
	}
	if _, _, err := supervisor.Spawn(agent.WithToolBatchID(context.Background(), "batch-explicit#1"), testJob("first", "group-a")); err != nil {
		t.Fatalf("first group spawn: %v", err)
	}
	request.Sealer.SealGroupBatch(request.GroupScope, "batch-explicit#1")
	if _, _, err := supervisor.Spawn(agent.WithToolBatchID(context.Background(), "batch-explicit#1"), testJob("second", "group-b")); err == nil {
		t.Fatal("spawn accepted after callback sealed batch")
	}
}

func TestBuildRunRequestForwardsCurrentTransportSession(t *testing.T) {
	currentSessionID := "session-before-clear"
	runner := cliRunner{sessionIDFn: func() string { return currentSessionID }}

	first := buildRunRequest(runner, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	if first.TransportSession != currentSessionID {
		t.Fatalf("first request TransportSession = %q, want %q", first.TransportSession, currentSessionID)
	}

	currentSessionID = "session-after-clear"
	second := buildRunRequest(runner, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	if second.TransportSession != currentSessionID {
		t.Fatalf("second request TransportSession = %q, want %q", second.TransportSession, currentSessionID)
	}
	if second.TransportSession == first.TransportSession {
		t.Fatalf("rotated TransportSession = %q, want a distinct session key", second.TransportSession)
	}
}

func TestBuildRunRequestWithoutSupervisorHasNilSealer(t *testing.T) {
	request := buildRunRequest(cliRunner{}, runnerSetup{delegationGroupScope: "chosen"}, tool.NewRegistry(), nil, runHooks{})
	if request.Sealer != nil {
		t.Fatalf("Sealer = %#v, want a nil interface (not a typed-nil supervisor)", request.Sealer)
	}
	if request.GroupScope != "chosen" {
		t.Fatalf("GroupScope = %q, want chosen", request.GroupScope)
	}
}

func TestBuildRunRequestDelegationParallelism(t *testing.T) {
	for _, tt := range []struct {
		name              string
		enabled           bool
		width             int
		wantMax           int
		wantMaxDelegation int
	}{
		{name: "enabled", enabled: true, width: 5, wantMax: 5, wantMaxDelegation: 99},
		{name: "disabled", enabled: false, width: 5, wantMax: 5, wantMaxDelegation: 99},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := cliRunner{runtime: cliRuntime{cfg: config.Config{
				SubAgent: config.SubAgentConfig{Enabled: tt.enabled, MaxParallel: 99},
				Limits:   config.LimitsConfig{MaxParallelTools: tt.width},
			}}}
			reg := tool.NewRegistry(tool.ToolDef{Name: "read", ParallelSafe: true})
			req := buildRunRequest(r, runnerSetup{}, reg, nil, runHooks{})
			if req.ParallelClassOf == nil {
				t.Fatal("ParallelClassOf = nil, want set")
			}
			if req.MaxParallelTools != tt.wantMax {
				t.Fatalf("MaxParallelTools = %d, want %d", req.MaxParallelTools, tt.wantMax)
			}
			if req.MaxParallelDelegations != tt.wantMaxDelegation {
				t.Fatalf("MaxParallelDelegations = %d, want %d", req.MaxParallelDelegations, tt.wantMaxDelegation)
			}
			if got := req.ParallelClassOf("sub_agent"); got != agent.ParallelClassDelegation {
				t.Fatalf("ParallelClassOf(sub_agent) = %v, want ParallelClassDelegation (delegation tool name)", got)
			}
			if got := req.ParallelClassOf("read"); got != agent.ParallelClassTool {
				t.Fatalf("ParallelClassOf(read) = %v, want ParallelClassTool (registry-marked parallel-safe)", got)
			}
		})
	}
}

func TestBuildRunRequestSnapshotsVisionCapabilities(t *testing.T) {
	flag := func(v bool) *bool { return &v }
	shared := agent.NewVisionCapabilities(false)
	shared.SetDerived("known", agent.VisionCapable)
	shared.LatchIncapable("latched")
	live := config.EffectiveModelAssignments{DefaultModel: "known", ActiveOrchestratorModel: "known"}
	r := cliRunner{
		runtime: cliRuntime{
			cfg: config.Config{
				SubAgent: config.SubAgentConfig{Enabled: true},
				Models: config.ModelsConfig{
					Definitions: map[string]config.ModelConfig{
						"known":     {Provider: "local", ID: "known-id", Vision: flag(true)},
						"text-only": {Provider: "local", ID: "text-id", Vision: flag(false)},
					},
					Effective: live,
				},
			},
			imageStore:         agent.NewImageStore(t.TempDir()),
			visionCapabilities: shared,
		},
		currentEffective: func() config.EffectiveModelAssignments { return live },
	}

	first := buildRunRequest(r, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	if first.VisionCapabilities == nil {
		t.Fatal("first request vision capabilities = nil, want snapshot")
	}
	if first.VisionCapabilities == shared {
		t.Fatal("first request shares vision capabilities with runtime")
	}
	if !first.VisionCapabilities.SubAgentConfigured() {
		t.Fatal("first request vision routing = false, want live capable route")
	}
	if got := first.VisionCapabilities.Get("known"); got != agent.VisionCapable {
		t.Fatalf("first request known capability = %v, want VisionCapable", got)
	}
	if got := first.VisionCapabilities.Get("latched"); got != agent.VisionIncapable {
		t.Fatalf("first request latched capability = %v, want VisionIncapable", got)
	}

	if !first.VisionCapabilities.TakeNotify("latched") {
		t.Fatal("first request notification = false, want true")
	}
	if shared.TakeNotify("latched") {
		t.Fatal("shared notification repeated after first request")
	}
	if !first.VisionCapabilities.LatchIncapable("runtime-latched") {
		t.Fatal("first request runtime latch = false, want true")
	}

	shared.SetVisionRoute(false, "")
	if !first.VisionCapabilities.SubAgentConfigured() {
		t.Fatal("first request vision capabilities changed after runtime update")
	}

	second := buildRunRequest(r, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	if second.VisionCapabilities == nil {
		t.Fatal("second request vision capabilities = nil, want snapshot")
	}
	if second.VisionCapabilities == shared {
		t.Fatal("second request shares vision capabilities with runtime")
	}
	if !second.VisionCapabilities.SubAgentConfigured() {
		t.Fatal("second request vision routing = false, want recomputed live capable route")
	}
	if got := second.VisionCapabilities.Get("runtime-latched"); got != agent.VisionIncapable {
		t.Fatalf("second request runtime-latched capability = %v, want VisionIncapable", got)
	}
	if second.VisionCapabilities.TakeNotify("latched") {
		t.Fatal("second request repeated notification from first request")
	}

	live = config.EffectiveModelAssignments{DefaultModel: "text-only", ActiveOrchestratorModel: "text-only"}
	third := buildRunRequest(r, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	if third.VisionCapabilities.SubAgentConfigured() {
		t.Fatal("third request vision routing = true, want false after switching to an incapable route")
	}

	shared.LatchIncapable("known")
	live = config.EffectiveModelAssignments{DefaultModel: "known", ActiveOrchestratorModel: "known"}
	fourth := buildRunRequest(r, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	if fourth.VisionCapabilities.SubAgentConfigured() {
		t.Fatal("fourth request vision routing = true, want false for a latched incapable route")
	}
}

func TestBuildRunRequestLimitsModelCallTimeout(t *testing.T) {
	for _, tt := range []struct {
		name        string
		turnTimeout string
		wantTimeout time.Duration
	}{
		{name: "default 10m", turnTimeout: "10m", wantTimeout: 10 * time.Minute},
		{name: "custom 5m", turnTimeout: "5m", wantTimeout: 5 * time.Minute},
		{name: "zero disables", turnTimeout: "0s", wantTimeout: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			timeout := config.MustDuration(tt.turnTimeout)
			r := cliRunner{runtime: cliRuntime{cfg: config.Config{
				Limits: config.LimitsConfig{ModelCallTimeout: timeout},
			}}}
			req := buildRunRequest(r, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
			if req.Limits.ModelCallTimeout != tt.wantTimeout {
				t.Errorf("ModelCallTimeout = %v, want %v", req.Limits.ModelCallTimeout, tt.wantTimeout)
			}
		})
	}
}

// TestRunnerExecutorConfigPreparedOnce proves the parent executor and the
// delegation deps use the ExecutorConfig projected in prepareRun. A runtime
// config change after preparation must reach neither of them.
func TestRunnerExecutorConfigPreparedOnce(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	cfg := testRuntimeConfig("test-model")
	cfg.Paths = config.PathsConfig{BlockedPaths: []string{filepath.Join(workDir, "secrets")}}
	runner := cliRunner{
		runtime: cliRuntime{
			cfg:      cfg,
			provider: &fakeProvider{},
			registry: tool.NewRegistry(),
			workDir:  workDir,
			homeDir:  t.TempDir(),
		},
	}
	setup, err := runner.prepareRun(nil, nil)
	if err != nil {
		t.Fatalf("prepareRun() error = %v", err)
	}
	if !reflect.DeepEqual(setup.executorConfig, tool.ExecutorConfigFromConfig(cfg)) {
		t.Fatal("prepared executorConfig does not match the projection of the runtime config")
	}

	runner.runtime.cfg.Paths = config.PathsConfig{}

	registry := tool.NewRegistry(tool.ToolDef{
		Name:    "read",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	req := buildRunRequest(runner, setup, registry, nil, runHooks{})
	_, err = req.Executor.Execute(context.Background(), "read", "", map[string]any{"path": filepath.Join(workDir, "secrets", "key.txt")})
	var toolErr *tool.ToolExecutionError
	if !errors.As(err, &toolErr) || toolErr.Kind != "policy_denied" {
		t.Fatalf("parent Execute(read blocked path) error = %v, want policy_denied from the prepared paths", err)
	}

	deps := runner.newDelegateDeps(setup, nil, nil, nil, "")
	if !reflect.DeepEqual(deps.ExecutorConfig, setup.executorConfig) {
		t.Fatal("newDelegateDeps did not forward the prepared setup.executorConfig")
	}
}

// TestRunnerPrepareRunExtraRoots proves the runtime's extra roots reach the
// prepared executor config, so both the parent executor and delegation children
// accept paths in them. It also proves later mutation of the runtime slice
// cannot change the prepared config. With no roots configured, the same path is
// denied by the default policy.
func TestRunnerPrepareRunExtraRoots(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		setExtraRoots  bool
		wantExtraRoots int
		wantDenied     bool
	}{
		{name: "no extra roots keeps default policy", wantExtraRoots: 0, wantDenied: true},
		{name: "configured extra roots reach parent and child", setExtraRoots: true, wantExtraRoots: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workDir := t.TempDir()
			extra := t.TempDir()
			cfg := testRuntimeConfig("test-model")
			cfg.Paths = config.PathsConfig{ProjectRootOnly: true}
			var roots []string
			if tc.setExtraRoots {
				roots = []string{extra}
			}
			runner := cliRunner{
				runtime: cliRuntime{
					cfg:        cfg,
					provider:   &fakeProvider{},
					registry:   tool.NewRegistry(),
					workDir:    workDir,
					homeDir:    t.TempDir(),
					extraRoots: roots,
				},
			}
			setup, err := runner.prepareRun(nil, nil)
			if err != nil {
				t.Fatalf("prepareRun() error = %v", err)
			}
			if got := setup.executorConfig.ExtraRoots(); len(got) != tc.wantExtraRoots {
				t.Fatalf("prepared ExtraRoots() = %q, want %d entries", got, tc.wantExtraRoots)
			}
			if len(roots) > 0 {
				roots[0] = t.TempDir()
				if got := setup.executorConfig.ExtraRoots(); !reflect.DeepEqual(got, []string{extra}) {
					t.Fatalf("prepared ExtraRoots() = %q after source mutation, want [%q]", got, extra)
				}
			}

			registry := tool.NewRegistry(tool.ToolDef{
				Name:    "bash",
				Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
			})
			req := buildRunRequest(runner, setup, registry, nil, runHooks{})
			_, err = req.Executor.Execute(context.Background(), "bash", "", map[string]any{"cwd": extra})
			var toolErr *tool.ToolExecutionError
			denied := errors.As(err, &toolErr) && toolErr.Kind == "policy_denied"
			if tc.wantDenied && !denied {
				t.Fatalf("parent Execute(bash extra cwd) error = %v, want policy_denied", err)
			}
			if !tc.wantDenied && err != nil {
				t.Fatalf("parent Execute(bash extra cwd) error = %v, want success from extra roots", err)
			}

			deps := runner.newDelegateDeps(setup, nil, nil, nil, "")
			if !reflect.DeepEqual(deps.ExecutorConfig, setup.executorConfig) {
				t.Fatal("newDelegateDeps did not forward the prepared executorConfig")
			}
			if got := deps.ExecutorConfig.ExtraRoots(); len(got) != tc.wantExtraRoots {
				t.Fatalf("delegate ExecutorConfig.ExtraRoots() = %q, want %d entries", got, tc.wantExtraRoots)
			}
		})
	}
}

func TestNewDelegateDepsDelegationModelIsBaseResolvedModel(t *testing.T) {
	setup := runnerSetup{
		resolvedModel: provider.ResolvedModel{
			BackendModelID:           "override-model",
			ReasoningEffectiveEffort: "max",
			EffectiveLimits: provider.EffectiveLimits{
				ContextWindow:   32768,
				MaxOutputTokens: 4096,
			},
		},
		baseResolvedModel: provider.ResolvedModel{
			BackendModelID:           "base-model",
			ReasoningEffectiveEffort: "high",
			EffectiveLimits: provider.EffectiveLimits{
				ContextWindow:   32768,
				MaxOutputTokens: 2048,
			},
		},
	}

	deps := (cliRunner{}).newDelegateDeps(setup, nil, nil, nil, "")
	if deps.ResolvedModel.BackendModelID != "base-model" {
		t.Errorf("ResolvedModel.BackendModelID = %q, want base-model", deps.ResolvedModel.BackendModelID)
	}
	if deps.ResolvedModel.ReasoningEffectiveEffort != "high" {
		t.Errorf("ResolvedModel.ReasoningEffectiveEffort = %q, want high", deps.ResolvedModel.ReasoningEffectiveEffort)
	}
	if deps.MaxTokens != setup.resolvedModel.EffectiveLimits.MaxOutputTokens {
		t.Errorf("MaxTokens = %d, want %d", deps.MaxTokens, setup.resolvedModel.EffectiveLimits.MaxOutputTokens)
	}
}

func TestNewDelegateDepsHostGitPolicyIsExplicit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		runner   cliRunner
		expected bool
	}{
		{name: "default", runner: cliRunner{}},
		{name: "interactive", runner: cliRunner{disableHostGitHooks: true}, expected: true},
		{name: "oneshot", runner: cliRunner{runMode: "oneshot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.runner.newDelegateDeps(runnerSetup{}, nil, nil, nil, "").HostGitOptions
			if got.DisableHooksAndFSMonitor != tc.expected {
				t.Fatalf("DisableHooksAndFSMonitor = %t, want %t", got.DisableHooksAndFSMonitor, tc.expected)
			}
		})
	}
}

func TestNewDelegateDepsUsesSharedActiveController(t *testing.T) {
	controller := delegation.NewActiveController()
	r := cliRunner{runtime: cliRuntime{delegationActiveController: controller}}

	childCtx, err := registerChild(controller, "child-1", context.Background(), delegation.AgentTypeCode, delegation.CodeWorktree{})
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	first := r.newDelegateDeps(runnerSetup{}, nil, nil, nil, "")
	second := r.newDelegateDeps(runnerSetup{}, nil, nil, nil, "")
	if first.ActiveController != controller || second.ActiveController != controller {
		t.Fatal("newDelegateDeps did not return the process-lifetime active controller")
	}
	if !slices.Equal(controller.ActiveAgentIDs(), []string{"child-1"}) {
		t.Fatalf("active agents after delegate deps rebuilds = %v, want [child-1]", controller.ActiveAgentIDs())
	}
	if err := childCtx.Err(); err != nil {
		t.Fatalf("child context canceled before test cancellation: %v", err)
	}
}

type childCancelObservation struct {
	quiet   bool
	discard bool
}

type completionCapture chan agent.SubAgentCompletion

func (c completionCapture) DeliverCompletions(cs []agent.SubAgentCompletion) {
	for _, completion := range cs {
		c <- completion
	}
}

// spawnBlockedChild runs a child through sup that blocks until its context is
// cancelled. The returned channel yields what the supervisor and controller
// recorded for the child at the moment cancellation reached it. The capture
// sink is returned so callers that install another sink can restore it.
func spawnBlockedChild(t *testing.T, sup *delegation.Supervisor, controller *delegation.ActiveController, id string) (<-chan childCancelObservation, completionCapture) {
	t.Helper()
	started := make(chan struct{})
	discard := make(chan bool, 1)
	completions := make(completionCapture, 1)
	sup.SetCompletionSink(completions)
	if _, _, err := sup.Spawn(context.Background(), delegation.ChildJob{
		AgentID:   id,
		AgentType: delegation.AgentTypeCode,
		Execute: func(ctx context.Context) (tool.ExecutionResult, error) {
			close(started)
			<-ctx.Done()
			discard <- controller.DiscardRequested(id)
			return tool.ExecutionResult{}, ctx.Err()
		},
	}); err != nil {
		t.Fatalf("Spawn() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	observed := make(chan childCancelObservation, 1)
	go func() {
		d := <-discard
		observed <- childCancelObservation{quiet: (<-completions).Quiet, discard: d}
	}()
	return observed, completions
}

func TestDelegationCancellerReportsFinishedDelegate(t *testing.T) {
	tests := []struct {
		name      string
		delivered bool
		want      []string
	}{
		{"finished and undelivered", false, []string{"already finished", "worktree retained"}},
		{"finished and delivered", true, []string{"no active delegate"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controller := delegation.NewActiveController()
			sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, Controller: controller})
			completions := make(completionCapture, 1)
			sup.SetCompletionSink(completions)
			if _, _, err := sup.Spawn(context.Background(), delegation.ChildJob{
				AgentID:      "child-1",
				AgentType:    delegation.AgentTypeCode,
				ParentCallID: "call-1",
				Execute:      func(context.Context) (tool.ExecutionResult, error) { return tool.ExecutionResult{}, nil },
			}); err != nil {
				t.Fatalf("Spawn() error = %v", err)
			}
			select {
			case <-completions:
			case <-time.After(5 * time.Second):
				t.Fatal("child did not complete")
			}
			if tt.delivered {
				sup.MarkDelivered([]string{"call-1"})
			}
			err := (delegationCanceller{s: sup}).CancelAgent("child-1", true)
			if err == nil {
				t.Fatal("CancelAgent() error = nil, want feedback")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("CancelAgent() error = %v, want it to contain %q", err, want)
				}
			}
			if controller.DiscardRequested("child-1") {
				t.Fatal("late cancellation requested discard")
			}
		})
	}
}

func TestDelegationCancellerRecordsUserCause(t *testing.T) {
	tests := []struct {
		name   string
		cancel func(delegationCanceller) error
	}{
		{name: "cancel agent", cancel: func(c delegationCanceller) error { return c.CancelAgent("child-1", true) }},
		{name: "cancel all", cancel: func(c delegationCanceller) error { return c.CancelAll() }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			controller := delegation.NewActiveController()
			sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, Controller: controller})
			observed, _ := spawnBlockedChild(t, sup, controller, "child-1")

			if err := tc.cancel(delegationCanceller{s: sup}); err != nil {
				t.Fatalf("cancel error = %v", err)
			}
			select {
			case got := <-observed:
				if !got.quiet {
					t.Fatal("cancellation was not recorded as a user cause (completion not quiet)")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("child was not cancelled")
			}
		})
	}
}

func TestDelegationCancellerRequestsDiscard(t *testing.T) {
	controller := delegation.NewActiveController()
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, Controller: controller})
	observed, _ := spawnBlockedChild(t, sup, controller, "child-1")

	if err := (delegationCanceller{s: sup}).CancelAgent("child-1", true); err != nil {
		t.Fatalf("CancelAgent() error = %v", err)
	}
	if got := <-observed; !got.discard {
		t.Fatal("CancelAgent(discard=true) did not request worktree discard")
	}
}

func TestDelegationCancellerWithoutSupervisor(t *testing.T) {
	if err := (delegationCanceller{}).CancelAgent("child-1", false); err == nil {
		t.Error("CancelAgent() with nil supervisor returned nil error")
	}
	if err := (delegationCanceller{}).CancelAll(); err == nil {
		t.Error("CancelAll() with nil supervisor returned nil error")
	}
}

func TestNewDelegateDepsWiresSupervisorAndRuntimeChildEvents(t *testing.T) {
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	var runtimeEvents, perRunEvents []output.Event
	runtimeSink := output.SinkFunc(func(e output.Event) { runtimeEvents = append(runtimeEvents, e) })
	perRunSink := output.SinkFunc(func(e output.Event) { perRunEvents = append(perRunEvents, e) })
	r := cliRunner{runtime: cliRuntime{delegationSupervisor: sup, events: runtimeSink}}

	deps := r.newDelegateDeps(runnerSetup{}, perRunSink, nil, nil, "")
	if deps.Supervisor != sup {
		t.Error("newDelegateDeps did not pass the runtime supervisor")
	}
	deps.ChildEvents.Emit(output.NewConfigWarningEvent("child"))
	deps.Events.Emit(output.NewConfigWarningEvent("parent"))
	if len(runtimeEvents) != 1 || len(perRunEvents) != 1 {
		t.Fatalf("runtime sink got %d events, per-run sink got %d; want 1 each", len(runtimeEvents), len(perRunEvents))
	}
}

func TestNewDelegateDepsUsesCurrentEffectiveAssignments(t *testing.T) {
	frozen := config.EffectiveModelAssignments{ProfileName: "default", DefaultModel: "base"}
	live := config.EffectiveModelAssignments{
		ProfileName:             "fast",
		DefaultModel:            "fast",
		Advisor:                 "advisor-fast",
		SubAgents:               map[string]string{"code": "code-fast", string(delegation.AgentTypeVision): "vision-fast"},
		OneShot:                 map[string]string{"plan": "plan-fast"},
		WorkflowHandoff:         map[string]string{"implement": "handoff-fast"},
		ActiveOrchestratorModel: "active",
	}
	r := cliRunner{
		runtime:          cliRuntime{cfg: config.Config{Models: config.ModelsConfig{Effective: frozen}}},
		currentEffective: func() config.EffectiveModelAssignments { return live },
	}

	deps := r.newDelegateDeps(runnerSetup{}, nil, nil, nil, "")
	if deps.CurrentEffectiveModelAssignments == nil {
		t.Fatal("CurrentEffectiveModelAssignments accessor not wired")
	}
	if got := deps.CurrentEffectiveModelAssignments(); !reflect.DeepEqual(got, live) {
		t.Fatalf("CurrentEffectiveModelAssignments() = %#v, want %#v", got, live)
	}
	if !reflect.DeepEqual(deps.Config.Models.Effective, live) {
		t.Fatalf("delegate effective assignments = %#v, want %#v", deps.Config.Models.Effective, live)
	}
	got := deps.Config.Models.Effective
	if got.ProfileName != "fast" || got.DefaultModel != "fast" || got.Advisor != "advisor-fast" {
		t.Fatalf("delegate general assignments = %#v, want live profile/default/advisor", got)
	}
	if got.SubAgents["code"] != "code-fast" || got.SubAgents[string(delegation.AgentTypeVision)] != "vision-fast" {
		t.Fatalf("delegate sub-agent assignments = %#v, want live code and vision models", got.SubAgents)
	}
	if got.OneShot["plan"] != "plan-fast" {
		t.Fatalf("delegate oneshot assignments = %#v, want live plan model", got.OneShot)
	}
	if got.WorkflowHandoff["implement"] != "handoff-fast" {
		t.Fatalf("delegate workflow handoff assignments = %#v, want live implement model", got.WorkflowHandoff)
	}
	if got.ActiveOrchestratorModel != "active" || got.DefaultModel == got.ActiveOrchestratorModel {
		t.Fatalf("delegate active/default models = %q/%q, want distinct active/default assignments", got.ActiveOrchestratorModel, got.DefaultModel)
	}
	if !reflect.DeepEqual(r.runtime.cfg.Models.Effective, frozen) {
		t.Fatalf("runtime effective assignments changed: got %#v, want %#v", r.runtime.cfg.Models.Effective, frozen)
	}
}

func TestToProviderConversationPreservesTurn(t *testing.T) {
	messages := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "hello", Turn: 4},
		{
			Role:    agent.MessageRoleAssistant,
			Content: "world",
			ToolCalls: []agent.ToolCall{
				{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "file.txt"}},
			},
			Turn: 5,
		},
		{
			Role:       agent.MessageRoleTool,
			Content:    "result",
			ToolCallID: "call_1",
			Turn:       5,
		},
	}

	got := toProviderConversation(messages)
	if len(got) != len(messages) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(messages))
	}
	for i, message := range got {
		if message.Turn != messages[i].Turn {
			t.Fatalf("message %d turn = %d, want %d", i, message.Turn, messages[i].Turn)
		}
	}
	if got[2].ToolCallID != "call_1" {
		t.Fatalf("tool call id = %q, want call_1", got[2].ToolCallID)
	}
	if got[0].Role != provider.MessageRoleUser || got[1].Role != provider.MessageRoleAssistant || got[2].Role != provider.MessageRoleTool {
		t.Fatalf("roles preserved incorrectly: %#v", got)
	}
}

func TestToProviderConversationSanitizesDanglingToolCalls(t *testing.T) {
	messages := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "hello", Turn: 4},
		{
			Role:    agent.MessageRoleAssistant,
			Content: "searching",
			ToolCalls: []agent.ToolCall{
				{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "a.txt"}},
			},
			Turn: 5,
		},
		{Role: agent.MessageRoleTool, Content: "wrong result", ToolCallID: "other", Turn: 5},
		{Role: agent.MessageRoleAssistant, Content: "retrying", Turn: 6},
	}

	got := toProviderConversation(messages)
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3", len(got))
	}
	if len(got[1].ToolCalls) != 0 {
		t.Fatalf("got[1].ToolCalls = %#v, want cleared dangling tool calls", got[1].ToolCalls)
	}
	if got[2].Role != provider.MessageRoleAssistant || got[2].Content != "retrying" {
		t.Fatalf("got[2] = %#v, want trailing assistant preserved", got[2])
	}
}

func TestToProviderConversationPreservesPairedToolResults(t *testing.T) {
	messages := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "hello", Turn: 4},
		{
			Role:    agent.MessageRoleAssistant,
			Content: "searching",
			ToolCalls: []agent.ToolCall{
				{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "a.txt"}},
			},
			Turn: 5,
		},
		{Role: agent.MessageRoleTool, Content: "file contents", ToolCallID: "call_1", Turn: 5},
		{Role: agent.MessageRoleAssistant, Content: "done", Turn: 6},
	}

	got := toProviderConversation(messages)
	if len(got) != 4 {
		t.Fatalf("len(got) = %d, want 4", len(got))
	}
	if len(got[1].ToolCalls) != 1 {
		t.Fatalf("got[1].ToolCalls = %#v, want paired tool call preserved", got[1].ToolCalls)
	}
	if got[2].Role != provider.MessageRoleTool || got[2].ToolCallID != "call_1" {
		t.Fatalf("got[2] = %#v, want paired tool result preserved", got[2])
	}
}

// stubProvider satisfies provider.Provider for testing.
type stubProvider struct{}

func (stubProvider) ChatCompletion(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, nil
}
func (stubProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, nil
}
func (stubProvider) SupportsUsageStats() bool { return false }

type noopSink struct{}

func (noopSink) Emit(output.Event) {}

func TestBuildActiveRegistry_DelegateNotRegistered_WhenEnabled(t *testing.T) {
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	subAgentCfg := config.SubAgentConfig{Enabled: true}
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	found := false
	foundFollowUp := false
	for _, n := range reg.Names() {
		if n == "delegate" {
			found = true
		}
		if n == delegation.FollowUpToolName {
			foundFollowUp = true
		}
	}
	if found {
		t.Errorf("delegate tool found in registry after removal; should not be registered; got %v", reg.Names())
	}
	if !foundFollowUp {
		t.Errorf("follow_up tool not found in registry when sub_agent.enabled=true; got %v", reg.Names())
	}

	// base registry must not be polluted
	for _, n := range base.Names() {
		if n == "delegate" || n == delegation.FollowUpToolName {
			t.Errorf("delegation tool %q leaked into base registry", n)
		}
	}
}

func TestBuildActiveRegistry_SpecializedToolsPresent_WhenEnabled(t *testing.T) {
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	subAgentCfg := config.SubAgentConfig{Enabled: true}
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	names := reg.Names()
	nameSet := make(map[string]bool, len(names))
	for _, n := range names {
		nameSet[n] = true
	}

	// Sub-agent tool consolidates all agent types (research and vision are excluded
	// when not configured, but the sub_agent tool is still present with reduced enum).
	if !nameSet[delegation.SubAgentToolName] {
		t.Errorf("sub_agent tool not found in registry; got %v", names)
	}
}

func TestBuildActiveRegistry_WebSearchAbsent_WhenNoSearcher(t *testing.T) {
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	subAgentCfg := config.SubAgentConfig{Enabled: true}
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	for _, n := range reg.Names() {
		if n == "web_search" {
			t.Errorf("web_search should not be in registry when no search backend configured")
		}
	}
}

func TestBuildActiveRegistry_WebSearchPresent_WhenSubAgentDisabled(t *testing.T) {
	searcher, err := builtin.NewSearxngSearcher("http://localhost:8080")
	if err != nil {
		t.Fatalf("NewSearxngSearcher() error = %v", err)
	}
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, config.SubAgentConfig{Enabled: false}, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, searcher)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	if _, ok := reg.Get("web_search"); !ok {
		t.Errorf("web_search missing from registry when sub-agent delegation is disabled; got %v", reg.Names())
	}
	if _, ok := base.Get("web_search"); ok {
		t.Errorf("web_search leaked into base registry; got %v", base.Names())
	}
}

func TestBuildActiveRegistry_ResearchAbsent_WhenNoSearcher(t *testing.T) {
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	subAgentCfg := config.SubAgentConfig{Enabled: true}
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	for _, n := range reg.Names() {
		if n == "research" {
			t.Errorf("research agent should not be in registry when no search backend configured")
		}
	}
}

func TestBuildActiveRegistry_DelegateAbsent_WhenDisabled(t *testing.T) {
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	subAgentCfg := config.SubAgentConfig{Enabled: false}
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	for _, n := range reg.Names() {
		if n == "delegate" || n == delegation.FollowUpToolName {
			t.Errorf("delegation tool %q present in registry when sub_agent.enabled=false", n)
		}
	}
}

func TestBuildActiveRegistry_DisabledReturnsSamePointer(t *testing.T) {
	base := tool.NewRegistry()
	subAgentCfg := config.SubAgentConfig{Enabled: false}
	cfg := config.Config{}
	reg, err := buildActiveRegistry(base, subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}
	if reg != base {
		t.Error("expected same registry pointer when sub_agent disabled")
	}
}

func TestBuildActiveRegistry_AdvisorPresent_WhenEnabled(t *testing.T) {
	base := tool.NewRegistry(tool.ToolDef{Name: "bash", Description: "run bash"})
	advisorCfg := config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 2}
	cfg := config.Config{
		Providers: map[string]config.ProviderConfig{
			"testprov": {Type: config.ProviderTypeOpenAICompat, BaseURL: "http://localhost:11434/v1"},
		},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{Advisor: "advisor-alias"},
			Definitions: map[string]config.ModelConfig{
				"advisor-alias": {Provider: "testprov", ID: "advisor-model"},
			},
		},
	}

	reg, err := buildActiveRegistry(base, config.SubAgentConfig{}, advisorCfg, stubProvider{}, noopSink{}, "/tmp", "", provider.ResolvedModel{ProviderAlias: "testprov", EffectiveProviderType: config.ProviderTypeOpenAICompat}, 0, false, nil, cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	if _, ok := reg.Get(advisor.ToolName); !ok {
		t.Fatalf("advisor tool not found in registry; got %v", reg.Names())
	}
	if _, ok := base.Get(advisor.ToolName); ok {
		t.Fatalf("advisor tool leaked into base registry; got %v", base.Names())
	}
}

// TestAgentTypesSyncWithValidation ensures that the agent types in delegation.AllAgentTypes
// are in sync with config validation. This prevents drift between the two duplicated lists.
func TestAgentTypesSyncWithValidation(t *testing.T) {
	// Each agent type from delegation.AllAgentTypes should validate without error.
	for _, agentType := range delegation.AllAgentTypes() {
		t.Run(string(agentType), func(t *testing.T) {
			_, err := loadConfigWithSubAgentAgents(t, map[string]string{
				string(agentType): "default",
			})
			if err != nil {
				t.Fatalf("validation failed for agent type %q: %v", agentType, err)
			}
		})
	}

	t.Run("unknown_agent", func(t *testing.T) {
		_, err := loadConfigWithSubAgentAgents(t, map[string]string{
			"unknown_agent": "default",
		})
		if err == nil {
			t.Fatal("validation should have failed for unknown agent type, but got no error")
		}
		if !strings.Contains(err.Error(), `models.profiles["default"].sub_agents contains unknown agent type "unknown_agent"`) {
			t.Fatalf("error = %v, want unknown agent type validation error", err)
		}
	})
}

func loadConfigWithSubAgentAgents(t *testing.T, agents map[string]string) (config.Config, error) {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "steiner.yaml")
	var b strings.Builder
	b.WriteString("providers:\n  local:\n    type: openai_compat\n    base_url: http://localhost:11434/v1\nmodels:\n  definitions:\n    default:\n      provider: local\n      id: default\n  profiles:\n    default:\n      default_model: default\n      sub_agents:\n")
	for name, model := range agents {
		b.WriteString("        ")
		b.WriteString(name)
		b.WriteString(": ")
		b.WriteString(model)
		b.WriteString("\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return config.Load(config.LoadOptions{
		ProjectConfigPath: path,
		WorkingDir:        dir,
		HomeDir:           dir,
		ProjectTrust:      config.ProjectTrustTrusted,
	})
}

// Ensure delegation package's AgentRunner interface is satisfied by agent.Runner
// (compile-time check via assignment).
var _ delegation.AgentRunner = agent.NewRunner()

// failProvider is a provider stub that errors immediately on any call, so a
// sub-agent run triggered in tests exits without blocking.
type failProvider struct{}

func (failProvider) ChatCompletion(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, errors.New("fail")
}
func (failProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, errors.New("fail")
}
func (failProvider) SupportsUsageStats() bool { return false }

// TestBuildActiveRegistry_ModelResolverSetsReasoningEchoBack guards the fix for
// the sub-agent reasoning-echo regression: the modelResolver closure inside
// buildActiveRegistry must resolve with full discovery (not bare config
// resolution) so that ReasoningEchoBack is read from the models.dev cache.
// Without it, stripReasoningContent removes the field that
// interleaved-reasoning models (deepseek, kimi) require echoed back on every
// turn, causing a 400 on turn 2.
func TestBuildActiveRegistry_ModelResolverSetsReasoningEchoBack(t *testing.T) {
	// Write a minimal models.dev cache marking the test model as interleaved
	// reasoning (interleaved.field = "reasoning_content" → ReasoningEchoBack=true).
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	cacheDir := filepath.Join(cacheRoot, "steiner", "model-metadata")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	cacheJSON := `{"testprov":{"models":{"reasoning-model":{"interleaved":{"field":"reasoning_content"}}}}}`
	if err := os.WriteFile(filepath.Join(cacheDir, "models.dev.json"), []byte(cacheJSON), 0o644); err != nil {
		t.Fatalf("WriteFile(cache): %v", err)
	}
	// expires_at far in the future so LoadBestEffort skips the network refresh.
	metaJSON := `{"downloaded_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","url":"https://models.dev/api.json","schema_version":"1"}`
	if err := os.WriteFile(filepath.Join(cacheDir, "models.dev.meta.json"), []byte(metaJSON), 0o644); err != nil {
		t.Fatalf("WriteFile(meta): %v", err)
	}

	cfg := config.Config{
		Providers: map[string]config.ProviderConfig{
			"testprov": {Type: config.ProviderTypeOpenAICompat, BaseURL: "http://localhost:11434/v1"},
		},
		Models: config.ModelsConfig{
			Definitions: map[string]config.ModelConfig{
				"reasoning-alias": {Provider: "testprov", ID: "reasoning-model"},
			},
			Effective: config.EffectiveModelAssignments{SubAgents: map[string]string{
				string(delegation.AgentTypeExplore): "reasoning-alias",
			}},
		},
	}
	subAgentCfg := config.SubAgentConfig{
		Enabled: true,
	}

	// providerFactory captures the ResolvedModel passed by modelResolver and
	// returns a failProvider so the subsequent sub-agent run exits immediately.
	var capturedModel provider.ResolvedModel
	providerFactory := func(rm provider.ResolvedModel, _ string) (provider.Provider, error) {
		capturedModel = rm
		return failProvider{}, nil
	}

	reg, err := buildActiveRegistry(tool.NewRegistry(), subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, t.TempDir(), "", provider.ResolvedModel{}, 0, false, nil, cfg, providerFactory, nil, nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	toolDef, ok := reg.Get(delegation.SubAgentToolName)
	if !ok {
		t.Fatalf("sub_agent tool not in registry")
	}

	// Invoke the handler. modelResolver (and providerFactory) runs before the
	// agent run starts, so the capture happens even though the run fails fast.
	toolDef.Handler(context.Background(), subAgentTask("explore", "test", "test context", "result")) //nolint:errcheck

	if !capturedModel.ReasoningEchoBack {
		t.Error("modelResolver did not set ReasoningEchoBack: bare config resolution was used instead of full discovery")
	}
}

func TestBuildActiveRegistry_ModelResolverUsesRuntimeHTTPClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/show" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model_info": map[string]any{"general.context_length": 262144},
		})
	}))
	defer srv.Close()

	cfg := config.Config{
		Providers: map[string]config.ProviderConfig{
			"ollama": {Type: config.ProviderTypeOllama, BaseURL: srv.URL},
		},
		Models: config.ModelsConfig{
			Definitions: map[string]config.ModelConfig{
				"reasoning-alias": {Provider: "ollama", ID: "reasoning-model"},
			},
			Effective: config.EffectiveModelAssignments{SubAgents: map[string]string{
				string(delegation.AgentTypeExplore): "reasoning-alias",
			}},
		},
	}
	subAgentCfg := config.SubAgentConfig{
		Enabled: true,
	}

	var capturedModel provider.ResolvedModel
	providerFactory := func(rm provider.ResolvedModel, _ string) (provider.Provider, error) {
		capturedModel = rm
		return failProvider{}, nil
	}

	reg, err := buildActiveRegistry(tool.NewRegistry(), subAgentCfg, config.AdvisorConfig{}, stubProvider{}, noopSink{}, t.TempDir(), "", provider.ResolvedModel{}, 0, false, nil, cfg, providerFactory, srv.Client(), nil)
	if err != nil {
		t.Fatalf("buildActiveRegistry() error = %v", err)
	}

	toolDef, ok := reg.Get(delegation.SubAgentToolName)
	if !ok {
		t.Fatalf("sub_agent tool not in registry")
	}

	toolDef.Handler(context.Background(), subAgentTask("explore", "test", "test context", "result")) //nolint:errcheck

	if got, want := capturedModel.EffectiveLimits.ContextWindow, 262144; got != want {
		t.Fatalf("captured context window = %d, want %d", got, want)
	}
	if got, want := capturedModel.Facts.ContextWindow.Source, provider.FactSourceDiscovery; got != want {
		t.Fatalf("captured context window source = %q, want %q", got, want)
	}
}

func TestPromptAssemblyCarriesSandboxState(t *testing.T) {
	t.Run("sandbox active", func(t *testing.T) {
		cfg := config.Config{
			Sandbox: config.SandboxConfig{
				Enabled: true,
				HostMounts: []config.HostMount{
					{Path: "/host/ro", Mode: "ro"},
					{Path: "/host/rw", Mode: "rw"},
				},
			},
		}
		rt := cliRuntime{
			cfg:     cfg,
			sandbox: sandbox.New(cfg.Sandbox, config.PermissionsConfig{}, "/tmp", "/tmp", "/tmp", "/tmp/tmp"),
		}
		runner := cliRunner{runtime: rt}

		opts := runner.promptAssembly(nil, nil, prompt.ModelTokenBudget{}, config.ModelPrompts{})

		if !opts.SandboxEnabled {
			t.Error("AssemblyOptions.SandboxEnabled = false, want true when sandbox is active")
		}
		if got, want := opts.SandboxWritableMounts, []string{"/host/rw"}; !slices.Equal(got, want) {
			t.Errorf("AssemblyOptions.SandboxWritableMounts = %v, want %v", got, want)
		}
	})

	t.Run("sandbox bypassed", func(t *testing.T) {
		rt := cliRuntime{cfg: config.Config{Sandbox: config.SandboxConfig{Enabled: false}}}
		runner := cliRunner{runtime: rt}

		opts := runner.promptAssembly(nil, nil, prompt.ModelTokenBudget{}, config.ModelPrompts{})

		if opts.SandboxEnabled {
			t.Error("AssemblyOptions.SandboxEnabled = true, want false when sandbox is bypassed")
		}
		if len(opts.SandboxWritableMounts) != 0 {
			t.Errorf("AssemblyOptions.SandboxWritableMounts = %v, want empty when sandbox is bypassed", opts.SandboxWritableMounts)
		}
	})

	for _, servers := range []map[string]config.LSPServerConfig{nil, {}} {
		t.Run("LSP enabled without configured servers", func(t *testing.T) {
			runner := cliRunner{runtime: cliRuntime{cfg: config.Config{
				LSP: config.LSPConfig{Enabled: true, Servers: servers},
			}}}
			opts := runner.promptAssembly(nil, nil, prompt.ModelTokenBudget{}, config.ModelPrompts{})
			if opts.LSPEnabled {
				t.Error("AssemblyOptions.LSPEnabled = true, want false without configured LSP servers")
			}
		})
	}
}

func TestCliRunnerOrchestrationLevel(t *testing.T) {
	testCases := []struct {
		name                 string
		orchestrationLevelFn func() config.OrchestrationLevel
		configLevel          config.OrchestrationLevel
		want                 config.OrchestrationLevel
	}{
		{
			name:                 "prefers getter when set",
			orchestrationLevelFn: func() config.OrchestrationLevel { return config.OrchestrationLevelLow },
			configLevel:          config.OrchestrationLevelStandard,
			want:                 config.OrchestrationLevelLow,
		},
		{
			name:                 "falls back to config when getter nil",
			orchestrationLevelFn: nil,
			configLevel:          config.OrchestrationLevelLow,
			want:                 config.OrchestrationLevelLow,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			runner := cliRunner{
				runtime: cliRuntime{cfg: config.Config{
					SubAgent: config.SubAgentConfig{OrchestrationLevel: tc.configLevel},
				}},
				orchestrationLevelFn: tc.orchestrationLevelFn,
			}
			if got := runner.orchestrationLevel(); got != tc.want {
				t.Errorf("orchestrationLevel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPromptAssemblySetsOrchestrationLevelFromGetter(t *testing.T) {
	runner := cliRunner{
		runtime:              cliRuntime{cfg: config.Config{SubAgent: config.SubAgentConfig{OrchestrationLevel: config.OrchestrationLevelStandard}}},
		orchestrationLevelFn: func() config.OrchestrationLevel { return config.OrchestrationLevelLow },
	}

	opts := runner.promptAssembly(nil, nil, prompt.ModelTokenBudget{}, config.ModelPrompts{})

	if got, want := opts.OrchestrationLevel, config.OrchestrationLevelLow; got != want {
		t.Errorf("AssemblyOptions.OrchestrationLevel = %q, want %q", got, want)
	}
}

func TestPromptAssemblyCarriesStaticContextCache(t *testing.T) {
	cache := &prompt.StaticContextCache{}
	runner := cliRunner{
		staticContext: cache,
		sessionIDFn:   func() string { return "sess-42" },
	}

	opts := runner.promptAssembly(nil, nil, prompt.ModelTokenBudget{}, config.ModelPrompts{})

	if opts.CachedStaticContext != cache {
		t.Errorf("AssemblyOptions.CachedStaticContext = %p, want %p", opts.CachedStaticContext, cache)
	}
	if got, want := opts.StaticContextScope, "sess-42"; got != want {
		t.Errorf("AssemblyOptions.StaticContextScope = %q, want %q", got, want)
	}
}

// TestRunnerDelegateDepsCarryRuntimeSandboxState proves the production
// delegation-deps construction inside cliRunner.run threads the runtime sandbox
// state into delegated children. It drives a real cliRunner run that spawns an
// explore sub-agent, then inspects the child session the delegation handler
// saves. buildChildPrompt derives AssemblyOptions.SandboxEnabled and
// SandboxWritableMounts exclusively from DelegateDeps.SandboxEnabled and
// DelegateDeps.SandboxWritableMounts (via SubAgentHandlerDeps), so removing
// either wiring line in runner.go flips these
// fields and fails this test.
//
// The bypassed case is the real production shape where runtime.sandbox is a
// nil *sandbox.Sandbox (sandbox disabled via config/--unsafe, or
// unavailable): SandboxEnabled derives from
// `runtime.sandbox != nil && runtime.sandbox.Enabled()`, which is false for a
// nil pointer without any wrapper normalization.
func TestRunnerDelegateDepsCarryRuntimeSandboxState(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		sandboxCfg  config.SandboxConfig
		sb          *sandbox.Sandbox
		wantEnabled bool
		wantMounts  []string
	}{
		{
			name: "active sandbox",
			sandboxCfg: config.SandboxConfig{
				Enabled: true,
				HostMounts: []config.HostMount{
					{Path: "/host/ro", Mode: "ro"},
					{Path: "/host/rw1", Mode: "rw"},
					{Path: "/host/rw2", Mode: "rw"},
				},
			},
			sb:          sandbox.New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, "/tmp", "/tmp", "/tmp", "/tmp/tmp"),
			wantEnabled: true,
			wantMounts:  []string{"/host/rw1", "/host/rw2"},
		},
		{
			name:        "sandbox nil pointer (bypassed)",
			sandboxCfg:  config.SandboxConfig{Enabled: false},
			sb:          nil,
			wantEnabled: false,
			wantMounts:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var agentID string
			events := output.SinkFunc(func(event output.Event) {
				if event.Type != output.EventTypeDelegationStarted {
					return
				}
				if payload, ok := event.Payload.(output.DelegationStartedEvent); ok {
					agentID = payload.AgentID
				}
			})

			cfg := testRuntimeConfig("test-model")
			def := cfg.Models.Definitions["test-model"]
			def.Advanced.Limits.ContextWindow = 32768
			cfg.Models.Definitions["test-model"] = def
			cfg.Sandbox = tt.sandboxCfg
			cfg.SubAgent = config.SubAgentConfig{Enabled: true}
			sessions := delegation.NewSessionStore()
			runner := cliRunner{
				runtime: cliRuntime{
					cfg:                    cfg,
					provider:               &fakeProvider{responses: exploreDelegationResponses()},
					registry:               tool.NewRegistry(),
					workDir:                t.TempDir(),
					homeDir:                t.TempDir(),
					events:                 events,
					sandbox:                tt.sb,
					delegationSessionStore: sessions,
				},
				maxTurns: 4,
			}

			if _, err := runner.RunWithHooks(context.Background(), []agent.Message{{Role: agent.MessageRoleUser, Content: "delegate a task"}}, nil, runHooks{}); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if agentID == "" {
				t.Fatal("no delegation started event captured; explore sub-agent did not run")
			}
			session, ok := sessions.Get(agentID)
			if !ok {
				t.Fatalf("child session for agent %q not saved", agentID)
			}
			if got := session.Request.Prompt.SandboxEnabled; got != tt.wantEnabled {
				t.Errorf("child Prompt.SandboxEnabled = %v, want %v", got, tt.wantEnabled)
			}
			if got := session.Request.Prompt.SandboxWritableMounts; !slices.Equal(got, tt.wantMounts) {
				t.Errorf("child Prompt.SandboxWritableMounts = %v, want %v", got, tt.wantMounts)
			}
		})
	}
}

// exploreDelegationResponses returns the fake provider responses for a parent
// run that spawns one explore sub-agent: parent tool call, child answer, child
// summary turn, then the parent's final answer.
func exploreDelegationResponses() []provider.ChatResponse {
	return []provider.ChatResponse{
		{
			Message: provider.Message{
				Role: provider.MessageRoleAssistant,
				ToolCalls: []provider.ToolCall{
					{ID: "call_1", Name: delegation.SubAgentToolName, Arguments: subAgentTask("explore", "analyze", "codebase", "findings")},
				},
			},
			FinishReason: "tool_calls",
		},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "child answer"}, FinishReason: "stop"},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "child summary"}, FinishReason: "stop"},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "parent answer"}, FinishReason: "stop"},
	}
}

// TestRunnerDelegateDepsCarrySandboxTmpDir verifies the composition root feeds
// the runtime sandbox tmp dir into DelegateDeps so child executors (here the
// code sub-agent) can rewrite /tmp paths for mutate. With an active sandbox a
// child mutate on /tmp lands under the sandbox tmp dir; in --unsafe mode (nil
// sandbox) a mutate outside the project root is denied for lack of an approver.
func TestRunnerDelegateDepsCarrySandboxTmpDir(t *testing.T) {
	t.Parallel()
	workDir, _ := setupTestRepo(t)
	sandboxTmpDir := filepath.Join(workDir, "sandbox-tmp")
	mustMkdirAll(t, sandboxTmpDir)

	pp := tool.NewPathPolicy(workDir, config.PathsConfig{})
	baseRegistry := tool.NewRegistry(builtin.NewMutateTool(builtin.Env{WorkDir: workDir, PathPolicy: &pp}))

	// The unsafe case needs a path outside the project root that the remap cannot
	// rewrite: /tmp on Unix, so a composition-root bug that still passed a sandbox
	// tmp dir would land the file under sandboxTmpDir; an absolute temp path on
	// Windows, where /tmp has no volume and resolves inside the project instead.
	unsafePath := "/tmp/test-file"
	if runtime.GOOS == "windows" {
		unsafePath = filepath.Join(t.TempDir(), "test-file")
	}

	tests := []struct {
		name       string
		sandboxCfg config.SandboxConfig
		sb         *sandbox.Sandbox
		path       string
		// skipWindows names the POSIX dependency of this case, if any.
		skipWindows string
		wantLanded  bool
	}{
		{
			name:       "active sandbox passes tmp dir to child executor",
			sandboxCfg: config.SandboxConfig{Enabled: true},
			sb:         sandbox.New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, workDir, workDir, t.TempDir(), sandboxTmpDir),
			path:       "/tmp/test-file",
			// On Windows /tmp/test-file has no volume, so mutate resolves it inside
			// the project: the remap never applies and the write misses sandboxTmpDir.
			skipWindows: "the /tmp sandbox remap needs an absolute /tmp on windows",
			wantLanded:  true,
		},
		{
			name:       "unsafe mode passes no tmp dir",
			sandboxCfg: config.SandboxConfig{Enabled: false},
			sb:         nil,
			path:       unsafePath,
			wantLanded: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skipWindows != "" && runtime.GOOS == "windows" {
				t.Skip(tt.skipWindows)
			}
			var agentID string
			events := output.SinkFunc(func(event output.Event) {
				if event.Type != output.EventTypeDelegationStarted {
					return
				}
				if payload, ok := event.Payload.(output.DelegationStartedEvent); ok {
					agentID = payload.AgentID
				}
			})

			cfg := testRuntimeConfig("test-model")
			// The code sub-agent's system prompt plus sandbox preamble exceeds the
			// 4096-token default test context; widen it so the child run fits.
			def := cfg.Models.Definitions["test-model"]
			def.Advanced.Limits.ContextWindow = 32768
			cfg.Models.Definitions["test-model"] = def
			cfg.Sandbox = tt.sandboxCfg
			cfg.Paths = config.PathsConfig{ProjectRootOnly: true}
			cfg.SubAgent = config.SubAgentConfig{Enabled: true}
			sessions := delegation.NewSessionStore()
			runner := cliRunner{
				runtime: cliRuntime{
					cfg:                    cfg,
					provider:               &fakeProvider{responses: codeDelegationResponses()},
					registry:               baseRegistry,
					workDir:                workDir,
					homeDir:                t.TempDir(),
					events:                 events,
					sandbox:                tt.sb,
					delegationSessionStore: sessions,
				},
				maxTurns: 4,
			}

			if _, err := runner.RunWithHooks(context.Background(), []agent.Message{{Role: agent.MessageRoleUser, Content: "delegate a coding task"}}, nil, runHooks{}); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if agentID == "" {
				t.Fatal("no delegation started event captured; code sub-agent did not run")
			}
			session, ok := sessions.Get(agentID)
			if !ok {
				t.Fatalf("child session for agent %q not saved", agentID)
			}

			_, err := session.Request.Executor.Execute(context.Background(), "mutate", "", map[string]any{
				"operations": []any{
					map[string]any{"type": "create", "path": tt.path, "content": "hello\n"},
				},
			})
			if tt.wantLanded {
				if err != nil {
					t.Fatalf("Execute(mutate %s) error = %v", tt.path, err)
				}
				got, err := os.ReadFile(filepath.Join(sandboxTmpDir, "test-file"))
				if err != nil {
					t.Fatalf("read under sandbox tmp dir: %v", err)
				}
				if string(got) != "hello\n" {
					t.Errorf("file content = %q, want %q", string(got), "hello\n")
				}
				return
			}
			var execErr *tool.ToolExecutionError
			if !errors.As(err, &execErr) {
				t.Fatalf("Execute(mutate %s) error = %v, want *tool.ToolExecutionError policy_denied", tt.path, err)
			}
			if execErr.Kind != "policy_denied" {
				t.Fatalf("Execute(mutate %s) error kind = %q, want %q", tt.path, execErr.Kind, "policy_denied")
			}
		})
	}
}

// codeDelegationResponses returns the fake provider responses for a parent run
// that spawns one code sub-agent: parent tool call, child answer, child summary
// turn, then the parent's final answer.
func codeDelegationResponses() []provider.ChatResponse {
	return []provider.ChatResponse{
		{
			Message: provider.Message{
				Role: provider.MessageRoleAssistant,
				ToolCalls: []provider.ToolCall{
					{ID: "call_1", Name: delegation.SubAgentToolName, Arguments: subAgentTask("code", "write a file", "repo", "file")},
				},
			},
			FinishReason: "tool_calls",
		},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "child answer"}, FinishReason: "stop"},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "child summary"}, FinishReason: "stop"},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "parent answer"}, FinishReason: "stop"},
	}
}

//revive:disable-next-line context-as-argument
func registerChild(c *delegation.ActiveController, agentID string, parent context.Context, agentType delegation.AgentType, worktree delegation.CodeWorktree) (context.Context, error) {
	child, cancel := context.WithCancel(parent)
	if err := c.RegisterWithCancel(agentID, cancel, agentType, worktree); err != nil {
		cancel()
		return nil, err
	}
	return child, nil
}

func TestLoggingProviderForwardsStatefulTranscript(t *testing.T) {
	inner := statefulLoggingProvider{}
	wrapped := loggingProvider{inner: inner}
	if !provider.IsStatefulTranscript(wrapped) {
		t.Fatal("loggingProvider did not forward stateful transcript capability")
	}
}

type statefulLoggingProvider struct{}

func (statefulLoggingProvider) ChatCompletion(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, nil
}

func (statefulLoggingProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, nil
}

func (statefulLoggingProvider) SupportsUsageStats() bool { return true }
func (statefulLoggingProvider) StatefulTranscript() bool { return true }

func TestLoggingProviderWithEventSinkLeavesParentSinkUnchanged(t *testing.T) {
	t.Parallel()
	var got []output.Event
	parent := loggingProvider{inner: stubChatProvider{}, sink: output.SinkFunc(func(e output.Event) { got = append(got, e) })}
	scoped := parent.WithEventSink(func(sink output.EventSink) output.EventSink {
		return output.SinkFunc(func(e output.Event) { sink.Emit(output.WithAgentScope(e, "child-1")) })
	})

	if _, err := scoped.ChatCompletion(context.Background(), provider.ChatRequest{}); err != nil {
		t.Fatalf("scoped ChatCompletion: %v", err)
	}
	if _, err := parent.ChatCompletion(context.Background(), provider.ChatRequest{}); err != nil {
		t.Fatalf("parent ChatCompletion: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("events = %d, want 2", len(got))
	}
	if got[0].Scope.AgentID != "child-1" {
		t.Errorf("scoped event agent = %q, want child-1", got[0].Scope.AgentID)
	}
	if got[1].Scope.AgentID != "" {
		t.Errorf("parent event agent = %q, want empty", got[1].Scope.AgentID)
	}
}

type stubChatProvider struct{ provider.Provider }

func (stubChatProvider) ChatCompletion(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, nil
}

func TestLastUserPromptSkipsSubAgentResults(t *testing.T) {
	results := agent.Message{
		Role:    agent.MessageRoleUser,
		Source:  agent.MessageSourceSubAgentResult,
		Content: "<steiner-sub-agent-result agent_id=\"a\">x</steiner-sub-agent-result>\n\n<steiner-sub-agent-result agent_id=\"b\">y</steiner-sub-agent-result>",
	}
	completion := func(callID string) agent.SubAgentCompletion {
		return agent.SubAgentCompletion{ParentCallID: callID, AgentID: "agent-" + callID, AgentType: "code", Status: "completed", ObjectivePreview: "do it", Body: `{"status":"completed"}`}
	}
	// A delivery with results and an image has no user text, so it stays
	// unsourced and its content is the only cue that results arrived.
	resultsAndImage, ok := agent.BuildDeliveryMessage(agent.DeliveryParts{
		Completions: []agent.SubAgentCompletion{completion("call-1"), completion("call-2")},
		Images:      []agent.ImageBlock{{ID: "img-1", MediaType: "image/png", Data: "base64data"}},
	})
	if !ok {
		t.Fatal("BuildDeliveryMessage(results and image) = false, want true")
	}
	if resultsAndImage.Source != "" {
		t.Fatalf("delivery Source = %q, want empty with an image present", resultsAndImage.Source)
	}
	textAndImage, ok := agent.BuildDeliveryMessage(agent.DeliveryParts{
		Completions: []agent.SubAgentCompletion{completion("call-3")},
		UserText:    "the request",
		Images:      []agent.ImageBlock{{ID: "img-2", MediaType: "image/png", Data: "base64data"}},
	})
	if !ok {
		t.Fatal("BuildDeliveryMessage(text, results and image) = false, want true")
	}
	imageOnly, ok := agent.BuildDeliveryMessage(agent.DeliveryParts{
		Images: []agent.ImageBlock{{ID: "img-3", MediaType: "image/png", Data: "base64data"}},
	})
	if !ok {
		t.Fatal("BuildDeliveryMessage(image only) = false, want true")
	}
	tests := []struct {
		name string
		msgs []agent.Message
		want string
	}{
		{name: "real user last", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: " hi "}}, want: "hi"},
		{name: "results only", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}, {Role: agent.MessageRoleAssistant, Content: "ok"}, results}, want: "sub-agent results (2)"},
		{name: "recorded request text wins over the delivery wrapper", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: "Plan mode is active.\n\n<steiner-sub-agents-pending>code-1 (code, running)</steiner-sub-agents-pending>\n\nthe request", RequestText: "the request"}}, want: "the request"},
		{name: "legacy delivery content keeps only the user text", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: "<steiner-sub-agents-pending>code-1 (code, running)</steiner-sub-agents-pending>\n\nthe request"}}, want: "the request"},
		{name: "vision-routed image-only turn has no preview", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: "[Image img-1 - you cannot view images directly. A vision assistant examined it and reports:\nA red button]", VisionRouted: true}}, want: ""},
		{name: "vision-routed image and text turn previews the recorded text", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: "Review the attached mockup\n[Image img-1 - a vision assistant reports:\nA red button]", RequestText: "Review the attached mockup", VisionRouted: true}}, want: "Review the attached mockup"},
		{name: "image placeholder without recorded text has no preview", msgs: []agent.Message{{Role: agent.MessageRoleUser, Content: "[image img-1: /tmp/img.png 10x10 png 1KB]", VisionRouted: true}}, want: ""},
		{name: "results plus image delivery previews the results", msgs: []agent.Message{resultsAndImage}, want: "sub-agent results (2)"},
		{name: "results plus image and text delivery previews the text", msgs: []agent.Message{textAndImage}, want: "the request"},
		{name: "image-only delivery has no preview", msgs: []agent.Message{imageOnly}, want: ""},
		{name: "empty", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := lastUserPrompt(tt.msgs); got != tt.want {
				t.Errorf("lastUserPrompt = %q, want %q", got, tt.want)
			}
		})
	}
}
