package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

func runInteractiveSession(cmd *cobra.Command, sess *interactive.Session, p *tea.Program, rt *cliRuntime) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	wait := startInteractiveProgram(p, rt.events, stop)
	startModelCatalogRefresh(ctx, *rt, sess, rt.modelEntriesUpdates)
	if rt.mcpInit != nil {
		// Best effort: a failed or cancelled initialization surfaces through
		// the next run or compaction, which retries it.
		go func() { _ = rt.mcpInit.wait(ctx, *rt) }()
	}
	err := sess.Run(ctx)
	stop()
	stopInteractiveProgram(p)
	wait()
	runQuitSequence(sessionQuitSequence(ctx, sess, rt, cmd.ErrOrStderr(), func() {
		clearTerminalScreen(cmd.OutOrStdout())
		if err == nil && sess.SessionTitle() != "" {
			// best-effort: terminal write
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "\nResume this session:\n  steiner --resume %s\n\n", sess.SessionID())
		}
	}))
	return err
}

// quitSequence holds the quit steps in the order they must run.
type quitSequence struct {
	cancelBackground   func()
	shutdownDelegation func()
	awaitRuns          func()
	closeSession       func()
	prune              func()
	farewell           func()
	closeRuntime       func()
}

// sessionQuitSequence builds the quit stages shared by the terminal and headless
// owners. ctx contributes values only: the stages derive a non-cancellable
// cleanup context so caller cancellation cannot skip final persistence, while
// each bounded stage keeps its own timeout window. A nil stderr suppresses human
// fallback output (headless callers rely on runtime event warnings), and a nil
// farewell is a no-op.
func sessionQuitSequence(ctx context.Context, sess *interactive.Session, rt *cliRuntime, stderr io.Writer, farewell func()) quitSequence {
	cleanup := context.WithoutCancel(ctx)
	if farewell == nil {
		farewell = func() {}
	}
	cancelBackground := func() {}
	if sess != nil {
		cancelBackground = sess.CancelBackground
	}
	return quitSequence{
		cancelBackground:   cancelBackground,
		shutdownDelegation: func() { shutdownDelegation(cleanup, rt, delegation.CancelCauseUser) },
		awaitRuns:          func() { awaitSessionRunsWith(cleanup, stderr, sess, rt) },
		closeSession:       func() { closeSessionWith(cleanup, sess) },
		prune:              func() { pruneWorktreesOnExitWith(cleanup, stderr, sess, rt) },
		farewell:           farewell,
		closeRuntime: func() {
			if rt != nil {
				closeRuntime(rt)
			}
		},
	}
}

// runQuitSequence first cancels background runs, a TUI-launched oneshot among
// them: its cancellation path shuts its phase's sub-agents down and settles
// its driver, and awaitRuns joins it. Then it stops sub-agents so tracked runs blocked on them can
// finish inside the drain window and the supervisor's cancelled results reach
// the driver; then the driver settles and saves; only then are unprotected
// worktrees pruned and the runtime closed.
func runQuitSequence(q quitSequence) {
	q.cancelBackground()
	q.shutdownDelegation()
	q.awaitRuns()
	q.closeSession()
	q.prune()
	q.farewell()
	q.closeRuntime()
}

// sessionRunDrainTimeout bounds how long ordinary interactive shutdown waits for
// tracked session work (submitted prompts, steers, and prompt-history writes)
// before the runtime is closed. Prompt history is recorded on a tracked
// goroutine, so without this bounded wait the final write can be dropped on exit.
var sessionRunDrainTimeout = 5 * time.Second

// awaitSessionRuns gives tracked session work a bounded window to finish before
// the runtime is torn down. It always returns; on timeout it reports through the
// same session-health warning channel the rest of shutdown uses. A nil session is
// a no-op.
func awaitSessionRuns(cmd *cobra.Command, sess *interactive.Session, rt *cliRuntime) {
	awaitSessionRunsWith(context.Background(), cmd.ErrOrStderr(), sess, rt)
}

func awaitSessionRunsWith(ctx context.Context, stderr io.Writer, sess *interactive.Session, rt *cliRuntime) {
	if sess == nil {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, sessionRunDrainTimeout)
	finished := sess.WaitRuns(waitCtx)
	cancel()
	if finished {
		return
	}
	warning := errors.New("skipped because tracked session work was still finishing")
	if rt != nil && rt.events != nil {
		emitCloseWarning(rt.events, "session shutdown", warning)
		return
	}
	if stderr == nil {
		return
	}
	// best-effort: terminal write
	_, _ = fmt.Fprintf(stderr, "Warning: session shutdown: %v.\n", warning)
}

// closeSession stops the session's conversation driver, cancelling a run that
// outlived the drain window and saving the settled conversation, bounded by the
// same window. A nil session is a no-op.
func closeSession(sess *interactive.Session) {
	closeSessionWith(context.Background(), sess)
}

func closeSessionWith(ctx context.Context, sess *interactive.Session) {
	if sess == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sessionRunDrainTimeout)
	defer cancel()
	sess.Close(ctx)
}

// shutdownDelegation cancels every sub-agent and waits, bounded by the
// supervisor's join timeout, for them to stop. Children that do not stop are
// reported as a session-health warning and their worktrees stay protected from
// pruning. It is a no-op once the supervisor has shut down.
func shutdownDelegation(ctx context.Context, rt *cliRuntime, cause delegation.CancelCause) {
	if rt == nil {
		return
	}
	sup := rt.currentDelegationSupervisor()
	if sup == nil || sup.Closed() {
		return
	}
	report := sup.Shutdown(ctx, cause)
	if rt.events == nil {
		return
	}
	for _, child := range report.Unjoined {
		emitCloseWarning(rt.events, "sub-agent shutdown", fmt.Errorf("%s %q did not stop in time", child.AgentType, child.AgentID))
	}
}

// protectedWorktrees returns the worktrees of sub-agents that did not stop in time.
func protectedWorktrees(s *delegation.Supervisor) []string {
	if s == nil {
		return nil
	}
	return s.ProtectedWorktrees()
}

var worktreeCleanupJoinTimeout = 5 * time.Second

func pruneWorktreesOnExit(cmd *cobra.Command, sess *interactive.Session, rt *cliRuntime) {
	pruneWorktreesOnExitWith(context.Background(), cmd.ErrOrStderr(), sess, rt)
}

func pruneWorktreesOnExitWith(ctx context.Context, stderr io.Writer, sess *interactive.Session, rt *cliRuntime) {
	if rt == nil || rt.worktreeCleanup == nil || !rt.worktreeCleanup.ShouldPrune() {
		return
	}

	if sess != nil {
		joinCtx, cancel := context.WithTimeout(ctx, worktreeCleanupJoinTimeout)
		finished := sess.WaitRuns(joinCtx)
		cancel()
		if !finished {
			warning := errors.New("skipped because an active run was still finishing")
			if rt.events != nil {
				emitCloseWarning(rt.events, "worktree cleanup", warning)
			} else if stderr != nil {
				// best-effort: terminal write
				_, _ = fmt.Fprintf(stderr, "Warning: worktree cleanup: %v.\n", warning)
			}
			return
		}
	}
	pruneCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := rt.worktreeCleanup.Prune(pruneCtx)
	for _, path := range protectedWorktrees(rt.currentDelegationSupervisor()) {
		switch {
		case stderr != nil:
			// best-effort: terminal write
			_, _ = fmt.Fprintf(stderr, "Kept %s: sub-agent did not stop in time.\n", path)
		case rt.events != nil:
			emitCloseWarning(rt.events, "worktree cleanup", fmt.Errorf("kept %s: sub-agent did not stop in time", path))
		}
	}
	if err != nil {
		if rt.events != nil {
			emitCloseWarning(rt.events, "worktree cleanup", err)
		}
		return
	}
	if n > 0 && stderr != nil {
		// best-effort: terminal write
		_, _ = fmt.Fprintf(stderr, "\nCleaned up %d worktree(s).\n\n", n)
	}
}

func startInteractiveProgram(p *tea.Program, events output.EventSink, stop context.CancelFunc) func() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := runTeaProgram(p); err != nil && !errors.Is(err, tea.ErrProgramKilled) {
			emitInteractiveProgramWarning(events, err)
		}
		stop()
	}()
	return wg.Wait
}

func stopInteractiveProgram(p *tea.Program) {
	quitTeaProgram(p)
}

func emitInteractiveProgramWarning(events output.EventSink, err error) {
	events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:     "session_health",
		Severity: "warning",
		Notes:    []string{fmt.Sprintf("tui runtime failed: %v", err)},
	}))
}
