//go:build windows

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const (
	treeHelperRecordEnv = "STEINER_MCP_TREE_RECORD"

	treeHelperRoot          = "root"
	treeHelperServer        = "server"
	treeHelperStall         = "stall"
	treeHelperHandshakeFail = "handshake-fail"
	treeHelperHandshakeOnce = "handshake-once"
	treeHelperProtoMismatch = "proto-mismatch"
	treeHelperToolsFail     = "tools-fail"
	treeHelperFinalLine     = "final-line"
	treeHelperGrandchild    = "grandchild"
)

// TestMCPTreeHelperProcess is the re-exec target for the Windows process-tree
// tests: root waits on stdin before spawning a grandchild, server modes are a
// minimal MCP peer that spawns a grandchild after the transport attached the
// job, the final-line mode writes one line and exits, and grandchild sleeps
// until the job kills it.
func TestMCPTreeHelperProcess(t *testing.T) {
	switch mode := os.Getenv(treeHelperEnv); mode {
	case treeHelperRoot:
		treeRootHelper()
	case treeHelperServer, treeHelperStall, treeHelperHandshakeFail, treeHelperHandshakeOnce, treeHelperProtoMismatch, treeHelperToolsFail:
		treeServerHelper(mode)
	case treeHelperFinalLine:
		treeFinalLineHelper()
	case treeHelperGrandchild:
		for {
			time.Sleep(time.Hour)
		}
	default:
		t.Skip("helper process only")
	}
}

// treeFinalLineHelper writes one NDJSON line and exits without reading stdin, so
// the line is still readable after the process owner's sole Wait returns.
func treeFinalLineHelper() {
	treeRecordPID("root", os.Getpid())
	fmt.Println(`{"jsonrpc":"2.0","method":"notifications/final","params":{}}`)
	os.Exit(0)
}

func treeRootHelper() {
	treeRecordPID("root", os.Getpid())
	reader := bufio.NewReader(os.Stdin)
	if _, err := reader.ReadString('\n'); err != nil {
		os.Exit(2)
	}
	pid, err := treeSpawnGrandchild()
	if err != nil {
		os.Exit(3)
	}
	fmt.Println(pid)
	_, _ = io.Copy(io.Discard, reader)
	os.Exit(0)
}

// treeServerHelper speaks just enough JSON-RPC for ConnectSession. The
// grandchild spawn is gated on the first request, which the client writes only
// after windowsStdioTransport.Connect attached the process to its Job Object.
func treeServerHelper(mode string) {
	treeRecordPID("root", os.Getpid())
	stall := mode == treeHelperStall
	var spawnOnce sync.Once
	spawn := func() { spawnOnce.Do(func() { _, _ = treeSpawnGrandchild() }) }

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil || req.ID == nil {
			continue
		}
		spawn()
		if stall && req.Method == "initialize" {
			time.Sleep(time.Hour)
		}
		if mode == treeHelperHandshakeFail && req.Method == "initialize" {
			os.Exit(1)
		}
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "server/discover":
			resp["error"] = map[string]any{"code": -32601, "message": "Method not found"}
		case "initialize":
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if mode == treeHelperHandshakeOnce && !treeTakeOnceMarker() {
				os.Exit(1)
			}
			version := params.ProtocolVersion
			if mode == treeHelperProtoMismatch {
				version = "1999-01-01"
			}
			resp["result"] = map[string]any{
				"protocolVersion": version,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "tree-helper", "version": "0.0.1"},
			}
		case "tools/list":
			if mode == treeHelperToolsFail {
				resp["error"] = map[string]any{"code": -32603, "message": "tools unavailable"}
			} else {
				resp["result"] = map[string]any{"tools": []map[string]any{{
					"name":        "die",
					"description": "exits the server",
					"inputSchema": map[string]any{"type": "object"},
				}}}
			}
		case "tools/call":
			var params struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if params.Name == "die" {
				os.Exit(0)
			}
			resp["result"] = map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}}
		case "ping":
			resp["result"] = map[string]any{}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "Method not found"}
		}
		_ = enc.Encode(resp)
	}
	os.Exit(0)
}

// treeTakeOnceMarker claims a one-shot marker file beside the pid record: the
// first server process creates it, and later processes find it taken.
func treeTakeOnceMarker() bool {
	marker := os.Getenv(treeHelperRecordEnv) + ".once"
	if _, err := os.Stat(marker); err == nil {
		return false
	}
	return os.WriteFile(marker, []byte("1"), 0o600) == nil
}

// treeSpawnGrandchild starts a sleeping re-exec and records its pid.
func treeSpawnGrandchild() (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(context.Background(), exe, "-test.run=^TestMCPTreeHelperProcess$")
	cmd.Env = append(os.Environ(), treeHelperEnv+"="+treeHelperGrandchild)
	cmd.Stdin = strings.NewReader("")
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	treeRecordPID("grandchild", cmd.Process.Pid)
	// Intentionally not waited on: the job must kill the grandchild.
	return cmd.Process.Pid, nil
}

func treeRecordPID(kind string, pid int) {
	path := os.Getenv(treeHelperRecordEnv)
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(f, "%s=%d\n", kind, pid)
}

func TestWindowsBuildCommandInstallsTreeHolder(t *testing.T) {
	cmd, _, holder, err := buildCommandTracked(context.Background(), ServerSpec{Command: "cmd.exe", Args: []string{"/c", "exit 0"}}, nil, io.Discard)
	if err != nil {
		t.Fatalf("buildCommandTracked: %v", err)
	}
	if holder == nil {
		t.Fatal("applyProcessGroup returned no process tree holder")
	}
	if cmd.Cancel == nil {
		t.Error("Cancel not set")
	}
	if cmd.WaitDelay != 5*time.Second {
		t.Errorf("WaitDelay = %v, want 5s", cmd.WaitDelay)
	}
}

// TestWindowsProcessTreeAttachAndKill proves an attached job kills a grandchild
// that the server spawns after attachment, and that release is idempotent.
func TestWindowsProcessTreeAttachAndKill(t *testing.T) {
	spec := ServerSpec{
		Command: treeTestExecutable(t),
		Args:    []string{"-test.run=^TestMCPTreeHelperProcess$"},
		Env:     map[string]string{treeHelperEnv: treeHelperRoot},
	}
	cmd, _, holder, err := buildCommandTracked(context.Background(), spec, nil, io.Discard)
	if err != nil {
		t.Fatalf("buildCommandTracked: %v", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	holder.attach(cmd)
	if _, err := io.WriteString(stdin, "spawn\n"); err != nil {
		t.Fatal(err)
	}
	line := treeReadLine(t, stdout)
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", line, err)
	}
	handle := treeOpenHandle(t, pid)
	defer func() { _ = windows.CloseHandle(handle) }()

	holder.kill(cmd)
	err = cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("wait after tree kill: %v, want an exit error", err)
	}
	if got := exitErr.ExitCode(); got != int(forcedShutdownExitCode) {
		t.Errorf("exit code after tree kill = %d, want %d", got, forcedShutdownExitCode)
	}
	if !isExpectedShutdownErr(err) {
		t.Errorf("tree kill exit %v is not treated as an expected shutdown", err)
	}
	treeWaitExited(t, handle)
	holder.release()
	holder.release() // idempotent
	holder.kill(cmd) // no-op after release
	_ = stdin.Close()
}

// TestWindowsProcessTreeFallback covers the direct-process path when no job was
// attached and the best-effort attach failure on an exited process: with the
// holder's own handle the direct process exits with the sentinel code, release
// terminates it without a job, and release on an exited process is a no-op.
func TestWindowsProcessTreeFallback(t *testing.T) {
	t.Run("no tree attached", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), treeTestExecutable(t), "-test.run=^TestMCPTreeHelperProcess$")
		cmd.Env = append(os.Environ(), treeHelperEnv+"="+treeHelperGrandchild)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()
		holder := &windowsProcessTree{}
		holder.kill(cmd)
		treeWaitExited(t, handle)
		waitErr := cmd.Wait()
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatalf("wait after direct kill: %v, want an exit error", waitErr)
		}
		if got := exitErr.ExitCode(); got != 1 {
			t.Errorf("direct kill exit code = %d, want 1", got)
		}
		if isForcedTerminationErr(waitErr) {
			t.Errorf("direct kill exit %v matched the forced-termination sentinel", waitErr)
		}
		if isExpectedShutdownErr(waitErr) {
			t.Errorf("direct kill exit %v is treated as an expected shutdown", waitErr)
		}
		holder.release()
	})

	// A repeated hold must not open a second handle: the first would leak, and
	// attach is guarded only by tree, closed, and the command.
	t.Run("second hold keeps the open handle", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), treeTestExecutable(t), "-test.run=^TestMCPTreeHelperProcess$")
		cmd.Env = append(os.Environ(), treeHelperEnv+"="+treeHelperGrandchild)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()
		holder := &windowsProcessTree{}
		holder.holdProcess(cmd)
		first := holder.handle
		if first == 0 {
			t.Fatal("first hold kept no direct process handle")
		}
		holder.holdProcess(cmd)
		if holder.handle != first {
			t.Errorf("second hold replaced the open handle %d with %d", first, holder.handle)
		}
		holder.release()
		treeWaitExited(t, handle)
		if err := cmd.Wait(); err == nil {
			t.Error("wait after release = nil, want the termination exit status")
		}
	})

	t.Run("attach fails on exited process", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), "cmd.exe", "/c", "exit 0")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("wait: %v", err)
		}
		treeWaitExited(t, handle)
		holder := &windowsProcessTree{}
		holder.attach(cmd)
		if holder.tree != nil {
			t.Fatal("attach on an exited process returned a tree")
		}
		holder.kill(cmd) // direct kill of an exited process is ignored
		holder.release()
	})

	t.Run("failed attach kill uses the sentinel code", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), treeTestExecutable(t), "-test.run=^TestMCPTreeHelperProcess$")
		cmd.Env = append(os.Environ(), treeHelperEnv+"="+treeHelperGrandchild)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()
		// holdProcess alone is the state attach leaves when the job attach fails.
		holder := &windowsProcessTree{}
		holder.holdProcess(cmd)
		holder.kill(cmd)
		treeWaitExited(t, handle)
		waitErr := cmd.Wait()
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatalf("wait after direct handle kill: %v, want an exit error", waitErr)
		}
		if got := exitErr.ExitCode(); got != int(forcedShutdownExitCode) {
			t.Errorf("direct handle kill exit code = %d, want %d", got, forcedShutdownExitCode)
		}
		if !isExpectedShutdownErr(waitErr) {
			t.Errorf("direct handle kill exit %v is not treated as an expected shutdown", waitErr)
		}
		holder.release()
	})

	t.Run("release without a job ends the process", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), treeTestExecutable(t), "-test.run=^TestMCPTreeHelperProcess$")
		cmd.Env = append(os.Environ(), treeHelperEnv+"="+treeHelperGrandchild)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()
		holder := &windowsProcessTree{}
		holder.holdProcess(cmd)
		holder.release()
		holder.release() // idempotent
		treeWaitExited(t, handle)
		waitErr := cmd.Wait()
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatalf("wait after release: %v, want an exit error", waitErr)
		}
		if got := exitErr.ExitCode(); got != int(forcedShutdownExitCode) {
			t.Errorf("release exit code = %d, want %d", got, forcedShutdownExitCode)
		}
	})

	t.Run("release on an exited process is a no-op", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), "cmd.exe", "/c", "exit 0")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		holder := &windowsProcessTree{}
		holder.holdProcess(cmd)
		if err := cmd.Wait(); err != nil {
			t.Fatalf("wait: %v", err)
		}
		holder.release() // TerminateProcess on the exited process is ignored
		holder.release()
	})
}

// TestWindowsIsExpectedShutdownErr pins the classifier against real process exit
// statuses, custom As adapters, and joined errors: a reachable exit status other
// than the sentinel vetoes the error whatever a wrapper claims, only a tree whose
// branches are all the holder's Job Object sentinel is a forced termination, and
// only a tree whose branches are all expected outcomes is suppressed.
func TestWindowsIsExpectedShutdownErr(t *testing.T) {
	const crashStatus uint32 = 0xC0000005 // STATUS_ACCESS_VIOLATION
	sentinel := func() *exec.ExitError { return exitCodeErr(t, forcedShutdownExitCode) }
	for _, tc := range []struct {
		name     string
		err      error
		forced   bool
		expected bool
	}{
		{name: "job termination sentinel", err: sentinel(), forced: true, expected: true},
		{name: "wrapped sentinel", err: fmt.Errorf("close session: %w", sentinel()), forced: true, expected: true},
		{name: "exit status 1", err: exitCodeErr(t, 1), forced: false, expected: false},
		{name: "no such process text", err: errors.New("no such process"), forced: false, expected: false},
		{name: "no such process text joined with EOF", err: errors.Join(errors.New("no such process"), io.EOF), forced: false, expected: false},
		{name: "crash status", err: exitCodeErr(t, crashStatus), forced: false, expected: false},
		{name: "sentinel text only", err: fmt.Errorf("exit status %d", forcedShutdownExitCode), forced: false, expected: false},
		{name: "As adapter over the sentinel", err: exitAsAdapter{exit: sentinel()}, forced: true, expected: true},
		{name: "wrapped As adapter over the sentinel", err: fmt.Errorf("close: %w", exitAsAdapter{exit: sentinel()}), forced: true, expected: true},
		{name: "As adapter over exit status 1", err: exitAsAdapter{exit: exitCodeErr(t, 1)}, forced: false, expected: false},
		{name: "As adapter over a mixed join", err: exitAsAdapter{exit: sentinel(), cause: errors.Join(exitCodeErr(t, 1), errors.New("x"))}, forced: false, expected: false},
		// A reachable exit status is vetoed before any wrapper or adapter can
		// claim it, so a sentinel-adapting wrapper cannot hide a real status.
		{name: "As adapter sentinel over exit status 1", err: exitAsAdapter{exit: sentinel(), cause: exitCodeErr(t, 1)}, forced: false, expected: false},
		{name: "As adapter exit status 1 over the sentinel", err: exitAsAdapter{exit: exitCodeErr(t, 1), cause: sentinel()}, forced: false, expected: false},
		{name: "As adapter sentinel over a wrapped crash status", err: exitAsAdapter{exit: sentinel(), cause: fmt.Errorf("w: %w", exitCodeErr(t, crashStatus))}, forced: false, expected: false},
		{name: "custom Is over the sentinel", err: isEOFWrapper{cause: sentinel()}, forced: true, expected: true},
		{name: "killed text over exit status 1", err: fmt.Errorf("signal: killed: %w", exitCodeErr(t, 1)), forced: false, expected: false},
		{name: "typed-nil exit error", err: (*exec.ExitError)(nil), forced: false, expected: false},
		{name: "sentinel joined with a failure", err: errors.Join(sentinel(), errors.New("write failed")), forced: false, expected: false},
		{name: "wrapped joined sentinel with a failure", err: fmt.Errorf("close session: %w", errors.Join(sentinel(), errors.New("write failed"))), forced: false, expected: false},
		{name: "all sentinel join", err: errors.Join(sentinel(), sentinel()), forced: true, expected: true},
		{name: "wrapped all sentinel join", err: fmt.Errorf("close session: %w", errors.Join(sentinel(), sentinel())), forced: true, expected: true},
		{name: "nested sentinel join with a failure", err: errors.Join(sentinel(), fmt.Errorf("w: %w", errors.Join(sentinel(), exitCodeErr(t, 1)))), forced: false, expected: false},
		{name: "nested all sentinel join", err: errors.Join(sentinel(), fmt.Errorf("w: %w", errors.Join(sentinel(), sentinel()))), forced: true, expected: true},
		{name: "exit status 1 joined with EOF", err: errors.Join(exitCodeErr(t, 1), io.EOF), forced: false, expected: false},
		{name: "exit status 1 joined with canceled", err: errors.Join(exitCodeErr(t, 1), context.Canceled), forced: false, expected: false},
		{name: "wrapped exit status 1 joined with EOF", err: fmt.Errorf("close: %w", errors.Join(exitCodeErr(t, 1), io.EOF)), forced: false, expected: false},
		{name: "all expected join", err: errors.Join(io.EOF, context.Canceled), forced: false, expected: true},
		{name: "wrapped all expected join", err: fmt.Errorf("close: %w", errors.Join(io.EOF, sentinel())), forced: false, expected: true},
		{name: "multi-unwrap sentinel with EOF", err: fmt.Errorf("%w; %w", sentinel(), io.EOF), forced: false, expected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isForcedTerminationErr(tc.err); got != tc.forced {
				t.Errorf("isForcedTerminationErr(%v) = %v, want %v", tc.err, got, tc.forced)
			}
			if got := isExpectedShutdownErr(tc.err); got != tc.expected {
				t.Errorf("isExpectedShutdownErr(%v) = %v, want %v", tc.err, got, tc.expected)
			}
		})
	}
}

// TestWindowsMCPProcessTree covers the initial connect, a reconnect respawn,
// and a failed connect: each server and its later grandchild must be gone.
func TestWindowsMCPProcessTree(t *testing.T) {
	t.Run("connect and close", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		sess, err := connectTreeSession(context.Background(), record, treeHelperServer)
		if err != nil {
			t.Fatalf("ConnectSession: %v", err)
		}
		watched := map[int]windows.Handle{}
		defer treeCloseHandles(watched)
		treeWaitPIDs(t, record, 2, watched, false)
		if err := sess.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		treeWaitWatchedExited(t, watched)
	})

	t.Run("reconnect", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		sess, err := connectTreeSession(context.Background(), record, treeHelperServer)
		if err != nil {
			t.Fatalf("ConnectSession: %v", err)
		}
		watched := map[int]windows.Handle{}
		defer treeCloseHandles(watched)
		treeWaitPIDs(t, record, 2, watched, false) // initial root and grandchild
		if _, err := sess.Call(context.Background(), "die", nil); err == nil {
			t.Fatal("die call returned nil error")
		}
		treeWaitPIDs(t, record, 4, watched, false) // reconnected root and grandchild
		if err := sess.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		treeWaitWatchedExited(t, watched)
	})

	t.Run("connect timeout", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := connectTreeSession(ctx, record, treeHelperStall)
			done <- err
		}()
		watched := map[int]windows.Handle{}
		defer treeCloseHandles(watched)
		treeWaitPIDs(t, record, 2, watched, true) // root and grandchild may already be killed
		if err := <-done; err == nil {
			t.Fatal("ConnectSession succeeded, want a handshake timeout")
		}
		treeWaitWatchedExited(t, watched)
	})
}

// TestWindowsMCPProcessTreeFailures covers the failed-connect paths that do not
// wait out a timeout: the tree must be released after the SDK closes the
// connection on a handshake or tool-list failure, and a start failure must not
// panic or leave a process behind.
func TestWindowsMCPProcessTreeFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
	}{
		{"handshake failure", treeHelperHandshakeFail},
		{"list tools failure", treeHelperToolsFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "pids.txt")
			watched := map[int]windows.Handle{}
			defer treeCloseHandles(watched)
			done := make(chan error, 1)
			go func() {
				_, err := connectTreeSession(context.Background(), record, tc.mode)
				done <- err
			}()
			// Cleanup can win the race with this watcher, so a pid that is
			// already gone is accepted; a pid that escaped the job stays open.
			treeWaitPIDs(t, record, 2, watched, true)
			if err := <-done; err == nil {
				t.Fatal("ConnectSession succeeded, want an error")
			} else if tc.mode == treeHelperToolsFail && !strings.Contains(err.Error(), "list tools") {
				t.Errorf("error %q does not name the failed tool list", err)
			}
			treeWaitWatchedExited(t, watched)
		})
	}

	t.Run("failed start", func(t *testing.T) {
		_, err := ConnectSession(context.Background(), ServerSpec{
			Name:    "missing",
			Command: filepath.Join(t.TempDir(), "missing-mcp-server.exe"),
		}, nil, SessionOptions{Stderr: io.Discard, Timeout: 5 * time.Second})
		if err == nil {
			t.Fatal("ConnectSession with a missing command succeeded")
		}
	})
}

func connectTreeSession(ctx context.Context, record, mode string) (*Session, error) {
	exe := os.Args[0]
	if abs, err := os.Executable(); err == nil {
		exe = abs
	}
	return ConnectSession(ctx, ServerSpec{
		Name:    "tree",
		Command: exe,
		Args:    []string{"-test.run=^TestMCPTreeHelperProcess$"},
		Env: map[string]string{
			treeHelperEnv:       mode,
			treeHelperRecordEnv: record,
		},
	}, nil, SessionOptions{Stderr: io.Discard, Timeout: 10 * time.Second})
}

// treeWaitPIDs opens a wait handle for every pid recorded so far, until want
// pids are known. Unless allowExited, a pid that cannot be opened fails the
// test; otherwise it is recorded with a zero handle.
func treeWaitPIDs(t *testing.T, path string, want int, watched map[int]windows.Handle, allowExited bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				_, pidStr, ok := strings.Cut(strings.TrimSpace(line), "=")
				if !ok {
					continue
				}
				pid, err := strconv.Atoi(pidStr)
				if err != nil {
					continue
				}
				if _, seen := watched[pid]; seen {
					continue
				}
				handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
				if err != nil {
					if !allowExited {
						t.Fatalf("open process %d: %v", pid, err)
					}
					handle = 0 // already exited
				}
				watched[pid] = handle
			}
		}
		if len(watched) >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("recorded %d pids, want at least %d", len(watched), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func treeWaitWatchedExited(t *testing.T, watched map[int]windows.Handle) {
	t.Helper()
	for pid, handle := range watched {
		if handle == 0 {
			continue
		}
		treeWaitExited(t, handle)
		t.Logf("process %d exited", pid)
	}
}

func treeCloseHandles(watched map[int]windows.Handle) {
	for _, handle := range watched {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
	}
}

// processAlive reports whether a process with the given pid still exists. The
// handle-based probe keeps the Windows reaping assertions honest.
func processAlive(pid int) bool {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	result, err := windows.WaitForSingleObject(handle, 0)
	return err == nil && result == uint32(windows.WAIT_TIMEOUT)
}

func treeTestExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	return exe
}

func treeOpenHandle(t *testing.T, pid int) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	return handle
}

func treeWaitExited(t *testing.T, handle windows.Handle) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		result, err := windows.WaitForSingleObject(handle, 50)
		if err != nil {
			t.Fatalf("wait for process exit: %v", err)
		}
		if result == uint32(windows.WAIT_OBJECT_0) {
			return
		}
	}
	t.Fatal("process did not exit within 10 seconds")
}

func treeReadLine(t *testing.T, r io.Reader) string {
	t.Helper()
	result := make(chan struct {
		line string
		err  error
	}, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		result <- struct {
			line string
			err  error
		}{line, err}
	}()
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatalf("read helper line: %v", got.err)
		}
		return got.line
	case <-time.After(10 * time.Second):
		t.Fatal("timed out reading helper line")
		return ""
	}
}
