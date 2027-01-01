package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrunesRuntimeStateByMode(t *testing.T) {
	interactive := &startupLogger{}
	cases := []struct {
		name  string
		flags *cliFlags
		want  bool
	}{
		{name: "interactive", flags: &cliFlags{startupLog: interactive, modelRequirement: requireOrchestratorModel}, want: true},
		{name: "oneshot", flags: &cliFlags{modelRequirement: requireOneshotModels}, want: true},
		{name: "exec", flags: &cliFlags{exec: true, modelRequirement: requireOrchestratorModel}, want: false},
		{name: "exec oneshot requirement", flags: &cliFlags{exec: true, modelRequirement: requireOneshotModels}, want: false},
		{name: "inspection command", flags: &cliFlags{modelRequirement: requireNoModel}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := prunesRuntimeState(tc.flags); got != tc.want {
				t.Errorf("prunesRuntimeState(%+v) = %t, want %t", tc.flags, got, tc.want)
			}
		})
	}
}

func TestStartRuntimeStatePruneRunsInBackgroundByMode(t *testing.T) {
	cases := []struct {
		name        string
		flags       *cliFlags
		wantStarted bool
	}{
		{name: "interactive", flags: &cliFlags{startupLog: &startupLogger{}, modelRequirement: requireOrchestratorModel}, wantStarted: true},
		{name: "oneshot", flags: &cliFlags{modelRequirement: requireOneshotModels}, wantStarted: true},
		{name: "exec", flags: &cliFlags{exec: true, modelRequirement: requireOrchestratorModel}, wantStarted: false},
		{name: "inspection command", flags: &cliFlags{modelRequirement: requireNoModel}, wantStarted: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type call struct {
				projectRoot string
				ctxErr      error
				hasDeadline bool
			}
			started := make(chan call, 1)
			original := runRuntimeStatePrune
			t.Cleanup(func() { runRuntimeStatePrune = original })
			runRuntimeStatePrune = func(ctx context.Context, projectRoot string) {
				_, hasDeadline := ctx.Deadline()
				started <- call{projectRoot: projectRoot, ctxErr: ctx.Err(), hasDeadline: hasDeadline}
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			startRuntimeStatePrune(ctx, "/project", tc.flags)
			if !tc.wantStarted {
				select {
				case got := <-started:
					t.Fatalf("startup prune ran for %s: %+v", tc.name, got)
				case <-time.After(50 * time.Millisecond):
				}
				return
			}
			select {
			case got := <-started:
				if got.projectRoot != "/project" {
					t.Errorf("projectRoot = %q, want /project", got.projectRoot)
				}
				if !got.hasDeadline {
					t.Error("startup prune context has no deadline")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("startup prune did not start")
			}
		})
	}
}

func TestStartRuntimeStatePruneDerivesFromParentContext(t *testing.T) {
	cancelled := make(chan error, 1)
	original := runRuntimeStatePrune
	t.Cleanup(func() { runRuntimeStatePrune = original })
	runRuntimeStatePrune = func(ctx context.Context, _ string) {
		cancelled <- ctx.Err()
	}

	parent, cancel := context.WithCancel(context.Background())
	cancel()
	startRuntimeStatePrune(parent, "/project", &cliFlags{modelRequirement: requireOneshotModels})

	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prune context error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startup prune did not start with a cancelled parent context")
	}
}

func TestPruneRuntimeStateRemovesOldCompletedOneshotRun(t *testing.T) {
	projectRoot := t.TempDir()
	runDir := filepath.Join(projectRoot, ".steiner", "oneshot", "olddone")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("create run state dir: %v", err)
	}
	updated := time.Now().UTC().Add(-31 * 24 * time.Hour)
	manifest := map[string]any{
		"run_id":               "olddone",
		"slug":                 "done",
		"task":                 "done",
		"phase_statuses":       map[string]string{"plan": "done", "implement": "done", "review": "done"},
		"finalization_version": 1,
		"report_state":         "written",
		"report_path":          "final-report.json",
		"closeout_state":       "created",
		"created_at":           updated.Add(-time.Hour).Format(time.RFC3339),
		"updated_at":           updated.Format(time.RFC3339),
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "run.json"), data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	// The temp project root is not a Git repository, so the worktree sweep fails
	// and logs; the oneshot prune must still run.
	pruneRuntimeState(context.Background(), projectRoot)

	if _, err := os.Stat(runDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old completed run state remains after startup prune: %v", err)
	}
}
