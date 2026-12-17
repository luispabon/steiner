package main

import (
	"slices"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
)

func TestNewPhaseRunnerFactoryCopiesParams(t *testing.T) {
	cmd := &cobra.Command{}
	flags := &cliFlags{}
	identity := oneshot.RunIdentity{ID: "run-one", Slug: "run-one"}
	var events output.EventSink = output.NoopSink{}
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
	var events output.EventSink = output.NoopSink{}
	steers := agent.NewSteerQueue()
	builder := newOneshotRunnerFactoryBuilder(cmd, flags, "/tmp/project", events,
		func() config.EffectiveModelAssignments { return config.EffectiveModelAssignments{} },
		func() config.OrchestrationLevel { return config.OrchestrationLevelLow }, steers)

	firstIdentity := oneshot.RunIdentity{ID: "run-one", Slug: "run-one"}
	secondIdentity := oneshot.RunIdentity{ID: "run-two", Slug: "run-two"}
	first, ok := builder(firstIdentity).(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", builder(firstIdentity))
	}
	again, ok := builder(firstIdentity).(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", builder(firstIdentity))
	}
	second, ok := builder(secondIdentity).(phaseRunnerFactory)
	if !ok {
		t.Fatalf("builder returned %T, want phaseRunnerFactory", builder(secondIdentity))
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
