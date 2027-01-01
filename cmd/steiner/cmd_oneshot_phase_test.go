package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
)

func TestNewPhaseRunnerFactoryCopiesParams(t *testing.T) {
	cmd := &cobra.Command{}
	flags := &cliFlags{}
	identity := oneshot.RunIdentity{ID: "run-one", Slug: "run-one"}
	var events evt.EventSink = evt.NoopSink{}
	sessionDate := prompt.NewSessionDate(time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC))
	baseline := agent.NewCacheBaselineStore()
	steers := agent.NewSteerQueue()
	params := phaseRunnerFactoryParams{
		sandboxStatus:      "active",
		sandboxDetail:      "sandbox detail",
		hostGitEnv:         []string{"GIT_DIR=/repo/.git"},
		cmd:                cmd,
		flags:              flags,
		rootDir:            "/tmp/project",
		identity:           identity,
		events:             events,
		sessionDate:        sessionDate,
		currentEffective:   func() config.EffectiveModelAssignments { return config.EffectiveModelAssignments{ProfileName: "fast"} },
		orchestrationLevel: func() config.OrchestrationLevel { return config.OrchestrationLevelLow },
		baseline:           baseline,
		steers:             steers,
	}

	got := newPhaseRunnerFactory(params)

	if got.sandboxStatus != params.sandboxStatus {
		t.Errorf("sandboxStatus = %q, want %q", got.sandboxStatus, params.sandboxStatus)
	}
	if got.sandboxDetail != params.sandboxDetail {
		t.Errorf("sandboxDetail = %q, want %q", got.sandboxDetail, params.sandboxDetail)
	}
	if !slices.Equal(got.hostGitEnv, params.hostGitEnv) {
		t.Errorf("hostGitEnv = %v, want %v", got.hostGitEnv, params.hostGitEnv)
	}
	if got.cmd != cmd {
		t.Error("cmd not copied")
	}
	if got.flags != flags {
		t.Error("flags not copied")
	}
	if got.rootDir != params.rootDir {
		t.Errorf("rootDir = %q, want %q", got.rootDir, params.rootDir)
	}
	if got.identity != identity {
		t.Errorf("identity = %#v, want %#v", got.identity, identity)
	}
	if got.events != events {
		t.Error("events not copied")
	}
	if got.sessionDate != sessionDate {
		t.Errorf("sessionDate = %v, want %v", got.sessionDate, sessionDate)
	}
	if got.baseline != baseline {
		t.Errorf("baseline = %p, want %p", got.baseline, baseline)
	}
	if got.steers != steers {
		t.Errorf("steers = %p, want %p", got.steers, steers)
	}
	if got.currentEffective == nil {
		t.Error("currentEffective callback is nil")
	}
	if got := got.currentEffective(); got.ProfileName != "fast" {
		t.Errorf("currentEffective().ProfileName = %q, want fast", got.ProfileName)
	}
	if got.orchestrationLevel == nil {
		t.Error("orchestrationLevel callback is nil")
	}
	if got := got.orchestrationLevel(); got != config.OrchestrationLevelLow {
		t.Errorf("orchestrationLevel() = %q, want %q", got, config.OrchestrationLevelLow)
	}
}

func TestOneshotRunnerFactoryBuilderBindsIdentityPerRun(t *testing.T) {
	cmd := &cobra.Command{}
	flags := &cliFlags{}
	var events evt.EventSink = evt.NoopSink{}
	steers := agent.NewSteerQueue()
	builder := newOneshotRunnerFactoryBuilder(cmd, flags, "/tmp/project", events,
		func() config.EffectiveModelAssignments { return config.EffectiveModelAssignments{} },
		func() config.OrchestrationLevel { return config.OrchestrationLevelLow }, steers)

	firstIdentity := oneshot.RunIdentity{ID: "run-one", Slug: "run-one"}
	secondIdentity := oneshot.RunIdentity{ID: "run-two", Slug: "run-two"}
	firstFactory := builder(firstIdentity)
	first, ok := firstFactory.(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", firstFactory)
	}
	againFactory := builder(firstIdentity)
	again, ok := againFactory.(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", againFactory)
	}
	secondFactory := builder(secondIdentity)
	second, ok := secondFactory.(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", secondFactory)
	}

	if first.identity != firstIdentity {
		t.Errorf("first identity = %#v, want %#v", first.identity, firstIdentity)
	}
	if second.identity != secondIdentity {
		t.Errorf("second identity = %#v, want %#v", second.identity, secondIdentity)
	}
	if first.baseline == nil || again.baseline == nil || second.baseline == nil {
		t.Fatalf("baseline = %p/%p/%p, want non-nil stores", first.baseline, again.baseline, second.baseline)
	}
	if first.baseline == again.baseline || first.baseline == second.baseline || again.baseline == second.baseline {
		t.Fatal("separate runs share a cache baseline store, want one per run")
	}
	if first.steers != steers {
		t.Errorf("steers = %p, want %p", first.steers, steers)
	}
	if first.events != events {
		t.Error("events not threaded through")
	}
}

// TestOneshotEntryPointsSetPhaseFactoryFields drives the real headless run and
// resume entrypoints, asserts the production fields reach the orchestrator's
// factory, and pins the headless shape where interactive-only callbacks stay nil.
func TestOneshotEntryPointsSetPhaseFactoryFields(t *testing.T) {
	const (
		taskText      = "Build parser"
		resumeID      = "run-abc"
		resumeSlug    = "repair-cache"
		sandboxStatus = "active"
		sandboxDetail = "sandbox detail sentinel"
	)
	oldBuildRuntime := buildRuntime
	oldNewOrchestrator := newOneshotOrchestrator
	t.Cleanup(func() {
		buildRuntime = oldBuildRuntime
		newOneshotOrchestrator = oldNewOrchestrator
	})

	tests := []struct {
		name     string
		invoke   func(*cobra.Command, *cliFlags) error
		prep     func(*testing.T, string)
		wantID   string
		wantSlug string
	}{
		{
			name: "run task",
			invoke: func(cmd *cobra.Command, flags *cliFlags) error {
				return runOneshotTask(cmd, flags, taskText)
			},
			wantSlug: oneshot.SlugFromTask(taskText),
		},
		{
			name: "resume",
			invoke: func(cmd *cobra.Command, flags *cliFlags) error {
				return runOneshotResume(cmd, flags, resumeID)
			},
			prep: func(t *testing.T, projectRoot string) {
				t.Helper()
				writeOneshotRunManifest(t, projectRoot, resumeID, oneshot.Manifest{
					RunID: resumeID,
					Slug:  resumeSlug,
					Task:  taskText,
				})
			},
			wantID:   resumeID,
			wantSlug: resumeSlug,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectRoot := t.TempDir()
			if tt.prep != nil {
				tt.prep(t, projectRoot)
			}
			buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
				cfg := testRuntimeConfig("test-model")
				cfg.SubAgent.Enabled = true
				return cliRuntime{
					cfg:           cfg,
					projectRoot:   projectRoot,
					sandboxStatus: sandboxStatus,
					sandboxDetail: sandboxDetail,
					events:        evt.NoopSink{},
				}, nil
			}
			var captured oneshot.Dependencies
			newOneshotOrchestrator = func(deps oneshot.Dependencies) (oneshotOrchestrator, error) {
				captured = deps
				return &fakeOneshotOrchestrator{}, nil
			}

			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cmd.SetOut(&bytes.Buffer{})
			flags := &cliFlags{}
			windowStart := time.Now()
			if err := tt.invoke(cmd, flags); err != nil {
				t.Fatalf("entrypoint error = %v", err)
			}
			windowEnd := time.Now()

			if tt.wantID == "" && captured.Identity.ID == "" {
				t.Error("captured identity ID is empty, want a generated run id")
			}
			if tt.wantID != "" && captured.Identity.ID != tt.wantID {
				t.Errorf("captured identity ID = %q, want %q", captured.Identity.ID, tt.wantID)
			}
			if captured.Identity.Slug != tt.wantSlug {
				t.Errorf("captured identity slug = %q, want %q", captured.Identity.Slug, tt.wantSlug)
			}
			factory, ok := captured.RunnerFactory.(phaseRunnerFactory)
			if !ok {
				t.Fatalf("orchestrator RunnerFactory = %T, want phaseRunnerFactory", captured.RunnerFactory)
			}
			assertHeadlessPhaseFactory(t, factory, headlessPhaseFactoryWant{
				cmd:           cmd,
				flags:         flags,
				rootDir:       projectRoot,
				identity:      captured.Identity,
				sandboxStatus: sandboxStatus,
				sandboxDetail: sandboxDetail,
				windowStart:   windowStart,
				windowEnd:     windowEnd,
			})
		})
	}
}

type headlessPhaseFactoryWant struct {
	cmd           *cobra.Command
	flags         *cliFlags
	rootDir       string
	identity      oneshot.RunIdentity
	sandboxStatus string
	sandboxDetail string
	windowStart   time.Time
	windowEnd     time.Time
}

func assertHeadlessPhaseFactory(t *testing.T, factory phaseRunnerFactory, want headlessPhaseFactoryWant) {
	t.Helper()
	if factory.sandboxStatus != want.sandboxStatus {
		t.Errorf("sandboxStatus = %q, want %q", factory.sandboxStatus, want.sandboxStatus)
	}
	if factory.sandboxDetail != want.sandboxDetail {
		t.Errorf("sandboxDetail = %q, want %q", factory.sandboxDetail, want.sandboxDetail)
	}
	if factory.cmd != want.cmd {
		t.Error("cmd not copied")
	}
	if factory.flags != want.flags {
		t.Error("flags not copied")
	}
	if factory.rootDir != want.rootDir {
		t.Errorf("rootDir = %q, want %q", factory.rootDir, want.rootDir)
	}
	if factory.identity != want.identity {
		t.Errorf("identity = %#v, want %#v", factory.identity, want.identity)
	}
	// A run straddling midnight may take either boundary as its session date.
	startDate, endDate := prompt.NewSessionDate(want.windowStart), prompt.NewSessionDate(want.windowEnd)
	if factory.sessionDate != startDate && factory.sessionDate != endDate {
		t.Errorf("sessionDate = %v, want %v or %v", factory.sessionDate, startDate, endDate)
	}
	if factory.baseline == nil {
		t.Error("baseline is nil, want a per-run store")
	}
	if factory.hostGitEnv != nil {
		t.Errorf("hostGitEnv = %v, want nil for a headless run", factory.hostGitEnv)
	}
	if factory.events != nil {
		t.Errorf("events = %v, want nil; the phase runtime carries the run events", factory.events)
	}
	if factory.currentEffective != nil {
		t.Error("currentEffective is non-nil, want nil for a headless run")
	}
	if factory.orchestrationLevel != nil {
		t.Error("orchestrationLevel is non-nil, want nil for a headless run")
	}
	if factory.steers != nil {
		t.Errorf("steers = %p, want nil for a headless run", factory.steers)
	}
}

// TestNewPhaseRunnerKeepsParentProcessLogger proves an in-process phase runtime
// leaves process logging to its owner: building and closing it must not replace
// slog.Default, so the parent's remaining shutdown lines still reach
// steiner.slog.
func TestNewPhaseRunnerKeepsParentProcessLogger(t *testing.T) {
	prepareRuntimeOptionsIsolation(t)
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	projectRoot := t.TempDir()
	configPath := filepath.Join(projectRoot, "config.yaml")
	writeFile(t, configPath, `mcp:
  enabled: false
models:
  discovery_enabled: false
  profiles:
    default:
      default_model: test
  definitions:
    test:
      provider: local
      id: test-model
providers:
  local:
    type: openai_compat
    base_url: http://127.0.0.1:1/v1
`)
	logFile := filepath.Join(t.TempDir(), "session.log")
	parentWriter, parentClose, err := runtimeSlogWriter(logFile)
	if err != nil {
		t.Fatalf("runtimeSlogWriter() error = %v", err)
	}
	parentLog := newLogCloser(parentClose)
	t.Cleanup(parentLog.Close)
	output.ConfigureLogger(parentWriter, "info")
	parentDefault := slog.Default()

	cmd, _, _ := newRuntimeOptionsCommand(t)
	runner, err := newPhaseRunner(context.Background(), cmd, &cliFlags{
		configPath:         configPath,
		logFile:            logFile,
		trustProjectConfig: true,
	}, phaseRunnerParams{
		ProjectRoot: projectRoot,
		WorkDir:     projectRoot,
		ModelAlias:  "test",
	})
	if err != nil {
		t.Fatalf("newPhaseRunner() error = %v", err)
	}
	if slog.Default() != parentDefault {
		t.Fatal("phase runtime replaced the process slog logger")
	}
	phase, ok := runner.(phaseRunner)
	if !ok {
		t.Fatalf("newPhaseRunner() = %T, want phaseRunner", runner)
	}
	if phase.runner.runtime.closeLog != nil {
		t.Fatal("phase runtime opened its own slog file")
	}
	if err := runner.Close(); err != nil {
		t.Fatalf("runner.Close() error = %v", err)
	}
	if slog.Default() != parentDefault {
		t.Fatal("closing the phase runtime changed the process slog logger")
	}

	slog.Info("parent log after phase runtime close")
	parentLog.Close()
	data, err := os.ReadFile(output.SlogPath(logFile))
	if err != nil {
		t.Fatalf("read slog file: %v", err)
	}
	if !strings.Contains(string(data), "parent log after phase runtime close") {
		t.Errorf("slog file = %q, want the parent log line", data)
	}
}
