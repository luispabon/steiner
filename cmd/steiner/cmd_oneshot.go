package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/sandbox"
)

var listOneshotRuns = oneshot.ListRuns

var resolveOneshotCloseout = oneshot.ResolveCloseout

func runOneshotTask(cmd *cobra.Command, flags *cliFlags, task string) error {
	flags.modelRequirement = requireOneshotModels
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	defer closeRuntimeAndLog(&rt)
	if err := oneshot.RequireSubAgents(rt.cfg); err != nil {
		return err
	}
	detail := rt.sandboxDetail

	identity, err := oneshot.NewRunIdentity(task)
	if err != nil {
		return err
	}

	sessionDate := prompt.NewSessionDate(time.Now())
	orch, err := newOneshotOrchestrator(oneshot.Dependencies{
		ProjectRoot:         rt.projectRoot,
		Identity:            identity,
		Task:                task,
		Config:              rt.cfg,
		SessionStore:        rt.sessionStore,
		SandboxStatus:       rt.sandboxStatus,
		SandboxDetail:       rt.sandboxDetail,
		SandboxActiveNotice: sandbox.ActiveStatusNotice(runtime.GOOS, rt.cfg.Permissions.Docker, rt.sandboxStatus),
		RunnerFactory: newPhaseRunnerFactory(phaseRunnerFactoryParams{
			sandboxStatus: rt.sandboxStatus,
			sandboxDetail: detail,
			cmd:           cmd,
			flags:         flags,
			rootDir:       rt.projectRoot,
			identity:      identity,
			sessionDate:   sessionDate,
			baseline:      agent.NewCacheBaselineStore(),
		}),
		Events: rt.events,
	})
	if err != nil {
		return err
	}

	manifest, err := orch.Run(cmd.Context())
	if err != nil {
		return err
	}
	if manifest.ReportPath != "" {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "report: %s\n", manifest.ReportPath); err != nil {
			return err
		}
	}
	return oneshot.PrintManifest(cmd.OutOrStdout(), manifest)
}

func runOneshotResume(cmd *cobra.Command, flags *cliFlags, resumeID string) error {
	flags.modelRequirement = requireOneshotModels
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	defer closeRuntimeAndLog(&rt)
	if err := oneshot.RequireSubAgents(rt.cfg); err != nil {
		return err
	}
	detail := rt.sandboxDetail

	store := oneshot.NewManifestStore(oneshot.RunIdentity{ID: strings.TrimSpace(resumeID)}.ManifestPath(rt.projectRoot))
	manifest, err := store.Read()
	if err != nil {
		return fmt.Errorf("load oneshot manifest: %w", err)
	}
	if strings.TrimSpace(manifest.RunID) == "" {
		return errors.New("load oneshot manifest: run id is required")
	}

	identity := oneshot.RunIdentity{ID: manifest.RunID, Slug: manifest.Slug}
	sessionDate := prompt.NewSessionDate(time.Now())
	orch, err := newOneshotOrchestrator(oneshot.Dependencies{
		ProjectRoot:         rt.projectRoot,
		Identity:            identity,
		Task:                manifest.Task,
		Config:              rt.cfg,
		ManifestStore:       store,
		SessionStore:        rt.sessionStore,
		SandboxStatus:       rt.sandboxStatus,
		SandboxDetail:       rt.sandboxDetail,
		SandboxActiveNotice: sandbox.ActiveStatusNotice(runtime.GOOS, rt.cfg.Permissions.Docker, rt.sandboxStatus),
		RunnerFactory: newPhaseRunnerFactory(phaseRunnerFactoryParams{
			sandboxStatus: rt.sandboxStatus,
			sandboxDetail: detail,
			cmd:           cmd,
			flags:         flags,
			rootDir:       rt.projectRoot,
			identity:      identity,
			sessionDate:   sessionDate,
			baseline:      agent.NewCacheBaselineStore(),
		}),
		Events: rt.events,
	})
	if err != nil {
		return err
	}

	updated, err := orch.Resume(cmd.Context())
	if err != nil {
		return err
	}
	if updated.ReportPath != "" {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "report: %s\n", updated.ReportPath); err != nil {
			return err
		}
	}
	return oneshot.PrintManifest(cmd.OutOrStdout(), updated)
}

// runOneshotResolve records an explicit closeout resolution for a run whose
// outcome is unknown. Resolution only writes the manifest, so no phase runner
// wiring or model preflight is needed; the engine validates the resolution and
// takes the run lock.
func runOneshotResolve(cmd *cobra.Command, flags *cliFlags, runID, outcomeURL string, retry bool) error {
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	defer closeRuntimeAndLog(&rt)

	store := oneshot.NewManifestStore(oneshot.RunIdentity{ID: strings.TrimSpace(runID)}.ManifestPath(rt.projectRoot))
	manifest, err := store.Read()
	if err != nil {
		return fmt.Errorf("load oneshot manifest: %w", err)
	}
	if strings.TrimSpace(manifest.RunID) == "" {
		return errors.New("load oneshot manifest: run id is required")
	}

	resolution := oneshot.Resolution{Kind: oneshot.ResolutionRecordURL, URL: outcomeURL}
	if retry {
		resolution = oneshot.Resolution{Kind: oneshot.ResolutionRetry}
	}
	updated, err := resolveOneshotCloseout(cmd.Context(), oneshot.Dependencies{
		ProjectRoot:   rt.projectRoot,
		Identity:      oneshot.RunIdentity{ID: manifest.RunID, Slug: manifest.Slug},
		Task:          manifest.Task,
		Config:        rt.cfg,
		ManifestStore: store,
	}, resolution)
	if err != nil {
		return fmt.Errorf("resolve oneshot closeout: %w", err)
	}

	line := fmt.Sprintf("closeout: %s", updated.CloseoutState)
	if updated.CloseoutURL != "" {
		line = fmt.Sprintf("%s %s", line, updated.CloseoutURL)
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
		return err
	}
	return oneshot.PrintManifest(cmd.OutOrStdout(), updated)
}

func runOneshotList(cmd *cobra.Command) error {
	projectRoot, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	runs, err := listOneshotRuns(projectRoot)
	if err != nil {
		return err
	}
	return oneshot.RenderRuns(cmd.OutOrStdout(), runs, formatRelativeTime)
}
