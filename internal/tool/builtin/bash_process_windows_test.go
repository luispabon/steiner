//go:build windows

package builtin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/luispabon/steiner/internal/proctree"
	"golang.org/x/sys/windows"
)

const bashJobTestEnv = "STEINER_BASH_JOB_TEST"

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
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start supervised test child: %v", err)
	}
	tree, err := proctree.Attach(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("attach supervised test to kill-on-close job: %v", err)
	}
	defer func() {
		if err := tree.Close(); err != nil {
			t.Errorf("close supervised test job: %v", err)
		}
	}()
	if _, err := stdin.Write([]byte{1}); err != nil {
		_ = tree.Kill()
		_ = cmd.Wait()
		t.Fatalf("release child startup gate: %v", err)
	}
	_ = stdin.Close()

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("supervised test %s failed: %v\n%s", name, err, output.String())
		}
	case <-time.After(75 * time.Second):
		killErr := tree.Kill()
		select {
		case waitErr := <-waited:
			if waitErr == nil {
				t.Fatalf("supervised test %s exceeded deadline but exited successfully", name)
			}
			t.Fatalf("supervised test %s exceeded deadline; job kill error=%v wait error=%v\n%s", name, killErr, waitErr, output.String())
		case <-time.After(5 * time.Second):
			t.Fatalf("supervised test %s exceeded deadline; job kill error=%v and subprocess did not exit\n%s", name, killErr, output.String())
		}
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
	t.Fatal("sleep.exe child was not discovered before deadline")
	return nil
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
		t.Fatal("no sleep.exe child handles retained")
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
	t.Fatal("background sleep.exe child survived teardown")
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
