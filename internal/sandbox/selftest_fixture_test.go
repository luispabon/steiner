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

// runFixture runs the fixture with empty stdin and a separate stderr capture.
func runFixture(args []string, out, errOut *bytes.Buffer, open selftestOpener) int {
	return runSelfTestFixture(args, out, errOut, strings.NewReader(""), open)
}

func TestRunSelfTestFixture_Success(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	var out, errOut bytes.Buffer

	if code := runFixture([]string{"write", path}, &out, &errOut, os.OpenFile); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if got := parseSelfTestLine(t, out.String()); got != (selftestResult{created: 1, errCode: 0}) {
		t.Fatalf("result = %+v, want created=1 err=0", got)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty for the plain invocation", errOut.String())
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
	var out, errOut bytes.Buffer

	if code := runFixture([]string{"write", path}, &out, &errOut, os.OpenFile); code != 0 {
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
	var out, errOut bytes.Buffer
	var gotPath string
	var gotFlag int
	var gotPerm os.FileMode
	open := func(name string, flag int, perm os.FileMode) (*os.File, error) {
		gotPath, gotFlag, gotPerm = name, flag, perm
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EACCES}
	}

	if code := runFixture([]string{"write", path}, &out, &errOut, open); code != 0 {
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
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q, want no handshake attempt for a denied plain create", errOut.String())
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
	var out, errOut bytes.Buffer
	open := func(string, int, os.FileMode) (*os.File, error) {
		return closed, nil
	}

	if code := runFixture([]string{"write", filepath.Join(dir, "probe")}, &out, &errOut, open); code != 0 {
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
	var out, errOut bytes.Buffer

	if code := runFixture([]string{"write", path}, &out, &errOut, os.OpenFile); code != 0 {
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

func TestSelftestFixtureArgs(t *testing.T) {
	token := enforcementTestToken
	tests := []struct {
		name         string
		args         []string
		wantPath     string
		wantToken    string
		wantAttested bool
		wantOK       bool
	}{
		{name: "plain", args: []string{"write", "p"}, wantPath: "p", wantOK: true},
		{name: "attested", args: []string{"write", "p", selftestAttestArg + token}, wantPath: "p", wantToken: token, wantAttested: true, wantOK: selftestFixturesAttest()},
		{name: "no args", args: nil},
		{name: "missing path", args: []string{"write"}},
		{name: "empty path", args: []string{"write", ""}},
		{name: "unknown subcommand", args: []string{"read", "p"}},
		{name: "extra arg", args: []string{"write", "p", "extra"}},
		{name: "bare path", args: []string{"p"}},
		{name: "short token", args: []string{"write", "p", selftestAttestArg + "abc"}},
		{name: "non-hex token", args: []string{"write", "p", selftestAttestArg + strings.Repeat("z", selftestTokenLength)}},
		{name: "missing attestation prefix", args: []string{"write", "p", token}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path, gotToken, attested, ok := selftestFixtureArgs(tc.args)
			if ok != tc.wantOK {
				t.Fatalf("selftestFixtureArgs(%q) ok = %v, want %v", tc.args, ok, tc.wantOK)
			}
			if !ok {
				if path != "" || gotToken != "" || attested {
					t.Fatalf("rejected args returned %q, %q, %v", path, gotToken, attested)
				}
				return
			}
			if path != tc.wantPath || gotToken != tc.wantToken || attested != tc.wantAttested {
				t.Fatalf("selftestFixtureArgs(%q) = %q, %q, %v; want %q, %q, %v", tc.args, path, gotToken, attested, tc.wantPath, tc.wantToken, tc.wantAttested)
			}
		})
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
		{name: "malformed token", args: []string{"write", "/tmp/probe", selftestAttestArg + "nope"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			open := func(name string, _ int, _ os.FileMode) (*os.File, error) {
				t.Fatalf("opened %q for malformed args", name)
				return nil, fmt.Errorf("unreachable")
			}
			if code := runFixture(tc.args, &out, &errOut, open); code != selftestFixtureBadArgs {
				t.Fatalf("exit = %d, want %d", code, selftestFixtureBadArgs)
			}
			if out.Len() != 0 || errOut.Len() != 0 {
				t.Fatalf("output = %q/%q, want nothing", out.String(), errOut.String())
			}
		})
	}
}

func TestRunSelfTestFixture_ExportedFunctionRejectsBadArgs(t *testing.T) {
	if code := RunSelfTestFixture(nil); code != selftestFixtureBadArgs {
		t.Fatalf("RunSelfTestFixture(nil) = %d, want %d", code, selftestFixtureBadArgs)
	}
	if code := RunSelfTestFixture([]string{"write", ""}); code != selftestFixtureBadArgs {
		t.Fatalf("RunSelfTestFixture(empty path) = %d, want %d", code, selftestFixtureBadArgs)
	}
}
