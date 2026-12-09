//go:build windows

package tool

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	subprocessChildEnv          = "STEINER_TOOL_SUBPROCESS_CHILD"
	subprocessGrandchildPIDFile = "grandchild.pid"
	subprocessExitGateFile      = "child.exit"
	subprocessTestTimeout       = 20 * time.Second
	subprocessExitTimeout       = 10 * time.Second

	// The fallback log messages warn assertions must match, so unrelated
	// process-global logging cannot satisfy or break them.
	subprocessAttachWarning = "tool subprocess: attach process tree failed, using direct process kill"
	subprocessKillWarning   = "tool subprocess: kill process tree failed, using direct process kill"
)

func TestSubprocessChildTree(t *testing.T) {
	requireSubprocessChild(t)
	spawnAttachedGrandchild(t, os.Stderr)
	// Stay alive until the process tree is killed; the grandchild cannot exit
	// on its own within the test window.
	time.Sleep(10 * time.Minute)
}

func TestSubprocessChildTreeExit(t *testing.T) {
	requireSubprocessChild(t)
	spawnAttachedGrandchild(t, nil)
	// Hold the exit until the test retains the grandchild handle, so the job
	// close that kills the grandchild cannot race PID reuse.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(subprocessExitGateFile); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("exit gate file was not written before deadline")
}

// spawnAttachedGrandchild gates the grandchild on attachment, since a
// descendant created before proctree.Attach is not in the job object and would
// survive its close, and records its pid. A nil output keeps the grandchild
// from holding the child's pipes open after the child exits.
func spawnAttachedGrandchild(t *testing.T, output io.Writer) {
	t.Helper()
	waitAttachedJob(t)
	grandchild := exec.CommandContext(context.Background(), subprocessTestExecutable(t), "-test.run=^TestSubprocessChildIdle$")
	grandchild.Stdout = output
	grandchild.Stderr = output
	if err := grandchild.Start(); err != nil {
		t.Fatalf("start grandchild: %v", err)
	}
	if err := os.WriteFile(subprocessGrandchildPIDFile, []byte(strconv.Itoa(grandchild.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write grandchild pid: %v", err)
	}
}

func TestSubprocessChildIdle(t *testing.T) {
	requireSubprocessChild(t)
	time.Sleep(10 * time.Minute)
}

func TestSubprocessChildExit(t *testing.T) {
	requireSubprocessChild(t)
}

func requireSubprocessChild(t *testing.T) {
	t.Helper()
	if os.Getenv(subprocessChildEnv) != "1" {
		t.Skip("runs as a re-executed child process only")
	}
}

// subprocessTestExecutable returns the absolute path of the running test
// binary, which children re-execute; os.Args[0] can be a bare relative name.
func subprocessTestExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	return path
}

type jobProcessIDList struct {
	assignedProcesses uint32
	processIDsInList  uint32
	processIDList     [64]uintptr
}

// jobMemberIDs lists the processes in the calling process's job object; a zero
// job handle means that job.
func jobMemberIDs() ([]uint32, error) {
	var list jobProcessIDList
	if err := windows.QueryInformationJobObject(0, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
		return nil, err
	}
	if list.processIDsInList > uint32(len(list.processIDList)) {
		return nil, errors.New("job process list exceeds buffer")
	}
	ids := make([]uint32, 0, list.processIDsInList)
	for i := uint32(0); i < list.processIDsInList; i++ {
		ids = append(ids, uint32(list.processIDList[i]))
	}
	return ids, nil
}

// jobHasKillOnClose reports whether the calling process's innermost job object
// is one proctree created: only it sets kill-on-job-close.
func jobHasKillOnClose() (bool, error) {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return false, err
	}
	return info.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE != 0, nil
}

// waitAttachedJob blocks until the tool has attached this process to its
// kill-on-close job object, which holds only this process at that point. A
// process outside any job reports an error and an inherited job lacks the flag,
// so neither passes the gate early. A process already in a kill-on-close job
// fails instead of gating unsoundly.
func waitAttachedJob(t *testing.T) {
	t.Helper()
	self := uint32(os.Getpid())
	if attached, err := jobHasKillOnClose(); err == nil && attached {
		// The tool may attach before this process reaches the gate, which is
		// the state the gate waits for; only an unusual pre-existing
		// kill-on-close job would skip the wait, and the grandchild assertions
		// still fail if it was created outside the tool's job object.
		if ids, err := jobMemberIDs(); err == nil && len(ids) == 1 && ids[0] == self {
			return
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		attached, err := jobHasKillOnClose()
		if err == nil && attached {
			ids, err := jobMemberIDs()
			if err == nil && len(ids) == 1 && ids[0] == self {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	attached, attachErr := jobHasKillOnClose()
	members, memberErr := jobMemberIDs()
	t.Fatalf("process was not attached to its own job object before deadline (kill-on-close %t error %v, members %v error %v)", attached, attachErr, members, memberErr)
}

func TestSubprocessTreeCancellationKillsGrandchild(t *testing.T) {
	t.Setenv(subprocessChildEnv, "1")
	workDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, subprocessTestExecutable(t), "-test.run=^TestSubprocessChildTree$")
	cmd.Dir = workDir
	output := &subprocessBuffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	holder := applySubprocessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start tree child: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if cmd.Process != nil {
			_ = cmd.Process.Kill() // the tree close below covers a surviving child
		}
		holder.release()
	})
	holder.attach(cmd)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	grandchildPID := waitSubprocessPIDFile(t, filepath.Join(workDir, subprocessGrandchildPIDFile), output)
	grandchild := openSubprocessHandle(t, grandchildPID)
	assertSubprocessRunning(t, grandchild, "grandchild")

	cancel()
	waitKilled(t, waited, "tree child")
	waitSubprocessExit(t, grandchild, "grandchild")
}

func TestSubprocessTreeAttachFailureLeavesNoTree(t *testing.T) {
	t.Setenv(subprocessChildEnv, "1")
	warnings := captureSubprocessWarnings(t)
	cmd := exec.CommandContext(context.Background(), subprocessTestExecutable(t), "-test.run=^TestSubprocessChildExit$")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start exit child: %v", err)
	}
	// Keep a handle open across Wait so the pid cannot be reused before the
	// attach below sees the exited process.
	process := openSubprocessHandle(t, uint32(cmd.Process.Pid))
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit child: %v", err)
	}
	holder := &subprocessTreeHolder{}
	holder.attach(cmd)
	if tree := attachedTree(holder); tree != nil {
		t.Fatalf("attach on an exited process kept a tree: %v", tree)
	}
	holder.release()
	holder.release()
	if status, err := windows.WaitForSingleObject(process, 0); err != nil {
		t.Fatalf("check exit child: %v", err)
	} else if status != uint32(windows.WAIT_OBJECT_0) {
		t.Fatalf("exit child still running after Wait (wait status %#x)", status)
	}
	if got := warnings(); !strings.Contains(got, subprocessAttachWarning) {
		t.Errorf("missing attach failure warning, got %q", got)
	}
}

func TestSubprocessTreeCancelWithoutTreeKillsDirectProcess(t *testing.T) {
	t.Setenv(subprocessChildEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, subprocessTestExecutable(t), "-test.run=^TestSubprocessChildIdle$")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	holder := applySubprocessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start idle child: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if cmd.Process != nil {
			_ = cmd.Process.Kill() // already exited after cancellation
		}
		holder.release()
	})
	// No attach, as after a failed attachment: cancellation must fall back to
	// killing the direct process.
	process := openSubprocessHandle(t, uint32(cmd.Process.Pid))
	assertSubprocessRunning(t, process, "idle child")
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	cancel()
	waitKilled(t, waited, "idle child")
	waitSubprocessExit(t, process, "idle child")
}

type stubProcessTree struct {
	mu      sync.Mutex
	kills   int
	closes  int
	killErr error
}

func (s *stubProcessTree) Kill() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kills++
	return s.killErr
}

func (s *stubProcessTree) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
	return nil
}

func TestSubprocessTreeKillFailureFallsBackToDirectKill(t *testing.T) {
	t.Setenv(subprocessChildEnv, "1")
	warnings := captureSubprocessWarnings(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, subprocessTestExecutable(t), "-test.run=^TestSubprocessChildIdle$")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	holder := applySubprocessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start idle child: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if cmd.Process != nil {
			_ = cmd.Process.Kill() // already exited after cancellation
		}
		holder.release()
	})
	stub := &stubProcessTree{killErr: errors.New("terminate job object")}
	holder.mu.Lock()
	holder.tree = stub
	holder.mu.Unlock()
	process := openSubprocessHandle(t, uint32(cmd.Process.Pid))
	assertSubprocessRunning(t, process, "idle child")
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	cancel()
	waitKilled(t, waited, "idle child")
	waitSubprocessExit(t, process, "idle child")
	holder.release()
	holder.release()
	if stub.kills != 1 {
		t.Errorf("tree kills = %d, want 1", stub.kills)
	}
	if stub.closes != 1 {
		t.Errorf("tree closes = %d, want 1", stub.closes)
	}
	if got := warnings(); !strings.Contains(got, subprocessKillWarning) {
		t.Errorf("missing tree kill warning, got %q", got)
	}
}

func TestRunSubprocessCancellationKillsGrandchild(t *testing.T) {
	t.Setenv(subprocessChildEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workDir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		def := ToolDef{Name: "tree", ExecPath: subprocessTestExecutable(t), Subcommand: "-test.run=^TestSubprocessChildTree$"}
		_, _, runErr := runSubprocess(ctx, def, nil, workDir, 1024, ResolvedSandbox{Wrapper: Unsandboxed{}})
		done <- runErr
	}()

	grandchildPID := waitSubprocessPIDFile(t, filepath.Join(workDir, subprocessGrandchildPIDFile), nil)
	grandchild := openSubprocessHandle(t, grandchildPID)
	assertSubprocessRunning(t, grandchild, "grandchild")

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runSubprocess() error = %v, want context.Canceled", err)
		}
	case <-time.After(subprocessTestTimeout):
		t.Fatal("runSubprocess() did not return after cancellation")
	}
	waitSubprocessExit(t, grandchild, "grandchild")
}

func TestRunSubprocessNormalExitKillsRemainingGrandchild(t *testing.T) {
	t.Setenv(subprocessChildEnv, "1")
	workDir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		def := ToolDef{Name: "tree-exit", ExecPath: subprocessTestExecutable(t), Subcommand: "-test.run=^TestSubprocessChildTreeExit$"}
		_, _, runErr := runSubprocess(context.Background(), def, nil, workDir, 1024, ResolvedSandbox{Wrapper: Unsandboxed{}})
		done <- runErr
	}()

	grandchildPID := waitSubprocessPIDFile(t, filepath.Join(workDir, subprocessGrandchildPIDFile), nil)
	grandchild := openSubprocessHandle(t, grandchildPID)
	assertSubprocessRunning(t, grandchild, "grandchild")
	if err := os.WriteFile(filepath.Join(workDir, subprocessExitGateFile), nil, 0o600); err != nil {
		t.Fatalf("release child exit gate: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runSubprocess() error = %v, want nil after a normal exit", err)
		}
	case <-time.After(subprocessTestTimeout):
		t.Fatal("runSubprocess() did not return after the child exited")
	}
	// The job close after Wait terminates the grandchild left behind by the
	// normally exited root process.
	waitSubprocessExit(t, grandchild, "grandchild")
}

// waitKilled fails unless Wait returns an error after cancellation. A
// terminated process reports its exit status rather than the context error, so
// only termination is asserted here; runSubprocess maps ctx.Err() on top.
func waitKilled(t *testing.T, waited <-chan error, what string) {
	t.Helper()
	select {
	case err := <-waited:
		if err == nil {
			t.Fatalf("%s exited successfully, want an error after cancellation", what)
		}
	case <-time.After(subprocessTestTimeout):
		t.Fatalf("%s did not exit after cancellation", what)
	}
}

// waitSubprocessPIDFile reads the grandchild pid the tree child writes only
// after attachment, so a returned pid proves the process is in the job object.
func waitSubprocessPIDFile(t *testing.T, path string, childOutput *subprocessBuffer) uint32 {
	t.Helper()
	deadline := time.Now().Add(subprocessTestTimeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, parseErr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32); parseErr == nil && pid != 0 {
				return uint32(pid)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childOutput != nil {
		t.Fatalf("grandchild pid file %s was not written before deadline; child output:\n%s", path, childOutput.String())
	}
	t.Fatalf("grandchild pid file %s was not written before deadline", path)
	return 0
}

// openSubprocessHandle retains a handle on pid so PID reuse cannot affect the
// exit assertions.
func openSubprocessHandle(t *testing.T, pid uint32) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(handle) })
	return handle
}

func assertSubprocessRunning(t *testing.T, handle windows.Handle, what string) {
	t.Helper()
	status, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		t.Fatalf("check %s: %v", what, err)
	}
	if status != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("%s exited before it was killed (wait status %#x)", what, status)
	}
}

func waitSubprocessExit(t *testing.T, handle windows.Handle, what string) {
	t.Helper()
	deadline := time.Now().Add(subprocessExitTimeout)
	for time.Now().Before(deadline) {
		status, err := windows.WaitForSingleObject(handle, 50)
		if err != nil {
			t.Fatalf("wait for %s exit: %v", what, err)
		}
		if status == uint32(windows.WAIT_OBJECT_0) {
			return
		}
	}
	t.Fatalf("%s did not exit within %s", what, subprocessExitTimeout)
}

func attachedTree(h *subprocessTreeHolder) processTree {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tree
}

// captureSubprocessWarnings redirects the default logger, restoring it when the
// test ends, and returns only the warnings the subprocess tree fallbacks emit.
func captureSubprocessWarnings(t *testing.T) func() string {
	t.Helper()
	records := &subprocessBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(records, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return func() string {
		var fallbacks []string
		for _, line := range strings.Split(records.String(), "\n") {
			if strings.Contains(line, subprocessAttachWarning) || strings.Contains(line, subprocessKillWarning) {
				fallbacks = append(fallbacks, line)
			}
		}
		return strings.Join(fallbacks, "\n")
	}
}

// subprocessBuffer lets a test read child output while the exec copy
// goroutines may still be writing it.
type subprocessBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *subprocessBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *subprocessBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
