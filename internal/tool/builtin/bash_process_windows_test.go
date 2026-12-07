//go:build windows

package builtin

import (
	"context"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestBashSessionTimeoutKillsBackgroundChildren(t *testing.T) {
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("Git Bash unavailable: %v", err)
	}
	s := NewBashSession()
	s.BashPath = launch.Path
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	type result struct{ err error }
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		_, _, _, timedOut, err := s.execute(ctx, "sleep 300 & wait")
		if !timedOut && err == nil {
			err = context.DeadlineExceeded
		}
		done <- result{err: err}
	}()

	deadline := time.Now().Add(5 * time.Second)
	var childPIDs []uint32
	for time.Now().Before(deadline) {
		childPIDs, err = bashDescendantPIDs(uint32(s.cmd.Process.Pid))
		if len(childPIDs) != 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(childPIDs) == 0 {
		t.Fatal("did not observe background child process before timeout")
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("timed execution: %v", got.err)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("timed execution did not return")
	}
	waitBashPIDsExit(t, childPIDs)
}

func TestBashSessionCloseKillsBackgroundChildrenWindows(t *testing.T) {
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("Git Bash unavailable: %v", err)
	}
	s := NewBashSession()
	s.BashPath = launch.Path
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, _, err := execSession(context.Background(), s, "sleep 300 & echo $!"); err != nil {
		t.Fatal(err)
	}
	children, err := bashDescendantPIDs(uint32(s.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	if len(children) == 0 {
		t.Fatal("did not observe background child process")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	waitBashPIDsExit(t, children)
}

func bashDescendantPIDs(root uint32) ([]uint32, error) {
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
	parents := make(map[uint32]uint32)
	for {
		parents[entry.ProcessID] = entry.ParentProcessID
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if err == windows.ERROR_NO_MORE_FILES {
				break
			}
			return nil, err
		}
	}
	children := []uint32{}
	for pid, parent := range parents {
		for parent != 0 {
			if parent == root {
				children = append(children, pid)
				break
			}
			parent = parents[parent]
		}
	}
	return children, nil
}

func waitBashPIDsExit(t *testing.T, pids []uint32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		alive := false
		for _, pid := range pids {
			process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
			if err != nil {
				continue
			}
			status, waitErr := windows.WaitForSingleObject(process, 0)
			_ = windows.CloseHandle(process)
			if waitErr == nil && status == uint32(windows.WAIT_TIMEOUT) {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("background child process survived teardown")
}
