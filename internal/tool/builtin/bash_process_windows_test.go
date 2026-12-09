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

	"golang.org/x/sys/windows"

	"github.com/luispabon/steiner/internal/proctree"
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

	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=90s")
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
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestBashKillHoldHelperProcess$", "-test.timeout=120s")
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
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatalf("start background sleep: %v", err)
	}
	children := waitForBashChildren(t, nil)
	defer func() {
		if err := cleanupBashChildren(children); err != nil {
			t.Errorf("clean up child processes: %v", err)
		}
	}()
	assertBashChildrenRunning(t, children)

	// The deadline starts only once the sleep child is observed, so Git Bash
	// startup latency cannot consume the window the kill assertion needs.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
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
	children := waitForBashChildren(t, nil)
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
	oldChildren := waitForBashChildren(t, nil)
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
	newChildren := waitForBashChildren(t, bashChildPIDs(oldChildren))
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

func waitForBashChildren(t *testing.T, exclude map[uint32]struct{}) []bashChildProcess {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		children, err := bashJobSleepChildren(exclude)
		if err != nil {
			t.Fatalf("discover sleep.exe child: %v", err)
		}
		if len(children) == 1 {
			return children
		}
		if len(children) > 1 {
			closeErr := closeBashChildHandles(children)
			t.Fatalf("discovered %d sleep.exe children, want 1 (close handles: %v)%s", len(children), closeErr, bashJobDiagnostics())
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("sleep.exe child was not discovered before deadline" + bashJobDiagnostics())
	return nil
}

func bashChildPIDs(children []bashChildProcess) map[uint32]struct{} {
	pids := make(map[uint32]struct{}, len(children))
	for _, child := range children {
		pids[child.pid] = struct{}{}
	}
	return pids
}

type bashJobProcessIDList struct {
	assignedProcesses uint32
	processIDsInList  uint32
	processIDList     [1]uintptr
}

// bashJobProcessIDs lists the processes in the supervisor job. A zero job handle
// means the caller's own job, which runInBashTestJob attached this test process
// to, so only this test's shell and its descendants are listed regardless of
// Windows parentage.
func bashJobProcessIDs() ([]uint32, error) {
	capacity := 64
	// Bounded retries cover processes joining the job between the query and the copy.
	for attempt := 0; attempt < 4; attempt++ {
		size := uint32(unsafe.Offsetof(bashJobProcessIDList{}.processIDList)) + uint32(capacity)*uint32(unsafe.Sizeof(uintptr(0)))
		raw := make([]uint64, (size+7)/8)
		list := (*bashJobProcessIDList)(unsafe.Pointer(&raw[0]))
		err := windows.QueryInformationJobObject(0, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(list)), size, nil)
		if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
			return nil, fmt.Errorf("query supervisor job processes: %w", err)
		}
		if err != nil || list.assignedProcesses > uint32(capacity) {
			capacity *= 2
			continue
		}
		// processIDList is a one-element placeholder; raw backs capacity entries.
		entries := unsafe.Slice(&list.processIDList[0], capacity)
		ids := make([]uint32, 0, list.processIDsInList)
		for i := 0; i < int(list.processIDsInList); i++ {
			ids = append(ids, uint32(entries[i]))
		}
		return ids, nil
	}
	return nil, errors.New("query supervisor job processes: process list too large")
}

// bashJobSleepChildren returns the running sleep.exe processes in the supervisor
// job that are not in exclude, keeping a handle open so a PID cannot be reused
// before the handles are closed.
func bashJobSleepChildren(exclude map[uint32]struct{}) ([]bashChildProcess, error) {
	ids, err := bashJobProcessIDs()
	if err != nil {
		return nil, err
	}
	self := uint32(os.Getpid())
	var candidates []bashChildProcess
	for _, pid := range ids {
		if pid == 0 || pid == self {
			continue
		}
		if _, skip := exclude[pid]; skip {
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
		if err != nil {
			if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
				continue // exited between the job query and the open
			}
			return nil, errors.Join(fmt.Errorf("open job process %d: %w", pid, err), closeBashChildHandles(candidates))
		}
		name, err := bashProcessImageName(handle)
		if err != nil {
			releaseBashHandle(handle)
			return nil, errors.Join(fmt.Errorf("query image name of job process %d: %w", pid, err), closeBashChildHandles(candidates))
		}
		if !strings.EqualFold(filepath.Base(name), "sleep.exe") {
			releaseBashHandle(handle)
			continue
		}
		status, err := windows.WaitForSingleObject(handle, 0)
		if err != nil {
			releaseBashHandle(handle)
			return nil, errors.Join(fmt.Errorf("check job process %d: %w", pid, err), closeBashChildHandles(candidates))
		}
		if status != uint32(windows.WAIT_TIMEOUT) {
			releaseBashHandle(handle)
			continue
		}
		candidates = append(candidates, bashChildProcess{pid: pid, handle: handle})
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	// Recheck membership with the handles open: an open handle keeps the PID
	// alive, so a match now proves the handle is the job member rather than a
	// process that reused the PID after the first query.
	current, err := bashJobProcessIDs()
	if err != nil {
		return nil, errors.Join(err, closeBashChildHandles(candidates))
	}
	member := make(map[uint32]struct{}, len(current))
	for _, pid := range current {
		member[pid] = struct{}{}
	}
	var children []bashChildProcess
	for _, candidate := range candidates {
		if _, ok := member[candidate.pid]; ok {
			children = append(children, candidate)
			continue
		}
		releaseBashHandle(candidate.handle)
	}
	return children, nil
}

// Windows caps a process image path at 32767 UTF-16 characters.
const bashImageNameMaxChars = 1 << 15

// bashProcessImageName returns the full image path of a process handle, growing
// the buffer on ERROR_INSUFFICIENT_BUFFER up to the Windows path limit.
func bashProcessImageName(handle windows.Handle) (string, error) {
	buffer := make([]uint16, windows.MAX_PATH)
	for {
		size := uint32(len(buffer))
		err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size)
		if err == nil {
			return windows.UTF16ToString(buffer[:size]), nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return "", err
		}
		if len(buffer) >= bashImageNameMaxChars {
			return "", fmt.Errorf("process image path exceeds %d characters: %w", bashImageNameMaxChars, err)
		}
		buffer = make([]uint16, min(len(buffer)*2, bashImageNameMaxChars))
	}
}

// releaseBashHandle drops a handle whose close error cannot be acted on: the
// process was already classified, or the caller is failing the test.
func releaseBashHandle(handle windows.Handle) {
	_ = windows.CloseHandle(handle)
}

func closeBashChildHandles(children []bashChildProcess) error {
	var errs []error
	for _, child := range children {
		if err := windows.CloseHandle(child.handle); err != nil {
			errs = append(errs, fmt.Errorf("close child %d handle: %w", child.pid, err))
		}
	}
	return errors.Join(errs...)
}

// bashJobDiagnostics lists the supervisor job's processes when child discovery
// fails, so a missing or misnamed child is diagnosable without parent chains.
func bashJobDiagnostics() string {
	ids, err := bashJobProcessIDs()
	if err != nil {
		return fmt.Sprintf(" (list job processes: %v)", err)
	}
	self := uint32(os.Getpid())
	entries := make([]string, 0, len(ids))
	for _, pid := range ids {
		if pid == self {
			entries = append(entries, fmt.Sprintf("self pid=%d", pid))
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			entries = append(entries, fmt.Sprintf("pid=%d open failed: %v", pid, err))
			continue
		}
		name, nameErr := bashProcessImageName(handle)
		releaseBashHandle(handle)
		if nameErr != nil {
			entries = append(entries, fmt.Sprintf("pid=%d name failed: %v", pid, nameErr))
			continue
		}
		entries = append(entries, fmt.Sprintf("%s pid=%d", name, pid))
	}
	return fmt.Sprintf(" (job processes: %s)", strings.Join(entries, "; "))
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
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("check child %d during cleanup: %w", child.pid, err))
		case status == uint32(windows.WAIT_TIMEOUT):
			if err := windows.TerminateProcess(child.handle, 1); err != nil {
				// A child that exits between the wait check and the terminate call
				// reports access denied; only a still-running child is a failure.
				if status, waitErr := windows.WaitForSingleObject(child.handle, 0); waitErr != nil {
					errs = append(errs, fmt.Errorf("check child %d after terminate failure: %w", child.pid, waitErr))
				} else if status != uint32(windows.WAIT_OBJECT_0) {
					errs = append(errs, fmt.Errorf("terminate surviving child %d: %w", child.pid, err))
				}
			} else if status, err := windows.WaitForSingleObject(child.handle, uint32(5*time.Second/time.Millisecond)); err != nil {
				errs = append(errs, fmt.Errorf("wait for terminated child %d: %w", child.pid, err))
			} else if status != uint32(windows.WAIT_OBJECT_0) {
				errs = append(errs, fmt.Errorf("child %d did not exit during cleanup, wait status %d", child.pid, status))
			}
		case status != uint32(windows.WAIT_OBJECT_0):
			errs = append(errs, fmt.Errorf("unexpected child %d cleanup wait status %d", child.pid, status))
		}
		if err := windows.CloseHandle(child.handle); err != nil {
			errs = append(errs, fmt.Errorf("close child %d handle: %w", child.pid, err))
		}
	}
	return errors.Join(errs...)
}
