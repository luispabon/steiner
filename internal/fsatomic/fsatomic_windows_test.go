//go:build windows

package fsatomic

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestRenameWithRetrySucceedsAfterTargetReleased(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	handle := holdExclusive(t, dst)
	closed := false
	closeHandle := func() {
		if closed {
			return
		}
		closed = true
		if err := windows.CloseHandle(handle); err != nil {
			t.Errorf("CloseHandle: %v", err)
		}
	}
	t.Cleanup(closeHandle)

	// Release the target only after the retry loop reports a blocked attempt,
	// so the test cannot pass without exercising the retry.
	var blocked []error
	err := renameWithRetry(src, dst, func(err error) {
		blocked = append(blocked, err)
		closeHandle()
	})
	if err != nil {
		t.Fatalf("renameWithRetry with target released after one block: %v", err)
	}
	if len(blocked) == 0 {
		t.Fatal("rename never reported a blocked attempt, want a sharing violation")
	}
	if !isTransientRenameError(blocked[0]) {
		t.Errorf("blocked error = %v, want a transient errno", blocked[0])
	}

	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("content = %q, want %q", data, "new")
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("source survived the rename: err = %v", err)
	}
}

func TestWriteFileBoundedFailureWhileTargetHeld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	handle := holdExclusive(t, path)
	closed := false
	closeHandle := func() {
		if closed {
			return
		}
		closed = true
		if err := windows.CloseHandle(handle); err != nil {
			t.Errorf("CloseHandle: %v", err)
		}
	}
	defer closeHandle()

	start := time.Now()
	err := WriteFile(path, []byte("new"), 0o600)
	elapsed := time.Since(start)
	// The holder's share mode denies other opens, so release it before reading
	// the target back.
	closeHandle()

	if err == nil {
		t.Fatal("WriteFile with target held: err = nil, want failure")
	}
	if !strings.HasPrefix(err.Error(), "rename temp file") {
		t.Errorf("err = %q, want prefix %q", err, "rename temp file")
	}
	if elapsed < time.Second {
		t.Errorf("elapsed = %v, want at least one retry", elapsed)
	}
	if elapsed > renameRetryBudget+5*time.Second {
		t.Errorf("elapsed = %v, want bounded near %v", elapsed, renameRetryBudget)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old" {
		t.Errorf("content = %q, want unchanged %q", data, "old")
	}
	if got := dirEntryNames(t, dir); !slices.Equal(got, []string{"out.json"}) {
		t.Errorf("dir entries = %v, want [out.json]", got)
	}
}

func TestIsTransientRenameError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "access denied", err: renameError(windows.ERROR_ACCESS_DENIED), want: true},
		{name: "file not found", err: renameError(windows.ERROR_FILE_NOT_FOUND), want: true},
		{name: "sharing violation", err: renameError(windows.ERROR_SHARING_VIOLATION), want: true},
		{name: "already exists", err: renameError(windows.ERROR_ALREADY_EXISTS), want: false},
		{name: "lock violation", err: renameError(windows.ERROR_LOCK_VIOLATION), want: false},
		{name: "non-errno", err: os.ErrPermission, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isTransientRenameError(tt.err); got != tt.want {
				t.Errorf("isTransientRenameError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestRenameReplaceSurfacesNonTransientError checks that a permanent rename
// failure is returned without spending the retry budget.
func TestRenameReplaceSurfacesNonTransientError(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := renameReplace(src, filepath.Join(dir, "missing", "dst"))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("renameReplace into missing dir: err = nil, want failure")
	}
	if elapsed > renameRetryBudget/2 {
		t.Errorf("elapsed = %v, want a non-transient error returned at once", elapsed)
	}
	if _, statErr := os.Stat(src); statErr != nil {
		t.Errorf("src removed: %v", statErr)
	}
}

// holdExclusive opens path without sharing, so a rename over it fails with a
// sharing violation until the returned handle is closed.
func holdExclusive(t *testing.T, path string) windows.Handle {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("CreateFile(%s): %v", path, err)
	}
	return handle
}

// renameError wraps errno the way os.Rename reports it on Windows.
func renameError(errno windows.Errno) error {
	return &os.LinkError{
		Op:  "rename",
		Old: "old",
		New: "new",
		Err: &os.SyscallError{Syscall: "rename", Err: errno},
	}
}
