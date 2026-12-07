//go:build windows

package builtin

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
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
	s := newWindowsBashSession(t)
	rootPID := uint32(s.cmd.Process.Pid)
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 &"); err != nil {
		t.Fatalf("start background sleep: %v", err)
	}
	children := waitForBashChildren(t, rootPID)
	defer closeBashChildren(children)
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

func TestBashSessionCloseKillsBackgroundChildrenWindows(t *testing.T) {
	s := newWindowsBashSession(t)
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatal(err)
	}
	children := waitForBashChildren(t, uint32(s.cmd.Process.Pid))
	defer closeBashChildren(children)
	assertBashChildrenRunning(t, children)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	waitBashChildrenExit(t, children)
}

func TestBashSessionRestartKillsOldTreeAndAttachesReplacement(t *testing.T) {
	s := newWindowsBashSession(t)
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatal(err)
	}
	oldChildren := waitForBashChildren(t, uint32(s.cmd.Process.Pid))
	defer closeBashChildren(oldChildren)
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
	defer closeBashChildren(newChildren)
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
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
		if err != nil {
			closeBashChildren(children)
			return nil, err
		}
		children = append(children, bashChildProcess{pid: pid, handle: handle})
	}
	return children, nil
}

func isBashDescendant(parents map[uint32]bashProcessInfo, pid, root uint32) bool {
	for pid != 0 {
		if pid == root {
			return true
		}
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

func closeBashChildren(children []bashChildProcess) {
	for _, child := range children {
		_ = windows.CloseHandle(child.handle)
	}
}
