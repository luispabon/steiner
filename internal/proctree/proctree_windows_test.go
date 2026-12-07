//go:build windows

package proctree

import (
	"bufio"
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

	for _, closeOnly := range []bool{false, true} {
		name := "kill"
		if closeOnly {
			name = "close"
		}
		t.Run(name, func(t *testing.T) {
			cmd, input, output := startTreeHelper(t)
			tree, err := Attach(cmd)
			if err != nil {
				t.Fatal(err)
			}
			defer tree.Close()
			if _, err := io.WriteString(input, "spawn\n"); err != nil {
				t.Fatal(err)
			}
			grandchildPID, err := strconv.Atoi(strings.TrimSpace(readLine(t, output)))
			if err != nil {
				t.Fatalf("parse grandchild pid: %v", err)
			}
			rootHandle := openSyncProcess(t, uint32(cmd.Process.Pid))
			defer windows.CloseHandle(rootHandle)
			grandchildHandle := openSyncProcess(t, uint32(grandchildPID))
			defer windows.CloseHandle(grandchildHandle)
			if closeOnly {
				if err := tree.Close(); err != nil {
					t.Fatal(err)
				}
			} else if err := tree.Kill(); err != nil {
				t.Fatal(err)
			}
			waitExited(t, rootHandle)
			waitExited(t, grandchildHandle)
			if closeOnly {
				if err := tree.Kill(); err != nil {
					t.Fatalf("Kill after Close: %v", err)
				}
			}
		})
	}
}

func TestAttachExitedProcess(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(cmd); err == nil {
		t.Fatal("Attach on exited process succeeded")
	}
}

func startTreeHelper(t *testing.T) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessTreeLifecycle$")
	cmd.Env = append(os.Environ(), "PROCTREE_HELPER=root")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outputPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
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
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessTreeLifecycle$")
	cmd.Env = append(os.Environ(), "PROCTREE_HELPER=grandchild")
	cmd.Stdin = strings.NewReader("")
	if err := cmd.Start(); err != nil {
		os.Exit(3)
	}
	fmt.Println(cmd.Process.Pid)
	_, _ = io.Copy(io.Discard, reader)
	_ = cmd.Wait()
}

func openSyncProcess(t *testing.T, pid uint32) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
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

func readLine(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read helper output: %v", err)
	}
	return line
}
