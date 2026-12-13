package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

// compactionSegmentsProject writes a project config whose
// context_management.compaction_segments.max_count is 3 and returns the flags
// that load it.
func compactionSegmentsProject(t *testing.T) (*cobra.Command, *cliFlags, string) {
	t.Helper()
	useSeededModelsDevCache(t)
	isolateQuotaState(t)
	projectRoot := t.TempDir()
	configPath := filepath.Join(projectRoot, "config.yaml")
	writeFile(t, configPath, `providers:
  openrouter:
    type: openrouter
    api_key: sk-test
models:
  profiles:
    default:
      default_model: router
  definitions:
    router:
      provider: openrouter
      id: anthropic/claude-sonnet-5-5
context_management:
  compaction_segments:
    max_count: 3
`)
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	return cmd, &cliFlags{configPath: configPath, trustProjectConfig: true, exec: true}, projectRoot
}

// requireConfiguredCompactionSegments fails unless policy carries the
// configured max_count and the documented defaults for the percentages.
func requireConfiguredCompactionSegments(t *testing.T, label string, policy config.SegmentedCompactionPolicy) {
	t.Helper()
	want := config.SegmentedCompactionPolicy{MaxSegments: 3, MaxChainPercent: 12.5, MaxPostCompactionPercent: 50}
	if policy != want {
		t.Fatalf("%s SegmentedCompaction = %+v, want %+v", label, policy, want)
	}
}

// TestRunRequestsCarryConfiguredCompactionSegments proves the parent run, the
// manual /compact run, and the config handed to delegated children all read the
// segment policy from the loaded config.
func TestRunRequestsCarryConfiguredCompactionSegments(t *testing.T) {
	cmd, flags, projectRoot := compactionSegmentsProject(t)
	rt, err := buildRuntimeWithRoots(context.Background(), cmd, flags, projectRoot, projectRoot, "")
	if err != nil {
		t.Fatalf("buildRuntimeWithRoots() error = %v", err)
	}
	t.Cleanup(func() { closeRuntime(&rt) })
	runner := cliRunner{runtime: rt}

	mainReq := buildRunRequest(runner, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	requireConfiguredCompactionSegments(t, "parent run", mainReq.SegmentedCompaction)

	compactionReq := runner.compactionRunRequest(runnerSetup{}, nil, agent.LastMainRequest{})
	requireConfiguredCompactionSegments(t, "/compact run", compactionReq.SegmentedCompaction)

	deps := runner.newDelegateDeps(runnerSetup{}, nil, nil, nil, "")
	requireConfiguredCompactionSegments(t, "delegation config", deps.Config.ContextManagement.CompactionSegments)
}

// TestOneshotPhaseRunRequestCarriesConfiguredCompactionSegments proves a oneshot
// phase runner built through newPhaseRunner reaches the loaded config's segment
// policy.
func TestOneshotPhaseRunRequestCarriesConfiguredCompactionSegments(t *testing.T) {
	cmd, flags, projectRoot := compactionSegmentsProject(t)
	phase, err := newPhaseRunner(context.Background(), cmd, flags, phaseRunnerParams{
		ProjectRoot: projectRoot,
		WorkDir:     projectRoot,
		MaxTurns:    1,
	})
	if err != nil {
		t.Fatalf("newPhaseRunner() error = %v", err)
	}
	runner, ok := phase.(phaseRunner)
	if !ok {
		t.Fatalf("newPhaseRunner() = %T, want phaseRunner", phase)
	}
	rt := runner.runner.runtime
	t.Cleanup(func() { closeRuntime(&rt) })

	req := buildRunRequest(runner.runner, runnerSetup{}, tool.NewRegistry(), nil, runHooks{})
	requireConfiguredCompactionSegments(t, "oneshot phase run", req.SegmentedCompaction)
}
