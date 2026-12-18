package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tui"
)

type orderLog struct {
	mu    sync.Mutex
	steps []string
}

func (o *orderLog) add(step string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.steps = append(o.steps, step)
}

func (o *orderLog) snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.steps)
}

func stubTeaProgram(t *testing.T) {
	t.Helper()
	oldRun, oldQuit := runTeaProgram, quitTeaProgram
	t.Cleanup(func() { runTeaProgram, quitTeaProgram = oldRun, oldQuit })
	runTeaProgram = func(*tea.Program) (tea.Model, error) { return nil, tea.ErrProgramKilled }
	quitTeaProgram = func(*tea.Program) {}
}

func startShutdownChild(t *testing.T, sup *delegation.Supervisor, id, worktree string, execute func(context.Context) (tool.ExecutionResult, error)) <-chan struct{} {
	t.Helper()
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = sup.SpawnAndWait(context.Background(), delegation.ChildJob{
			AgentID:   id,
			AgentType: delegation.AgentTypeCode,
			Worktree:  delegation.CodeWorktree{Path: worktree},
			Execute: func(ctx context.Context) (tool.ExecutionResult, error) {
				close(started)
				return execute(ctx)
			},
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	return done
}

// stopShutdownChild registers a cleanup that releases a child blocked on release
// and waits for its job to exit, so the job's worktree-use lock is released
// before t.TempDir cleanup deletes the worktree. On Windows deleting a file with
// an open handle fails. Register it after creating the worktree directory,
// because cleanups run last in, first out.
func stopShutdownChild(t *testing.T, release chan struct{}, done <-chan struct{}) {
	t.Helper()
	t.Cleanup(func() {
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("shutdown child did not exit after release")
		}
	})
}

// shutdownWorktree returns an existing directory for startShutdownChild to
// name as its worktree, so the supervisor's worktree existence check passes.
func shutdownWorktree(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("create shutdown test worktree: %v", err)
	}
	return path
}

func TestRunInteractiveSessionShutsDownSupervisorBeforePruneAndClose(t *testing.T) {
	stubTeaProgram(t)
	var order orderLog
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	startShutdownChild(t, sup, "child-1", shutdownWorktree(t, "child-1"), func(ctx context.Context) (tool.ExecutionResult, error) {
		<-ctx.Done()
		order.add("child-stopped")
		return tool.ExecutionResult{}, nil
	})
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		order.add("prune")
		return 1, nil
	})
	plan.Request()
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	rt := &cliRuntime{
		events:               evt.NoopSink{},
		delegationSupervisor: sup,
		worktreeCleanup:      plan,
		closeFn:              func() error { order.add("close-runtime"); return nil },
	}

	if err := runInteractiveSession(cmd, sess, nil, rt); err != nil {
		t.Fatalf("runInteractiveSession error = %v", err)
	}
	want := []string{"child-stopped", "prune", "close-runtime"}
	if got := order.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("shutdown order = %v, want %v", got, want)
	}
	if !sup.Closed() {
		t.Error("supervisor was not shut down")
	}
}

func TestInteractiveWorktreeCleanupPlanUsesHostPolicyAndProtectedPaths(t *testing.T) {
	repo, cleanupRepo := setupTestRepo(t)
	defer cleanupRepo()
	kept, err := delegation.ProvisionCodeWorktree(context.Background(), repo, "shutdown-kept")
	if err != nil {
		t.Fatalf("provision protected worktree: %v", err)
	}
	// Cleanup prunes only worktrees this process owns, so derive the
	// process-relative directory from the protected worktree and plant the
	// removable one beside it with a single git call.
	base, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}
	keptRel, err := filepath.Rel(base, kept.Path)
	if err != nil {
		t.Fatalf("relative ID for %q: %v", kept.Path, err)
	}
	removed := plantWorktree(t, repo, filepath.Join(filepath.Dir(keptRel), "shutdown-remove"))
	hookDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "hook-ran")
	if err := os.WriteFile(filepath.Join(hookDir, "post-checkout"), []byte("#!/bin/sh\nprintf ran > "+marker+"\n"), 0o700); err != nil {
		t.Fatalf("write hostile hook: %v", err)
	}
	t.Setenv("GIT_CONFIG_PARAMETERS", "'core.hooksPath="+hookDir+"' 'core.fsmonitor=true'")

	logPath := filepath.Join(t.TempDir(), "git-invocations")
	if runtime.GOOS == "windows" {
		// Go cannot launch a .bat/.cmd stand-in through exec.Command, so Windows
		// records the invocations with Git's trace2 event log instead: every
		// started git process writes its argv, including the -c flags.
		t.Setenv("GIT_TRACE2_EVENT", logPath)
	} else {
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("find real git: %v", err)
		}
		wrapperDir := t.TempDir()
		wrapper := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + logPath + "\"\nexec \"" + realGit + "\" \"$@\"\n"
		if err := os.WriteFile(filepath.Join(wrapperDir, "git"), []byte(wrapper), 0o700); err != nil {
			t.Fatalf("write git wrapper: %v", err)
		}
		t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	supervisor := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, JoinTimeout: 10 * time.Millisecond})
	release := make(chan struct{})
	done := startShutdownChild(t, supervisor, "shutdown-protected", kept.Path, func(context.Context) (tool.ExecutionResult, error) {
		<-release
		return tool.ExecutionResult{}, nil
	})
	stopShutdownChild(t, release, done)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_ = supervisor.Shutdown(shutdownCtx, delegation.CancelCauseSystem)
	plan := interactiveWorktreeCleanupPlan(repo, func() *delegation.Supervisor { return supervisor })
	count, err := plan.Count(context.Background())
	if err != nil || count != 2 {
		t.Fatalf("cleanup count = %d, error = %v, want 2 and nil", count, err)
	}
	count, err = plan.Prune(context.Background())
	if err != nil || count != 1 {
		t.Fatalf("cleanup prune = %d, error = %v, want 1 and nil", count, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("hostile hook ran during shutdown cleanup: stat error = %v", err)
	}
	if _, err := os.Stat(kept.Path); err != nil {
		t.Fatalf("protected worktree removed: %v", err)
	}
	if _, err := os.Stat(removed.Path); !os.IsNotExist(err) {
		t.Fatalf("unprotected worktree remains: %v", err)
	}
	invocations, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read Git invocation log: %v", err)
	}
	lines := gitInvocationLines(t, invocations)
	listCount := 0
	removeCount := 0
	branchDeleteCount := 0
	for _, line := range lines {
		if !strings.Contains(line, "worktree list --porcelain") && !strings.Contains(line, "worktree remove --force") && !strings.Contains(line, "branch -D") {
			continue
		}
		if !strings.Contains(line, "-c core.hooksPath="+os.DevNull) || !strings.Contains(line, "-c core.fsmonitor=false") {
			t.Errorf("Git invocation lacks host policy: %s", line)
		}
		switch {
		case strings.Contains(line, "worktree list --porcelain"):
			listCount++
		case strings.Contains(line, "worktree remove --force"):
			removeCount++
		case strings.Contains(line, "branch -D"):
			branchDeleteCount++
		}
	}
	if listCount < 3 {
		t.Errorf("hardened worktree-list calls = %d, want at least 3 for count, prune discovery, and ownership recheck; invocations: %s", listCount, invocations)
	}
	if removeCount != 1 {
		t.Errorf("hardened worktree removals = %d, want 1; invocations: %s", removeCount, invocations)
	}
	if branchDeleteCount != 1 {
		t.Errorf("hardened branch deletions = %d, want 1; invocations: %s", branchDeleteCount, invocations)
	}
}

// gitInvocationLines returns the git argument lists the invocation log recorded.
// The shell stand-in appends one line per call; on Windows the trace2 event log
// holds one JSON start event per git process.
func gitInvocationLines(t *testing.T, raw []byte) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if runtime.GOOS != "windows" {
		return lines
	}
	var args []string
	for _, line := range lines {
		var event struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("decode trace2 event %q: %v", line, err)
		}
		if event.Event == "start" && len(event.Argv) > 1 {
			args = append(args, strings.Join(event.Argv[1:], " "))
		}
	}
	return args
}

func TestSessionQuitSequenceHeadlessWarnsThroughEventsWithoutStderr(t *testing.T) {
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, JoinTimeout: 20 * time.Millisecond})
	release := make(chan struct{})
	headless := shutdownWorktree(t, "headless")
	done := startShutdownChild(t, sup, "stuck", headless, func(context.Context) (tool.ExecutionResult, error) {
		<-release
		return tool.ExecutionResult{}, nil
	})
	stopShutdownChild(t, release, done)
	var notes []string
	rt := &cliRuntime{
		events: evt.SinkFunc(func(event evt.Event) {
			if payload, ok := event.Payload.(evt.ContextSessionHealthEvent); ok {
				notes = append(notes, payload.Notes...)
			}
		}),
		delegationSupervisor: sup,
	}
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) { return 0, nil })
	plan.Request()
	rt.worktreeCleanup = plan

	runQuitSequence(sessionQuitSequence(context.Background(), nil, rt, nil, nil))

	found := false
	for _, note := range notes {
		if strings.Contains(note, "kept "+headless+": sub-agent did not stop in time") {
			found = true
		}
	}
	if !found {
		t.Fatalf("event warnings = %v, want protected worktree warning", notes)
	}
}

func TestPruneWorktreesOnExitReportsProtectedWorktrees(t *testing.T) {
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, JoinTimeout: 20 * time.Millisecond})
	release := make(chan struct{})
	stuck := shutdownWorktree(t, "stuck")
	done := startShutdownChild(t, sup, "stuck", stuck, func(context.Context) (tool.ExecutionResult, error) {
		<-release
		return tool.ExecutionResult{}, nil
	})
	stopShutdownChild(t, release, done)
	var warnings []evt.Event
	rt := &cliRuntime{
		events:               evt.SinkFunc(func(e evt.Event) { warnings = append(warnings, e) }),
		delegationSupervisor: sup,
	}
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) { return 0, nil })
	plan.Request()
	rt.worktreeCleanup = plan

	shutdownDelegation(context.Background(), rt, delegation.CancelCauseUser)
	if got := protectedWorktrees(sup); !slices.Equal(got, []string{stuck}) {
		t.Fatalf("protectedWorktrees() = %v, want [%s]", got, stuck)
	}
	if len(warnings) != 1 {
		t.Fatalf("shutdown emitted %d warnings, want 1", len(warnings))
	}

	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&stderr)
	pruneWorktreesOnExitWith(context.Background(), cmd.ErrOrStderr(), nil, rt)
	if want := "Kept " + stuck + ": sub-agent did not stop in time."; !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), want)
	}

	shutdownDelegation(context.Background(), rt, delegation.CancelCauseSystem)
	if len(warnings) != 1 {
		t.Fatalf("second shutdown emitted more warnings: %d, want 1", len(warnings))
	}
}

func TestProtectedWorktreesNilSupervisor(t *testing.T) {
	if got := protectedWorktrees(nil); got != nil {
		t.Fatalf("protectedWorktrees(nil) = %v, want nil", got)
	}
}

func TestCloseRuntimeShutsDownSupervisorBeforeClosingResources(t *testing.T) {
	var order orderLog
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	startShutdownChild(t, sup, "child-1", "", func(ctx context.Context) (tool.ExecutionResult, error) {
		<-ctx.Done()
		order.add("child-stopped")
		return tool.ExecutionResult{}, nil
	})
	rt := cliRuntime{
		events:               evt.NoopSink{},
		delegationSupervisor: sup,
		closeFn:              func() error { order.add("close-runtime"); return nil },
	}

	closeRuntime(&rt)

	if got, want := order.snapshot(), []string{"child-stopped", "close-runtime"}; !slices.Equal(got, want) {
		t.Fatalf("close order = %v, want %v", got, want)
	}
}
