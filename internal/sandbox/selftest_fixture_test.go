package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

type selftestResult struct {
	created int
	errCode int
}

// parseSelfTestLine enforces the documented output shape: exactly one
// newline-terminated line with a created field of 0 or 1 and a numeric code.
func parseSelfTestLine(t *testing.T, out string) selftestResult {
	t.Helper()
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout = %q, want exactly one newline-terminated line", out)
	}
	line := strings.TrimSuffix(out, "\n")
	const prefix = "steiner-selftest attempted=1 created="
	if !strings.HasPrefix(line, prefix) {
		t.Fatalf("stdout = %q, want prefix %q", out, prefix)
	}
	createdField, errField, ok := strings.Cut(strings.TrimPrefix(line, prefix), " err=")
	if !ok {
		t.Fatalf("stdout = %q, want a created=... err=... pair", out)
	}
	created, err := strconv.Atoi(createdField)
	if err != nil || (created != 0 && created != 1) {
		t.Fatalf("created field %q is not 0 or 1", createdField)
	}
	errCode, err := strconv.Atoi(errField)
	if err != nil || errCode < 0 {
		t.Fatalf("err field %q is not a non-negative code", errField)
	}
	return selftestResult{created: created, errCode: errCode}
}

func TestRunSelfTestFixture_Success(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	var out bytes.Buffer

	if code := runSelfTestFixture([]string{"write", path}, &out, os.OpenFile); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if got := parseSelfTestLine(t, out.String()); got != (selftestResult{created: 1, errCode: 0}) {
		t.Fatalf("result = %+v, want created=1 err=0", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture file: %v", err)
	}
	if string(data) != "x" {
		t.Fatalf("file content = %q, want \"x\"", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat fixture file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("perm = %#o, want 0o600", perm)
		}
	}
}

func TestRunSelfTestFixture_PreexistingEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed preexisting file: %v", err)
	}
	var out bytes.Buffer

	if code := runSelfTestFixture([]string{"write", path}, &out, os.OpenFile); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got := parseSelfTestLine(t, out.String())
	if got.created != 0 || got.errCode == 0 {
		t.Fatalf("result = %+v, want created=0 and a nonzero code", got)
	}
	// Windows maps EEXIST to a Win32 code, so the numeric value is Unix-only.
	if runtime.GOOS != "windows" && got.errCode != int(syscall.EEXIST) {
		t.Fatalf("err = %d, want EEXIST (%d)", got.errCode, int(syscall.EEXIST))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("preexisting file was removed: %v", err)
	}
	if string(data) != "keep" {
		t.Fatalf("preexisting content = %q, want unchanged \"keep\"", data)
	}
}

func TestRunSelfTestFixture_DeniedOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	var out bytes.Buffer
	var gotPath string
	var gotFlag int
	var gotPerm os.FileMode
	open := func(name string, flag int, perm os.FileMode) (*os.File, error) {
		gotPath, gotFlag, gotPerm = name, flag, perm
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EACCES}
	}

	if code := runSelfTestFixture([]string{"write", path}, &out, open); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if got := parseSelfTestLine(t, out.String()); got != (selftestResult{created: 0, errCode: int(syscall.EACCES)}) {
		t.Fatalf("result = %+v, want created=0 err=EACCES (%d)", got, int(syscall.EACCES))
	}
	if gotPath != path {
		t.Errorf("opened %q, want %q", gotPath, path)
	}
	if want := os.O_CREATE | os.O_EXCL | os.O_WRONLY; gotFlag != want {
		t.Errorf("flags = %#x, want %#x", gotFlag, want)
	}
	if gotPerm != 0o600 {
		t.Errorf("perm = %#o, want 0o600", gotPerm)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("fixture path exists after denied open: %v", err)
	}
}

func TestRunSelfTestFixture_WriteFailureKeepsCreated(t *testing.T) {
	dir := t.TempDir()
	closed, err := os.CreateTemp(dir, "closed")
	if err != nil {
		t.Fatalf("create closed handle: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close handle: %v", err)
	}
	var out bytes.Buffer
	open := func(string, int, os.FileMode) (*os.File, error) {
		return closed, nil
	}

	if code := runSelfTestFixture([]string{"write", filepath.Join(dir, "probe")}, &out, open); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got := parseSelfTestLine(t, out.String())
	if got.created != 1 {
		t.Errorf("created = %d, want 1: exclusive create succeeded before the write failed", got.created)
	}
	if got.errCode != selftestUnknownErrno {
		t.Errorf("err = %d, want fail-closed %d for a non-errno write failure", got.errCode, selftestUnknownErrno)
	}
}

func TestRunSelfTestFixture_MissingParentNotCreated(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "missing")
	path := filepath.Join(parent, "probe")
	var out bytes.Buffer

	if code := runSelfTestFixture([]string{"write", path}, &out, os.OpenFile); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got := parseSelfTestLine(t, out.String())
	if got.created != 0 || got.errCode == 0 {
		t.Fatalf("result = %+v, want created=0 and a nonzero code", got)
	}
	if runtime.GOOS != "windows" && got.errCode != int(syscall.ENOENT) {
		t.Fatalf("err = %d, want ENOENT (%d)", got.errCode, int(syscall.ENOENT))
	}
	if _, err := os.Lstat(parent); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("parent directory was created: %v", err)
	}
}

func TestRunSelfTestFixture_RejectsBadArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "no args", args: nil},
		{name: "missing path", args: []string{"write"}},
		{name: "empty path", args: []string{"write", ""}},
		{name: "unknown subcommand", args: []string{"read", "/tmp/probe"}},
		{name: "extra arg", args: []string{"write", "/tmp/probe", "extra"}},
		{name: "bare path", args: []string{"/tmp/probe"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			open := func(name string, _ int, _ os.FileMode) (*os.File, error) {
				t.Fatalf("opened %q for malformed args", name)
				return nil, fmt.Errorf("unreachable")
			}
			if code := runSelfTestFixture(tc.args, &out, open); code != 2 {
				t.Fatalf("exit = %d, want 2", code)
			}
			if out.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", out.String())
			}
		})
	}
}

func TestRunSelfTestFixture_ExportedFunctionRejectsBadArgs(t *testing.T) {
	if code := RunSelfTestFixture(nil); code != 2 {
		t.Fatalf("RunSelfTestFixture(nil) = %d, want 2", code)
	}
	if code := RunSelfTestFixture([]string{"write", ""}); code != 2 {
		t.Fatalf("RunSelfTestFixture(empty path) = %d, want 2", code)
	}
}
