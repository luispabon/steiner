//go:build windows

package fsatomic

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

	held := holdExclusive(t, dst)
	t.Cleanup(func() { held.checkRelease(t) })

	// Release the target only after the retry loop reports a blocked attempt,
	// so the test cannot pass without exercising the retry.
	var blocked []error
	err := renameWithRetry(src, dst, func(err error) {
		blocked = append(blocked, err)
		if cerr := held.release(); cerr != nil {
			t.Errorf("CloseHandle: %v", cerr)
		}
	})
	if err != nil {
		t.Fatalf("renameWithRetry with target released after one block: %v", err)
	}
	if len(blocked) == 0 {
		t.Fatal("rename never reported a blocked attempt, want a sharing violation")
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

// TestWriteFileSucceedsAfterTransientHolderRelease covers the end-to-end route
// from WriteFile through renameReplace: a target held only briefly must not
// fail the write. The retry itself is proven deterministically by
// TestRenameWithRetrySucceedsAfterTargetReleased.
func TestWriteFileSucceedsAfterTransientHolderRelease(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	held := holdExclusive(t, path)
	t.Cleanup(func() { held.checkRelease(t) })

	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(50 * time.Millisecond)
		// The close error is checked by the test after it joins this goroutine;
		// logging from here could run after the test has finished.
		_ = held.release()
	}()

	err := WriteFile(path, []byte("new"), 0o644)
	<-released
	if err != nil {
		t.Fatalf("WriteFile while target was briefly held: %v", err)
	}
	held.checkRelease(t)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("content = %q, want %q", data, "new")
	}
	if got := dirEntryNames(t, dir); !slices.Equal(got, []string{"out.json"}) {
		t.Errorf("dir entries = %v, want [out.json]", got)
	}
}

func TestWriteFileBoundedFailureWhileTargetHeld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	held := holdExclusive(t, path)
	t.Cleanup(func() { held.checkRelease(t) })

	start := time.Now()
	err := WriteFile(path, []byte("new"), 0o600)
	elapsed := time.Since(start)
	// The holder's share mode denies other opens, so release it before reading
	// the target back.
	held.checkRelease(t)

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

// TestRenameOverDirectoryFailsFast checks that a rename onto an existing
// directory, which Windows reports as the transient ERROR_ACCESS_DENIED, is
// returned at once instead of spending the retry budget.
func TestRenameOverDirectoryFailsFast(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err := renameReplace(src, dst)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("renameReplace over a directory: err = nil, want failure")
	}
	if !isTransientRenameError(err) {
		t.Errorf("err = %v, want the transient access-denied error the retry loop sees", err)
	}
	// Slow CI disks can exceed 500ms; a retried rename would spend the full budget.
	if elapsed > renameRetryBudget*3/4 {
		t.Errorf("elapsed = %v, want a return well under the %v retry budget", elapsed, renameRetryBudget)
	}
	if _, statErr := os.Lstat(src); statErr != nil {
		t.Errorf("src removed: %v", statErr)
	}
}

// TestWriteFileOverDirectoryFailsFast covers the same failure through WriteFile,
// which must wrap it like any other rename failure and clean up its temp file.
func TestWriteFileOverDirectoryFailsFast(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err := WriteFile(dst, []byte("new"), 0o600)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("WriteFile over a directory: err = nil, want failure")
	}
	if !strings.HasPrefix(err.Error(), "rename temp file") {
		t.Errorf("err = %q, want prefix %q", err, "rename temp file")
	}
	// Slow CI disks can exceed 500ms; a retried rename would spend the full budget.
	if elapsed > renameRetryBudget*3/4 {
		t.Errorf("elapsed = %v, want a return well under the %v retry budget", elapsed, renameRetryBudget)
	}
	if got := dirEntryNames(t, dir); !slices.Equal(got, []string{"dst"}) {
		t.Errorf("dir entries = %v, want [dst] left by the caller", got)
	}
}

// TestWriteFileReadOnlyTargetFailsFast checks that a rename over an existing
// read-only file, which Windows reports as the transient ERROR_ACCESS_DENIED,
// fails at once instead of spending the retry budget.
func TestWriteFileReadOnlyTargetFailsFast(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	// TempDir removal fails while the target is read-only; this cleanup runs
	// before t.TempDir's own.
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Errorf("restore mode: %v", err)
		}
	})

	// Replacing a read-only target with the same read-only mode is the case
	// mutate sends: it passes the target's original mode to WriteFile.
	start := time.Now()
	err := WriteFile(path, []byte("new"), 0o444)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("WriteFile over a read-only target: err = nil, want failure")
	}
	if !strings.HasPrefix(err.Error(), "rename temp file") {
		t.Errorf("err = %q, want prefix %q", err, "rename temp file")
	}
	// Slow CI disks can exceed 500ms; a retried rename would spend the full budget.
	if elapsed > renameRetryBudget*3/4 {
		t.Errorf("elapsed = %v, want a return well under the %v retry budget", elapsed, renameRetryBudget)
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

// TestWriteFileNewReadOnlyPath checks that a read-only mode is applied to a new
// target and survives the rename.
func TestWriteFileNewReadOnlyPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")

	if err := WriteFile(path, []byte("new"), 0o444); err != nil {
		t.Fatalf("WriteFile to a new read-only path: %v", err)
	}
	// TempDir removal fails while the target is read-only; this cleanup runs
	// before t.TempDir's own.
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Errorf("restore mode: %v", err)
		}
	})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("content = %q, want %q", data, "new")
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o200 != 0 {
		t.Errorf("mode = %v, want the read-only attribute set", info.Mode())
	}
	if got := dirEntryNames(t, dir); !slices.Equal(got, []string{"out.json"}) {
		t.Errorf("dir entries = %v, want [out.json]", got)
	}
}

// heldTarget is an exclusive handle on path that can be released at most once
// from any goroutine.
type heldTarget struct {
	handle windows.Handle
	once   sync.Once
	err    error
}

// holdExclusive opens path without sharing, so a rename over it fails with a
// sharing violation until the handle is released.
func holdExclusive(t *testing.T, path string) *heldTarget {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("CreateFile(%s): %v", path, err)
	}
	return &heldTarget{handle: handle}
}

// release closes the handle, if it is still open, and returns the close error.
func (h *heldTarget) release() error {
	h.once.Do(func() { h.err = windows.CloseHandle(h.handle) })
	return h.err
}

// checkRelease closes the handle if needed and fails the test on a close error.
func (h *heldTarget) checkRelease(t *testing.T) {
	t.Helper()
	if err := h.release(); err != nil {
		t.Errorf("CloseHandle: %v", err)
	}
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
