//go:build windows

package proctree

import (
	"bufio"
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

func TestProcessTreeLifecycle(t *testing.T) {
	if mode := os.Getenv("PROCTREE_HELPER"); mode == "root" || mode == "grandchild" {
		processTreeHelper()
		return
	}

	var nilTree *Tree
	if err := nilTree.Kill(); err != nil {
		t.Fatalf("nil Kill: %v", err)
	}
	if err := nilTree.Terminate(1); err != nil {
		t.Fatalf("nil Terminate: %v", err)
	}
	if err := nilTree.Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}

	for _, mode := range []string{"kill", "terminate", "close", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			cmd, input, output := startTreeHelper(t)
			tree, err := Attach(cmd)
			if err != nil {
				t.Fatalf("Attach: %v", err)
			}
			t.Cleanup(func() {
				if err := tree.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}
			})
			if _, err := io.WriteString(input, "spawn\n"); err != nil {
				t.Fatal(err)
			}
			line, err := readLineWithin(t, output, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			grandchildPID, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil {
				t.Fatalf("parse grandchild pid: %v", err)
			}
			rootHandle := openProcessHandle(t, uint32(cmd.Process.Pid))
			t.Cleanup(func() { _ = windows.CloseHandle(rootHandle) })
			grandchildHandle := openProcessHandle(t, uint32(grandchildPID))
			t.Cleanup(func() { _ = windows.CloseHandle(grandchildHandle) })
			switch mode {
			case "kill":
				if err := tree.Kill(); err != nil {
					t.Fatal(err)
				}
				if err := tree.Kill(); err != nil {
					t.Fatalf("repeated Kill: %v", err)
				}
			case "terminate":
				if err := tree.Terminate(terminateTestCode); err != nil {
					t.Fatal(err)
				}
				if err := tree.Terminate(terminateTestCode); err != nil {
					t.Fatalf("repeated Terminate: %v", err)
				}
			case "close":
				if err := tree.Close(); err != nil {
					t.Fatal(err)
				}
				if err := tree.Close(); err != nil {
					t.Fatalf("repeated Close: %v", err)
				}
				if err := tree.Kill(); err != nil {
					t.Fatalf("Kill after Close: %v", err)
				}
				if err := tree.Terminate(terminateTestCode); err != nil {
					t.Fatalf("Terminate after Close: %v", err)
				}
			case "concurrent":
				results := make(chan error, 3)
				go func() { results <- tree.Kill() }()
				go func() { results <- tree.Terminate(1) }()
				go func() { results <- tree.Close() }()
				for range 3 {
					if err := <-results; err != nil {
						t.Fatalf("concurrent Kill/Terminate/Close: %v", err)
					}
				}
				if err := tree.Close(); err != nil {
					t.Fatalf("repeated concurrent Close: %v", err)
				}
			}
			// Closing the job does not promise an exit code; tree termination does.
			switch mode {
			case "kill":
				waitExitCode(t, rootHandle, 1)
				waitExitCode(t, grandchildHandle, 1)
			case "terminate":
				waitExitCode(t, rootHandle, terminateTestCode)
				waitExitCode(t, grandchildHandle, terminateTestCode)
			default:
				waitExited(t, rootHandle)
				waitExited(t, grandchildHandle)
			}
		})
	}
}

func TestTerminateUnattachedTreeReportsError(t *testing.T) {
	var tree Tree
	if err := tree.Terminate(1); err == nil {
		t.Fatal("Terminate on an unattached tree succeeded")
	}
}

func TestAttachExitedProcess(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "cmd.exe", "/c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cmd.Wait(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Errorf("wait for exited process: %v", err)
			}
		}
	})
	processHandle := openProcessHandle(t, uint32(cmd.Process.Pid))
	defer func() { _ = windows.CloseHandle(processHandle) }()
	waitExited(t, processHandle)
	if _, err := Attach(cmd); err == nil {
		t.Fatal("Attach on exited process succeeded")
	}
}

func startTreeHelper(t *testing.T) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestProcessTreeLifecycle$")
	cmd.Env = append(os.Environ(), "PROCTREE_HELPER=root")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outputPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = outputPipe.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		_ = outputPipe.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		if err := cmd.Wait(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Errorf("wait for helper: %v", err)
			}
		}
	})
	return cmd, input, bufio.NewReader(outputPipe)
}

func processTreeHelper() {
	if os.Getenv("PROCTREE_HELPER") == "grandchild" {
		for {
			time.Sleep(time.Hour)
		}
	}
	reader := bufio.NewReader(os.Stdin)
	if _, err := reader.ReadString('\n'); err != nil {
		os.Exit(2)
	}
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestProcessTreeLifecycle$")
	cmd.Env = append(os.Environ(), "PROCTREE_HELPER=grandchild")
	cmd.Stdin = strings.NewReader("")
	if err := cmd.Start(); err != nil {
		os.Exit(3)
	}
	fmt.Println(cmd.Process.Pid)
	_, _ = io.Copy(io.Discard, reader)
	_ = cmd.Wait()
}

// terminateTestCode is an exit code outside the ordinary 0 to 255 range and
// outside the NTSTATUS crash range, so the assertion cannot pass by accident.
const terminateTestCode uint32 = 0x53544D43

func openProcessHandle(t *testing.T, pid uint32) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	return handle
}

func waitExitCode(t *testing.T, handle windows.Handle, want uint32) {
	t.Helper()
	waitExited(t, handle)
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		t.Fatalf("get exit code: %v", err)
	}
	if code != want {
		t.Fatalf("exit code = %#x, want %#x", code, want)
	}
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

func readLineWithin(t *testing.T, reader *bufio.Reader, timeout time.Duration) (string, error) {
	t.Helper()
	result := make(chan struct {
		line string
		err  error
	}, 1)
	go func() {
		line, err := reader.ReadString('\n')
		result <- struct {
			line string
			err  error
		}{line: line, err: err}
	}()
	select {
	case line := <-result:
		return line.line, line.err
	case <-time.After(timeout):
		return "", fmt.Errorf("timed out after %s waiting for helper handshake", timeout)
	}
}
