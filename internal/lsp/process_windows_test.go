//go:build windows

package lsp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// treeHelperEnv selects the behaviour of the helper process these tests spawn.
const treeHelperEnv = "STEINER_LSP_TREE_HELPER"

// TestLSPWindowsTreeHelper is not a test: it is the entry point of the helper
// processes the tree tests spawn, and does nothing in a normal test run.
func TestLSPWindowsTreeHelper(t *testing.T) {
	switch os.Getenv(treeHelperEnv) {
	case "":
		return
	case "sleep", "child":
		time.Sleep(time.Minute)
		return
	case "spawn":
		runTreeRootHelper(false)
		return
	case "spawn-inherit":
		runTreeRootHelper(true)
		return
	case "spawn-silent":
		runTreeSilentHelper()
		return
	default:
		t.Fatalf("unknown helper mode %q", os.Getenv(treeHelperEnv))
	}
}

// runTreeRootHelper waits for a line on stdin before spawning a grandchild, so
// the test's tree attachment always precedes the spawn. It then waits for stdin
// EOF, which lets the test make the root exit while the grandchild lives on.
// inheritStderr hands the root's stderr handle to the grandchild, which keeps a
// non-file stderr writer's pipe open after the root exits.
func runTreeRootHelper(inheritStderr bool) {
	reader := bufio.NewReader(os.Stdin)
	if _, err := reader.ReadString('\n'); err != nil {
		os.Exit(2)
	}
	cmd := treeGrandchild()
	if inheritStderr {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Start(); err != nil {
		os.Exit(3)
	}
	fmt.Println(cmd.Process.Pid)
	_, _ = io.Copy(io.Discard, reader)
	// Exit without reaping the grandchild, so the parent's Wait sees the root
	// exit while the grandchild is still running.
	os.Exit(0)
}

// runTreeSilentHelper never answers the LSP handshake. It reads one byte of the
// initialize frame before spawning its grandchild, which proves the tree was
// attached, then reports both PIDs on stderr and stalls.
func runTreeSilentHelper() {
	var b [1]byte
	if _, err := os.Stdin.Read(b[:]); err != nil {
		os.Exit(2)
	}
	cmd := treeGrandchild()
	if err := cmd.Start(); err != nil {
		os.Exit(3)
	}
	fmt.Fprintf(os.Stderr, "%d\n%d\n", os.Getpid(), cmd.Process.Pid)
	time.Sleep(time.Minute)
}

func treeGrandchild() *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.CommandContext(context.Background(), exe, "-test.run=^TestLSPWindowsTreeHelper$")
	cmd.Env = append(os.Environ(), treeHelperEnv+"=child")
	return cmd
}

// TestExecProcessKillTerminatesTree pins that the transport's kill path
// terminates a gated grandchild as well as the server process.
func TestExecProcessKillTerminatesTree(t *testing.T) {
	cmd, stdin, stdout := startTreeHelper(t, "spawn")
	proc := newExecProcess(cmd)
	rootHandle := openSyncProcess(t, uint32(cmd.Process.Pid))
	t.Cleanup(func() { _ = windows.CloseHandle(rootHandle) })

	if _, err := io.WriteString(stdin, "spawn\n"); err != nil {
		t.Fatalf("gate the helper: %v", err)
	}
	grandchild := readHelperPID(t, stdout)
	grandchildHandle := openSyncProcess(t, uint32(grandchild))
	t.Cleanup(func() { _ = windows.CloseHandle(grandchildHandle) })
	t.Cleanup(func() { terminateHandle(grandchildHandle) })

	proc.Kill()

	waitExited(t, rootHandle)
	waitExited(t, grandchildHandle)
	waitProcessExited(t, proc)
}

// TestExecProcessCloseTerminatesTreeAfterExit pins that the Wait goroutine's
// tree close reaps descendants the server leaves behind when it exits on its own.
func TestExecProcessCloseTerminatesTreeAfterExit(t *testing.T) {
	cmd, stdin, stdout := startTreeHelper(t, "spawn")
	proc := newExecProcess(cmd)
	rootHandle := openSyncProcess(t, uint32(cmd.Process.Pid))
	t.Cleanup(func() { _ = windows.CloseHandle(rootHandle) })

	if _, err := io.WriteString(stdin, "spawn\n"); err != nil {
		t.Fatalf("gate the helper: %v", err)
	}
	grandchild := readHelperPID(t, stdout)
	grandchildHandle := openSyncProcess(t, uint32(grandchild))
	t.Cleanup(func() { _ = windows.CloseHandle(grandchildHandle) })
	t.Cleanup(func() { terminateHandle(grandchildHandle) })

	if err := stdin.Close(); err != nil {
		t.Fatalf("close helper stdin: %v", err)
	}
	waitExited(t, rootHandle)
	waitExited(t, grandchildHandle)
	waitProcessExited(t, proc)
}

// TestExecProcessWaitBoundedWhenDescendantHoldsStderr pins the Windows WaitDelay
// bound: stderr is a non-file writer, so os/exec copies it through a pipe, and
// the grandchild inherits that pipe. Only the bound lets Wait return after the
// root exits, so the tree close can reap the grandchild.
func TestExecProcessWaitBoundedWhenDescendantHoldsStderr(t *testing.T) {
	cmd, stdin, stdout := treeHelperCommand(t, "spawn-inherit")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	setWaitDelay(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	proc := newExecProcess(cmd)
	rootHandle := openSyncProcess(t, uint32(cmd.Process.Pid))
	t.Cleanup(func() { _ = windows.CloseHandle(rootHandle) })

	if _, err := io.WriteString(stdin, "spawn\n"); err != nil {
		t.Fatalf("gate the helper: %v", err)
	}
	grandchild := readHelperPID(t, stdout)
	grandchildHandle := openSyncProcess(t, uint32(grandchild))
	t.Cleanup(func() { _ = windows.CloseHandle(grandchildHandle) })
	t.Cleanup(func() { terminateHandle(grandchildHandle) })

	closedAt := time.Now()
	if err := stdin.Close(); err != nil {
		t.Fatalf("close helper stdin: %v", err)
	}
	waitExited(t, rootHandle)
	result, err := windows.WaitForSingleObject(grandchildHandle, 0)
	if err != nil {
		t.Fatalf("check grandchild liveness: %v", err)
	}
	if result == uint32(windows.WAIT_OBJECT_0) {
		t.Fatal("grandchild exited with the root; the inherited stderr case was not exercised")
	}

	select {
	case <-proc.Exited():
	case <-time.After(waitDelayAfterExit + 10*time.Second):
		t.Fatal("Exited did not close within the WaitDelay bound")
	}
	if elapsed := time.Since(closedAt); elapsed > waitDelayAfterExit+10*time.Second {
		t.Fatalf("Wait took %v, want it bounded by WaitDelay", elapsed)
	}
	waitExited(t, grandchildHandle)
}

// TestNewTransportCancelTerminatesTree pins that cancelling the handshake
// terminates the spawned helper and its gated grandchild.
func TestNewTransportCancelTerminatesTree(t *testing.T) {
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	t.Cleanup(func() { _ = stderrR.Close() })

	spec := TransportSpec{
		Command: helperExecutable(t),
		Args:    []string{"-test.run=^TestLSPWindowsTreeHelper$"},
		Env:     append(os.Environ(), treeHelperEnv+"=spawn-silent"),
		// Larger than any pipe buffer, so the initialize write blocks while the
		// helper stalls, exactly like the Unix cancellation test.
		InitializationOptions: map[string]any{"padding": strings.Repeat("x", 256*1024)},
		Stderr:                stderrW,
		Release:               func(*exec.Cmd) { _ = stderrW.Close() },
	}

	handshakeCtx, cancelHandshake := context.WithCancel(context.Background())
	defer cancelHandshake()
	processCtx, stopProcess := context.WithCancel(context.Background())
	defer stopProcess()

	done := make(chan error, 1)
	go func() {
		_, err := newTransport(handshakeCtx, processCtx, spec)
		done <- err
	}()

	lines := make(chan int, 2)
	go scanHelperPIDs(stderrR, lines)
	rootPID := waitHelperPID(t, lines)
	grandchildPID := waitHelperPID(t, lines)
	rootHandle := openSyncProcess(t, uint32(rootPID))
	t.Cleanup(func() { _ = windows.CloseHandle(rootHandle) })
	t.Cleanup(func() { terminateHandle(rootHandle) })
	grandchildHandle := openSyncProcess(t, uint32(grandchildPID))
	t.Cleanup(func() { _ = windows.CloseHandle(grandchildHandle) })
	t.Cleanup(func() { terminateHandle(grandchildHandle) })

	cancelHandshake()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("newTransport error = %v, want the cancelled handshake", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("newTransport did not return after cancellation")
	}

	waitExited(t, rootHandle)
	waitExited(t, grandchildHandle)
}

// TestAttachProcessTreeFailureUsesDirectKill pins the best-effort contract: an
// un-attachable process never fails the caller, and a missing tree still
// yields a direct kill.
func TestAttachProcessTreeFailureUsesDirectKill(t *testing.T) {
	exited := exec.CommandContext(context.Background(), "cmd.exe", "/c", "exit 0")
	if err := exited.Start(); err != nil {
		t.Fatalf("start exited helper: %v", err)
	}
	handle := openSyncProcess(t, uint32(exited.Process.Pid))
	defer func() { _ = windows.CloseHandle(handle) }()
	waitExited(t, handle)
	if tree := attachProcessTree(exited); tree != nil {
		t.Fatal("attaching an exited process unexpectedly succeeded")
	}
	if err := exited.Wait(); err != nil {
		t.Fatalf("wait for exited helper: %v", err)
	}

	live := exec.CommandContext(context.Background(), helperExecutable(t), "-test.run=^TestLSPWindowsTreeHelper$")
	live.Env = append(os.Environ(), treeHelperEnv+"=sleep")
	if err := live.Start(); err != nil {
		t.Fatalf("start live helper: %v", err)
	}
	t.Cleanup(func() { _ = live.Process.Kill() })
	if err := killProcess(live, nil); err != nil {
		t.Fatalf("direct kill without a tree: %v", err)
	}
	var exitErr *exec.ExitError
	if err := live.Wait(); !errors.As(err, &exitErr) {
		t.Fatalf("wait for the killed helper = %v, want an exit error", err)
	}
}

// failingTree is a processTree whose kill always fails.
type failingTree struct{}

func (failingTree) Kill() error  { return errors.New("tree kill failed") }
func (failingTree) Close() error { return nil }

// TestKillProcessFallsBackWhenTreeKillFails pins the direct-process fallback
// when the attached tree refuses the kill.
func TestKillProcessFallsBackWhenTreeKillFails(t *testing.T) {
	live := exec.CommandContext(context.Background(), helperExecutable(t), "-test.run=^TestLSPWindowsTreeHelper$")
	live.Env = append(os.Environ(), treeHelperEnv+"=sleep")
	if err := live.Start(); err != nil {
		t.Fatalf("start live helper: %v", err)
	}
	t.Cleanup(func() { _ = live.Process.Kill() })
	if err := killProcess(live, failingTree{}); err != nil {
		t.Fatalf("kill with a failing tree = %v, want the direct fallback", err)
	}
	var exitErr *exec.ExitError
	if err := live.Wait(); !errors.As(err, &exitErr) {
		t.Fatalf("wait for the killed helper = %v, want an exit error", err)
	}
}

func helperExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	return exe
}

func treeHelperCommand(t *testing.T, mode string) (*exec.Cmd, io.WriteCloser, io.ReadCloser) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), helperExecutable(t), "-test.run=^TestLSPWindowsTreeHelper$")
	cmd.Env = append(os.Environ(), treeHelperEnv+"="+mode)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = stdout.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	return cmd, stdin, stdout
}

func startTreeHelper(t *testing.T, mode string) (*exec.Cmd, io.WriteCloser, io.ReadCloser) {
	t.Helper()
	cmd, stdin, stdout := treeHelperCommand(t, mode)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	return cmd, stdin, stdout
}

func readHelperPID(t *testing.T, r io.Reader) int {
	t.Helper()
	result := make(chan int, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil {
			result <- 0
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			result <- 0
			return
		}
		result <- pid
	}()
	select {
	case pid := <-result:
		if pid == 0 {
			t.Fatal("helper did not report a grandchild pid")
		}
		return pid
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the helper pid")
		return 0
	}
}

func scanHelperPIDs(r io.Reader, pids chan<- int) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		pid, err := strconv.Atoi(strings.TrimSpace(scanner.Text()))
		if err == nil {
			pids <- pid
		}
	}
}

func waitHelperPID(t *testing.T, pids <-chan int) int {
	t.Helper()
	select {
	case pid := <-pids:
		return pid
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the helper pids")
		return 0
	}
}

func waitProcessExited(t *testing.T, proc *execProcess) {
	t.Helper()
	select {
	case <-proc.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("process was not reaped within 5 seconds")
	}
}

func openSyncProcess(t *testing.T, pid uint32) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	return handle
}

func waitExited(t *testing.T, handle windows.Handle) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result, err := windows.WaitForSingleObject(handle, 50)
		if err != nil {
			t.Fatalf("wait for process exit: %v", err)
		}
		if result == uint32(windows.WAIT_OBJECT_0) {
			return
		}
	}
	t.Fatal("process did not exit within 5 seconds")
}

func terminateHandle(handle windows.Handle) {
	if result, _ := windows.WaitForSingleObject(handle, 0); result == uint32(windows.WAIT_OBJECT_0) {
		return
	}
	_ = windows.TerminateProcess(handle, 1)
}
