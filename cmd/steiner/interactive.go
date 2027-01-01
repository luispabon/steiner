package main

import (
	"context"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui"
)

func interactiveHostGitOptions() delegation.HostGitOptions {
	return delegation.HostGitOptions{Env: os.Environ(), DisableHooksAndFSMonitor: true}
}

func interactiveWorktreeCleanupPlan(projectRoot string, current func() *delegation.Supervisor) *tui.WorktreeCleanupPlan {
	return tui.NewWorktreeCleanupPlan(
		func(ctx context.Context) (int, error) {
			worktrees, err := delegation.ListProcessCodeWorktreesWithHostGit(ctx, projectRoot, interactiveHostGitOptions())
			return len(worktrees), err
		},
		func(ctx context.Context) (int, error) {
			return delegation.PruneProcessCodeWorktreesWithHostGit(ctx, projectRoot, interactiveHostGitOptions(), protectedWorktrees(current())...)
		},
	)
}

const terminalClearSequence = "\x1b[2J\x1b[H"

var runTeaProgram = func(p *tea.Program) (tea.Model, error) {
	return p.Run()
}

var quitTeaProgram = func(p *tea.Program) {
	p.Quit()
}

// newStartupLoggerFn is a seam so tests can capture startup output on a
// buffer, which output.SupportsANSI rejects.
var newStartupLoggerFn = newStartupLogger

func clearTerminalScreen(w io.Writer) {
	if w == nil {
		return
	}
	_, _ = io.WriteString(w, terminalClearSequence)
}

// interactiveProgramOptions returns the renderer options for the interactive
// program. The frame rate bounds how long a processed keystroke waits before
// it is flushed to the terminal, so it is user-visible; it is validated to
// 1-120 by config validation, and a zero value (config bypassed in tests)
// falls through to Bubble Tea's own default.
func interactiveProgramOptions(cfg config.Config) []tea.ProgramOption {
	if cfg.TUI.FPS < 1 {
		return nil
	}
	return []tea.ProgramOption{tea.WithFPS(cfg.TUI.FPS)}
}

func runInteractiveMode(cmd *cobra.Command, flags *cliFlags) error {
	// Paint the TUI before MCP servers finish connecting; the interactive
	// session runner waits for every server before the first agent turn.
	// Oneshot phase runtimes do not inherit this: newPhaseRunner builds them
	// from a flags copy with asyncMCP=false so they block on MCP readiness.
	flags.asyncMCP = true
	flags.modelRequirement = requireOrchestratorModel
	// Only interactive startup logs to the console. The logger writes nothing
	// when stderr is not a terminal, so piped stderr stays clean.
	flags.startupLog = newStartupLoggerFn(cmd.ErrOrStderr())
	rt, err := buildRuntime(cmd.Context(), cmd, flags)
	if err != nil {
		return err
	}
	// Registered before the tuiAppCleanup defer below, so the slog file closes
	// after that cleanup's log lines and after runQuitSequence's summary.
	defer closeRuntimeLog(&rt)
	flags.startupLog.step("Runtime ready", displayVersion(version))
	rt.configWarnings = append(rt.configWarnings, invalidExplicitModelWarnings(rt.cfg, flags)...)
	sess, err := buildInteractiveSession(rt)
	if err != nil {
		closeRuntime(&rt)
		return err
	}
	flags.startupLog.step("Session created", sess.SessionID())
	rt = buildInteractiveRuntime(rt, sess)
	rt.worktreeCleanup = interactiveWorktreeCleanupPlan(rt.projectRoot, rt.currentDelegationSupervisor)
	tuiApp, err := buildInteractiveApp(cmd, flags, rt, sess)
	if err != nil {
		closeRuntime(&rt)
		return err
	}
	defer timeStep("tuiAppCleanup", tuiApp.Cleanup)
	flags.startupLog.step("Starting TUI", "")
	wireInteractiveRunner(rt, sess)
	sess.DisplaySink().Set(tuiApp.EventSink())
	if err := resumeInteractiveSession(cmd.Context(), sess, flags.resume, &rt); err != nil {
		return err
	}
	// The persisted mode and skills are restored now; seed the model so the sidebar/footer and toggle match the session.
	tuiApp.SetInitialMode(string(sess.Mode()))
	tuiApp.SetInitialEnabledSkills(sess.Skills())
	if alias, baseURL, providerName := interactive.ResumedModelState(sess.Config(), sess.CurrentModelAlias()); alias != "" {
		tuiApp.SetInitialModel(alias, baseURL, providerName)
	}
	p := tuiApp.NewProgram(interactiveProgramOptions(rt.cfg)...)
	return runInteractiveSession(cmd, sess, p, &rt)
}
