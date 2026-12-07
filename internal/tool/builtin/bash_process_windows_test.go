//go:build windows

package builtin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/luispabon/steiner/internal/proctree"
	"golang.org/x/sys/windows"
)

const (
	bashJobTestEnv         = "STEINER_BASH_JOB_TEST"
	bashKillHoldEnv        = "STEINER_BASH_KILL_TEST_HOLD"
	bashTestJobDeadline    = 75 * time.Second
	bashTestJobKillTimeout = 5 * time.Second

	// The fallback log messages warn assertions must match, so unrelated
	// process-global logging cannot satisfy or break them.
	bashKillTreeWarning   = "bash session: kill process tree failed, using direct process kill"
	bashKillDirectWarning = "bash session: direct process kill failed"
)

type bashChildProcess struct {
	pid    uint32
	handle windows.Handle
}

type bashProcessInfo struct {
	parent uint32
	name   string
}

func TestBashSessionTimeoutKillsBackgroundChildren(t *testing.T) {
	runInBashTestJob(t, "timeout", testBashTimeoutKillsBackgroundChildren)
}

func TestBashSessionCloseKillsBackgroundChildrenWindows(t *testing.T) {
	runInBashTestJob(t, "close", testBashCloseKillsBackgroundChildren)
}

func TestBashSessionRestartKillsOldTreeAndAttachesReplacement(t *testing.T) {
	runInBashTestJob(t, "restart", testBashRestartKillsOldTreeAndAttachesReplacement)
}

func runInBashTestJob(t *testing.T, name string, test func(*testing.T)) {
	t.Helper()
	if os.Getenv(bashJobTestEnv) == name {
		gate, err := os.Stdin.Read(make([]byte, 1))
		if err != nil || gate != 1 {
			t.Fatalf("read startup gate: bytes=%d error=%v", gate, err)
		}
		test(t)
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), bashJobTestEnv+"="+name)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("create child startup gate: %v", err)
	}
	output := &lockedBuffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start supervised test child: %v", err)
	}
	tree, treeErr := proctree.Attach(cmd)
	// Attach forbids a concurrent Wait, so the wait starts once it returns.
	waited := startBashTestWait(cmd)
	if treeErr != nil {
		exited, stopErr := stopBashTestJob(cmd, nil, waited)
		t.Fatalf("attach supervised test to kill-on-close job: %v (termination exited=%t error=%v)", treeErr, exited, stopErr)
	}
	defer func() {
		if err := tree.Close(); err != nil {
			t.Errorf("close supervised test job: %v", err)
		}
	}()
	if _, err := stdin.Write([]byte{1}); err != nil {
		exited, stopErr := stopBashTestJob(cmd, tree, waited)
		t.Fatalf("release child startup gate: %v (termination exited=%t error=%v)", err, exited, stopErr)
	}
	_ = stdin.Close()

	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("supervised test %s failed: %v\n%s", name, err, output.String())
		}
	case <-time.After(bashTestJobDeadline):
		exited, stopErr := stopBashTestJob(cmd, tree, waited)
		t.Fatalf("supervised test %s exceeded deadline (termination exited=%t error=%v)\n%s", name, exited, stopErr, output.String())
	}
}

// lockedBuffer lets the harness read captured output while the exec copy
// goroutines may still be writing it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startBashTestWait runs the only Cmd.Wait for the supervised subprocess so
// callers can bound the wait instead of blocking on a stuck child.
func startBashTestWait(cmd *exec.Cmd) <-chan error {
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	return waited
}

// stopBashTestJob kills the supervised subprocess tree, waits for it with a
// fixed bound, and reports kill and wait failures rather than blocking. A nil
// tree falls back to killing the subprocess directly.
func stopBashTestJob(cmd *exec.Cmd, tree *proctree.Tree, waited <-chan error) (exited bool, err error) {
	var errs []error
	if tree != nil {
		if killErr := tree.Kill(); killErr != nil {
			errs = append(errs, fmt.Errorf("kill supervised test tree: %w", killErr))
		}
	} else if killErr := cmd.Process.Kill(); killErr != nil {
		errs = append(errs, fmt.Errorf("kill supervised test: %w", killErr))
	}
	exited, waitErr := waitBashTestJob(waited)
	if waitErr != nil {
		errs = append(errs, fmt.Errorf("wait for supervised test: %w", waitErr))
	}
	return exited, errors.Join(errs...)
}

// waitBashTestJob reports whether a subprocess exited within the fixed wait
// bound, so no test path blocks on a process that never terminates.
func waitBashTestJob(waited <-chan error) (exited bool, err error) {
	select {
	case waitErr := <-waited:
		return true, waitErr
	case <-time.After(bashTestJobKillTimeout):
		return false, errors.New("did not exit within the wait bound")
	}
}

type failingKillBashTree struct{ kills int }

func (t *failingKillBashTree) Kill() error {
	t.kills++
	return errors.New("injected process tree kill failure")
}

func (t *failingKillBashTree) Close() error { return nil }

// TestBashKillHoldHelperProcess keeps a helper test process alive until stdin
// closes, giving the kill tests a live child to verify through a retained handle.
func TestBashKillHoldHelperProcess(t *testing.T) {
	if os.Getenv(bashKillHoldEnv) != "1" {
		t.Skip("helper process for bash kill tests")
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatalf("hold helper process until stdin closes: %v", err)
	}
}

func TestKillBashProcessNilTreeKillsDirectly(t *testing.T) {
	warnings := captureBashKillWarnings(t)
	cmd, children := startBashKillTestProcess(t)
	assertBashChildrenRunning(t, children)

	killBashProcess(cmd, nil)

	exited, waitErr := waitBashTestJob(startBashTestWait(cmd))
	if !exited {
		t.Fatalf("helper process did not exit after direct kill: %v", waitErr)
	}
	waitBashChildrenExit(t, children)
	if got := warnings(); got != "" {
		t.Errorf("direct kill logged kill-path warnings: %q", got)
	}
}

func TestKillBashProcessFallsBackToDirectKillWhenTreeKillFails(t *testing.T) {
	warnings := captureBashKillWarnings(t)
	cmd, children := startBashKillTestProcess(t)
	assertBashChildrenRunning(t, children)
	tree := &failingKillBashTree{}

	killBashProcess(cmd, tree)

	if tree.kills != 1 {
		t.Errorf("tree Kill calls = %d, want 1", tree.kills)
	}
	exited, waitErr := waitBashTestJob(startBashTestWait(cmd))
	if !exited {
		t.Fatalf("helper process did not exit after direct kill fallback: %v", waitErr)
	}
	if waitErr == nil {
		t.Error("killed helper process exited without an error, want a non-zero exit")
	}
	waitBashChildrenExit(t, children)
	got := warnings()
	if !strings.Contains(got, bashKillTreeWarning) {
		t.Errorf("missing tree kill warning, got %q", got)
	}
	if strings.Contains(got, bashKillDirectWarning) {
		t.Errorf("direct kill fallback failed, got %q", got)
	}
}

// startBashKillTestProcess starts a live helper process and retains its handle
// so kill behaviour is verified without PID reuse or unbounded waits.
func startBashKillTestProcess(t *testing.T) (*exec.Cmd, []bashChildProcess) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBashKillHoldHelperProcess$", "-test.timeout=120s")
	cmd.Env = append(os.Environ(), bashKillHoldEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("create helper process stdin: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper process: %v", err)
	}
	t.Cleanup(func() { _ = stdin.Close() })
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		exited, stopErr := stopBashTestJob(cmd, nil, startBashTestWait(cmd))
		t.Fatalf("open helper process handle: %v (termination exited=%t error=%v)", err, exited, stopErr)
	}
	children := []bashChildProcess{{pid: uint32(cmd.Process.Pid), handle: handle}}
	t.Cleanup(func() {
		if err := cleanupBashChildren(children); err != nil {
			t.Errorf("clean up helper process: %v", err)
		}
	})
	return cmd, children
}

// captureBashKillWarnings redirects the default logger, restoring it when the
// test ends, and returns only the warnings the bash kill fallbacks emit so
// unrelated process-global logging cannot affect the assertions.
func captureBashKillWarnings(t *testing.T) func() string {
	t.Helper()
	records := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(records, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return func() string {
		var killWarnings []string
		for _, line := range strings.Split(records.String(), "\n") {
			if strings.Contains(line, bashKillTreeWarning) || strings.Contains(line, bashKillDirectWarning) {
				killWarnings = append(killWarnings, line)
			}
		}
		return strings.Join(killWarnings, "\n")
	}
}

func testBashTimeoutKillsBackgroundChildren(t *testing.T) {
	s := newWindowsBashSession(t)
	rootPID := uint32(s.cmd.Process.Pid)
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 &"); err != nil {
		t.Fatalf("start background sleep: %v", err)
	}
	children := waitForBashChildren(t, rootPID)
	defer func() {
		if err := cleanupBashChildren(children); err != nil {
			t.Errorf("clean up child processes: %v", err)
		}
	}()
	assertBashChildrenRunning(t, children)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct {
		timedOut bool
		err      error
	}, 1)
	go func() {
		_, _, _, timedOut, err := s.execute(ctx, "wait")
		done <- struct {
			timedOut bool
			err      error
		}{timedOut: timedOut, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil || !got.timedOut {
			t.Fatalf("timed execution timedOut=%t err=%v, want timeout without error", got.timedOut, got.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed execution did not return")
	}
	waitBashChildrenExit(t, children)
}

func testBashCloseKillsBackgroundChildren(t *testing.T) {
	s := newWindowsBashSession(t)
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatal(err)
	}
	children := waitForBashChildren(t, uint32(s.cmd.Process.Pid))
	defer func() {
		if err := cleanupBashChildren(children); err != nil {
			t.Errorf("clean up child processes: %v", err)
		}
	}()
	assertBashChildrenRunning(t, children)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	waitBashChildrenExit(t, children)
}

func testBashRestartKillsOldTreeAndAttachesReplacement(t *testing.T) {
	s := newWindowsBashSession(t)
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatal(err)
	}
	oldChildren := waitForBashChildren(t, uint32(s.cmd.Process.Pid))
	defer func() {
		if err := cleanupBashChildren(oldChildren); err != nil {
			t.Errorf("clean up old child processes: %v", err)
		}
	}()
	assertBashChildrenRunning(t, oldChildren)

	if err := s.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if s.tree == nil {
		t.Fatal("replacement session has no attached process tree")
	}
	waitBashChildrenExit(t, oldChildren)

	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatal(err)
	}
	newChildren := waitForBashChildren(t, uint32(s.cmd.Process.Pid))
	defer func() {
		if err := cleanupBashChildren(newChildren); err != nil {
			t.Errorf("clean up replacement child processes: %v", err)
		}
	}()
	assertBashChildrenRunning(t, newChildren)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	waitBashChildrenExit(t, newChildren)
}

func newWindowsBashSession(t *testing.T) *BashSession {
	t.Helper()
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("Git Bash unavailable: %v", err)
	}
	s := NewBashSession()
	s.BashPath = launch.Path
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func waitForBashChildren(t *testing.T, root uint32) []bashChildProcess {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		children, err := bashSleepChildren(root)
		if err != nil {
			t.Fatalf("discover sleep.exe child: %v", err)
		}
		if len(children) != 0 {
			return children
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("sleep.exe child was not discovered before deadline" + bashProcessDiagnostics(root))
	return nil
}

// bashProcessDiagnostics reports the shell and sleep.exe entries visible at
// discovery failure so a broken parent chain shows up in the test output.
func bashProcessDiagnostics(root uint32) string {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return fmt.Sprintf(": enumerate processes: %v", err)
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return fmt.Sprintf(": enumerate processes: %v", err)
	}
	processes := make(map[uint32]bashProcessInfo)
	for {
		processes[entry.ProcessID] = bashProcessInfo{parent: entry.ParentProcessID, name: windows.UTF16ToString(entry.ExeFile[:])}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}
	var lines []string
	if shell, ok := processes[root]; ok {
		lines = append(lines, fmt.Sprintf("shell %s pid=%d parent=%d", shell.name, root, shell.parent))
	} else {
		lines = append(lines, fmt.Sprintf("shell pid=%d missing from snapshot", root))
	}
	for pid, info := range processes {
		if !strings.EqualFold(filepath.Base(info.name), "sleep.exe") {
			continue
		}
		trace := []string{fmt.Sprintf("%s pid=%d parent=%d", info.name, pid, info.parent)}
		for parent := info.parent; parent != 0; {
			ancestor, ok := processes[parent]
			if !ok {
				trace = append(trace, fmt.Sprintf("pid=%d missing", parent))
				break
			}
			trace = append(trace, fmt.Sprintf("%s pid=%d", ancestor.name, parent))
			parent = ancestor.parent
		}
		lines = append(lines, strings.Join(trace, " -> "))
	}
	return fmt.Sprintf(" (root pid=%d): %s", root, strings.Join(lines, "; "))
}

func bashSleepChildren(root uint32) ([]bashChildProcess, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return nil, err
	}
	processes := make(map[uint32]bashProcessInfo)
	for {
		processes[entry.ProcessID] = bashProcessInfo{parent: entry.ParentProcessID, name: windows.UTF16ToString(entry.ExeFile[:])}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if err == windows.ERROR_NO_MORE_FILES {
				break
			}
			return nil, err
		}
	}
	var children []bashChildProcess
	for pid, info := range processes {
		if !strings.EqualFold(filepath.Base(info.name), "sleep.exe") || !isBashDescendant(processes, info.parent, root) {
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
		if err != nil {
			if cleanupErr := cleanupBashChildren(children); cleanupErr != nil {
				return nil, errors.Join(err, cleanupErr)
			}
			return nil, err
		}
		children = append(children, bashChildProcess{pid: pid, handle: handle})
	}
	return children, nil
}

func isBashDescendant(parents map[uint32]bashProcessInfo, pid, root uint32) bool {
	visited := make(map[uint32]struct{})
	for pid != 0 {
		if pid == root {
			return true
		}
		if _, seen := visited[pid]; seen {
			return false
		}
		visited[pid] = struct{}{}
		process, ok := parents[pid]
		if !ok {
			return false
		}
		pid = process.parent
	}
	return false
}

func assertBashChildrenRunning(t *testing.T, children []bashChildProcess) {
	t.Helper()
	if len(children) == 0 {
		t.Fatal("no child process handles retained")
	}
	for _, child := range children {
		status, err := windows.WaitForSingleObject(child.handle, 0)
		if err != nil {
			t.Fatalf("check child %d before teardown: %v", child.pid, err)
		}
		if status != uint32(windows.WAIT_TIMEOUT) {
			t.Fatalf("child %d was not running before teardown, wait status %d", child.pid, status)
		}
	}
}

func waitBashChildrenExit(t *testing.T, children []bashChildProcess) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		allExited := true
		for _, child := range children {
			status, err := windows.WaitForSingleObject(child.handle, 0)
			if err != nil {
				t.Fatalf("wait on retained child %d handle: %v", child.pid, err)
			}
			if status == uint32(windows.WAIT_TIMEOUT) {
				allExited = false
			} else if status != uint32(windows.WAIT_OBJECT_0) {
				t.Fatalf("unexpected wait status for child %d: %d", child.pid, status)
			}
		}
		if allExited {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("retained child process survived teardown")
}

func cleanupBashChildren(children []bashChildProcess) error {
	var errs []error
	for _, child := range children {
		status, err := windows.WaitForSingleObject(child.handle, 0)
		if err != nil {
			errs = append(errs, fmt.Errorf("check child %d during cleanup: %w", child.pid, err))
		} else if status == uint32(windows.WAIT_TIMEOUT) {
			if err := windows.TerminateProcess(child.handle, 1); err != nil {
				errs = append(errs, fmt.Errorf("terminate surviving child %d: %w", child.pid, err))
			} else if status, err := windows.WaitForSingleObject(child.handle, uint32(5*time.Second/time.Millisecond)); err != nil {
				errs = append(errs, fmt.Errorf("wait for terminated child %d: %w", child.pid, err))
			} else if status != uint32(windows.WAIT_OBJECT_0) {
				errs = append(errs, fmt.Errorf("child %d did not exit during cleanup, wait status %d", child.pid, status))
			}
		} else if status != uint32(windows.WAIT_OBJECT_0) {
			errs = append(errs, fmt.Errorf("unexpected child %d cleanup wait status %d", child.pid, status))
		}
		if err := windows.CloseHandle(child.handle); err != nil {
			errs = append(errs, fmt.Errorf("close child %d handle: %w", child.pid, err))
		}
	}
	return errors.Join(errs...)
}
