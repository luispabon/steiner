//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The station lifecycle itself needs a fresh logon session and moves the process
// window station, so it stays with the isolated helper and the step-11 VM proof.
// The handle-transfer half is tested here with fakes over real kernel handles,
// which is what proves the parent gate and the partial-failure cleanup.

// errStationTestDuplicate is the failure a fake duplicate reports.
var errStationTestDuplicate = errors.New("duplicate refused by the test")

// stationTestEvent creates a real closable kernel handle the fakes can hand out,
// so a test can tell an open handle from one the implementation closed.
func stationTestEvent(t *testing.T) windows.Handle {
	t.Helper()
	handle, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatalf("create a test event handle: %v", err)
	}
	return handle
}

// stationHandleOpen reports whether handle still names a live kernel object. A
// closed handle value fails GetHandleInformation with ERROR_INVALID_HANDLE.
func stationHandleOpen(t *testing.T, handle windows.Handle) bool {
	t.Helper()
	var flags uint32
	r, _, callErr := procGetHandleInformation.Call(uintptr(handle), uintptr(unsafe.Pointer(&flags)))
	if r != 0 {
		return true
	}
	if !errors.Is(callErr, windows.ERROR_INVALID_HANDLE) {
		t.Fatalf("GetHandleInformation(%#x): %v", handle, callErr)
	}
	return false
}

// stationTestAdoption returns adoption fakes over outer, a real handle the
// implementation must close, with a fixed creation time and the duplicate
// behaviour under test.
func stationTestAdoption(t *testing.T, outer windows.Handle, created uint64, duplicate stationHandleDuplicate) stationAdoption {
	t.Helper()
	return stationAdoption{
		open: func(_ uint32) (windows.Handle, error) { return outer, nil },
		created: func(process windows.Handle) (uint64, error) {
			if process != outer {
				t.Errorf("read the creation time of %#x, want the opened outer %#x", process, outer)
			}
			return created, nil
		},
		duplicate: duplicate,
	}
}

func TestAdoptStationStdHandles(t *testing.T) {
	outer := stationTestEvent(t)
	sources := [3]uintptr{0x2c, 0x30, 0x34}
	var made [3]windows.Handle
	var asked []windows.Handle
	adoption := stationTestAdoption(t, outer, 42, func(sourceProcess, source windows.Handle) (windows.Handle, error) {
		if sourceProcess != outer {
			t.Errorf("duplicate from process %#x, want the opened outer %#x", sourceProcess, outer)
		}
		asked = append(asked, source)
		handle := stationTestEvent(t)
		made[len(asked)-1] = handle
		return handle, nil
	})
	handles, err := adoptStationStdHandles(
		launchArgs{ParentPID: 4321, ParentCreated: 42, StdHandles: sources}, adoption)
	if err != nil {
		t.Fatalf("adopt the outer standard handles: %v", err)
	}
	defer closeLaunchHandles(handles[:])
	if want := []windows.Handle{windows.Handle(sources[0]), windows.Handle(sources[1]), windows.Handle(sources[2])}; !reflect.DeepEqual(asked, want) {
		t.Errorf("duplicated outer handles %v, want the supplied values %v", asked, want)
	}
	if handles != made {
		t.Errorf("adopted handles %v, want the duplicates %v", handles, made)
	}
	for i, handle := range handles {
		if !stationHandleOpen(t, handle) {
			t.Errorf("adopted handle %d = %#x is closed, want it owned by the caller", i, handle)
		}
	}
	if stationHandleOpen(t, outer) {
		t.Error("adoption left the opened outer handle open after success")
	}
}

func TestAdoptStationStdHandlesRejectsRecycledPID(t *testing.T) {
	outer := stationTestEvent(t)
	duplicated := false
	adoption := stationTestAdoption(t, outer, 99, func(_, _ windows.Handle) (windows.Handle, error) {
		duplicated = true
		return 0, errStationTestDuplicate
	})
	handles, err := adoptStationStdHandles(
		launchArgs{ParentPID: 4321, ParentCreated: 42, StdHandles: [3]uintptr{4, 8, 12}}, adoption)
	if err == nil {
		t.Fatal("adoption accepted a creation time that is not the outer's")
	}
	if !strings.Contains(err.Error(), "was created at 99, not 42") {
		t.Errorf("error = %v, want it to name both creation times", err)
	}
	if handles != ([3]windows.Handle{}) {
		t.Errorf("adoption returned handles %v after refusing the outer, want none", handles)
	}
	if duplicated {
		t.Error("adoption duplicated a handle from an outer it refused")
	}
	if stationHandleOpen(t, outer) {
		t.Error("adoption left the opened outer handle open after a creation-time mismatch")
	}
}

func TestAdoptStationStdHandlesClosesOuterOnFailure(t *testing.T) {
	t.Run("open refused", func(t *testing.T) {
		adoption := stationAdoption{
			open: func(uint32) (windows.Handle, error) { return 0, windows.ERROR_ACCESS_DENIED },
			created: func(windows.Handle) (uint64, error) {
				t.Fatal("read a creation time from a handle that never opened")
				return 0, nil
			},
			duplicate: func(_, _ windows.Handle) (windows.Handle, error) {
				t.Fatal("duplicated a handle from an outer that never opened")
				return 0, nil
			},
		}
		handles, err := adoptStationStdHandles(launchArgs{ParentPID: 4321}, adoption)
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Fatalf("error = %v, want the open refusal", err)
		}
		if handles != ([3]windows.Handle{}) {
			t.Errorf("adoption returned handles %v after a failed open, want none", handles)
		}
	})
	t.Run("creation time unreadable", func(t *testing.T) {
		outer := stationTestEvent(t)
		adoption := stationTestAdoption(t, outer, 42, func(_, _ windows.Handle) (windows.Handle, error) {
			t.Fatal("duplicated a handle before the outer was identified")
			return 0, nil
		})
		adoption.created = func(windows.Handle) (uint64, error) { return 0, windows.ERROR_ACCESS_DENIED }
		handles, err := adoptStationStdHandles(launchArgs{ParentPID: 4321}, adoption)
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Fatalf("error = %v, want the creation-time read failure", err)
		}
		if handles != ([3]windows.Handle{}) {
			t.Errorf("adoption returned handles %v after an unreadable creation time, want none", handles)
		}
		if stationHandleOpen(t, outer) {
			t.Error("adoption left the opened outer handle open after a creation-time read failure")
		}
	})
}

func TestDuplicateStationStdHandlesReleasesPartial(t *testing.T) {
	outer := stationTestEvent(t)
	var made []windows.Handle
	calls := 0
	duplicate := func(sourceProcess, _ windows.Handle) (windows.Handle, error) {
		if sourceProcess != outer {
			t.Errorf("duplicate from process %#x, want %#x", sourceProcess, outer)
		}
		calls++
		if calls == 3 {
			return 0, errStationTestDuplicate
		}
		handle := stationTestEvent(t)
		made = append(made, handle)
		return handle, nil
	}
	handles, err := duplicateStationStdHandles(outer, [3]uintptr{4, 8, 12}, duplicate)
	if !errors.Is(err, errStationTestDuplicate) {
		t.Fatalf("error = %v, want the refused third duplicate", err)
	}
	if !strings.Contains(err.Error(), "duplicate standard handle 2") {
		t.Errorf("error = %v, want it to name the failing handle", err)
	}
	if handles != ([3]windows.Handle{}) {
		t.Errorf("partial failure returned handles %v, want the zero array", handles)
	}
	if len(made) != 2 {
		t.Fatalf("duplicated %d handles before the failure, want 2", len(made))
	}
	for i, handle := range made {
		if stationHandleOpen(t, handle) {
			t.Errorf("duplicate %d = %#x survived the partial failure", i, handle)
		}
	}
}

// TestAdoptPrivateStationStdHandlesFromSelf runs the real Windows adoption
// against this process, the only outer a test can own. It proves the open
// accesses, the creation-time gate, DUPLICATE_SAME_ACCESS and inherit false
// without creating a station or replacing a standard handle.
func TestAdoptPrivateStationStdHandlesFromSelf(t *testing.T) {
	sources, ok := stationTestStdHandleValues(t)
	if !ok {
		t.Skip("not every standard handle is open in this test process")
	}
	pid, created := currentLaunchParentIdentity(t)
	handles, err := adoptPrivateStationStdHandles(launchArgs{ParentPID: pid, ParentCreated: created, StdHandles: sources})
	if err != nil {
		t.Fatalf("adopt this process's standard handles: %v", err)
	}
	defer closeLaunchHandles(handles[:])
	seen := make(map[windows.Handle]bool, len(handles))
	for i, handle := range handles {
		if handle == 0 || handle == windows.InvalidHandle {
			t.Fatalf("adopted handle %d = %#x, want a real handle", i, handle)
		}
		if seen[handle] {
			t.Errorf("adopted handle %d = %#x duplicates an earlier handle", i, handle)
		}
		seen[handle] = true
		if handleIsInheritable(t, handle) {
			t.Errorf("adopted handle %d = %#x is inheritable, want a non-inheritable duplicate", i, handle)
		}
	}
	for i, which := range [3]uint32{windows.STD_INPUT_HANDLE, windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE} {
		got, err := windows.GetStdHandle(which)
		if err != nil {
			t.Fatalf("read standard handle %d: %v", i, err)
		}
		if uintptr(got) != sources[i] {
			t.Errorf("standard handle %d = %#x, want the untouched original %#x", i, got, sources[i])
		}
	}
	if _, err := adoptPrivateStationStdHandles(launchArgs{ParentPID: pid, ParentCreated: created + 1, StdHandles: sources}); err == nil {
		t.Error("adoption accepted a creation time that is not this process's")
	}
}

func TestAdoptPrivateStationStdHandlesRejectsUnknownOuter(t *testing.T) {
	handles, err := adoptPrivateStationStdHandles(launchArgs{ParentPID: 0, ParentCreated: 1, StdHandles: [3]uintptr{4, 8, 12}})
	if err == nil {
		t.Fatal("adoption accepted PID 0 as the outer process")
	}
	if !strings.Contains(err.Error(), "open outer process 0") {
		t.Errorf("error = %v, want it to name the outer it could not open", err)
	}
	if handles != ([3]windows.Handle{}) {
		t.Errorf("adoption returned handles %v after a failed open, want none", handles)
	}
}

// errStationTestStep is the failure an injected private-station step reports.
var errStationTestStep = errors.New("station step refused by the test")

// stationTestRun is one injected private-station creation: the named step that
// fails, if any, and the close calls the implementation makes.
type stationTestRun struct {
	fail   string
	closes []string
}

const (
	stationTestStationHandle = windows.Handle(0x51)
	stationTestDesktopHandle = windows.Handle(0x52)
)

// step reports the injected failure when name is the step under test.
func (r *stationTestRun) step(name string) error {
	if r.fail == name {
		return errStationTestStep
	}
	return nil
}

// calls returns the injected USER calls, with fixed object handles.
func (r *stationTestRun) calls() privateStationCalls {
	return privateStationCalls{
		touchStation: func() error { return r.step("touch") },
		securityAttributes: func() (*windows.SecurityAttributes, error) {
			if err := r.step("attributes"); err != nil {
				return nil, err
			}
			return &windows.SecurityAttributes{}, nil
		},
		createStation: func(*windows.SecurityAttributes) (windows.Handle, error) {
			if err := r.step("create station"); err != nil {
				return 0, err
			}
			return stationTestStationHandle, nil
		},
		stationName: func(windows.Handle) (string, error) {
			if err := r.step("station name"); err != nil {
				return "", err
			}
			return "steiner-sbx-station", nil
		},
		assignProcess: func(windows.Handle) error { return r.step("assign process") },
		createDesktop: func(string, *windows.SecurityAttributes) (windows.Handle, error) {
			if err := r.step("create desktop"); err != nil {
				return 0, err
			}
			return stationTestDesktopHandle, nil
		},
		assignThread: func(windows.Handle) error { return r.step("assign thread") },
		closeStation: func(windows.Handle) error { r.closes = append(r.closes, "station"); return nil },
		closeDesktop: func(windows.Handle) error { r.closes = append(r.closes, "desktop"); return nil },
	}
}

// TestCreatePrivateStationDesktopReleasesOnlyUnassociatedObjects pins the station
// lifetime ownership point by point: an object the process or thread is already
// bound to is left for process exit, and only a station or desktop that never got
// associated is closed again. The real creation needs a net-only logon session,
// so the USER calls are injected.
func TestCreatePrivateStationDesktopReleasesOnlyUnassociatedObjects(t *testing.T) {
	tests := []struct {
		fail   string
		closes []string
	}{
		{fail: "touch"},
		{fail: "attributes"},
		{fail: "create station"},
		{fail: "station name", closes: []string{"station"}},
		{fail: "assign process", closes: []string{"station"}},
		{fail: "create desktop"},
		{fail: "assign thread", closes: []string{"desktop"}},
		{},
	}
	for _, tc := range tests {
		name := tc.fail
		if name == "" {
			name = "success"
		}
		t.Run(name, func(t *testing.T) {
			run := &stationTestRun{fail: tc.fail}
			desktop, err := createPrivateStationDesktopWith(run.calls())
			if tc.fail == "" {
				if err != nil {
					t.Fatalf("create the private station: %v", err)
				}
				want := fmt.Sprintf(`steiner-sbx-station\steiner-sbx-%d`, windows.GetCurrentProcessId())
				if desktop != want {
					t.Errorf("desktop = %q, want %q", desktop, want)
				}
			} else {
				if !errors.Is(err, errStationTestStep) {
					t.Fatalf("error = %v, want the refused %s step", err, tc.fail)
				}
				if desktop != "" {
					t.Errorf("desktop = %q after a failure, want none", desktop)
				}
			}
			if !reflect.DeepEqual(run.closes, tc.closes) {
				t.Errorf("closed %v after the %q step, want %v", run.closes, name, tc.closes)
			}
		})
	}
}

// TestRunPrivateStationThreadPropagatesResult pins the station thread contract:
// the operation's result reaches the caller unchanged, and the thread that ran it
// stays locked and held afterwards instead of being unlocked and returned.
func TestRunPrivateStationThreadPropagatesResult(t *testing.T) {
	tests := []struct {
		name string
		code int
		err  error
	}{
		{name: "child status", code: 7},
		{name: "refusal", err: errStationTestStep},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ran := make(chan uint32, 1)
			held := make(chan uint32, 1)
			code, err := runPrivateStationThread(func() (int, error) {
				ran <- windows.GetCurrentThreadId()
				return tc.code, tc.err
			}, func() { held <- windows.GetCurrentThreadId() })
			if code != tc.code {
				t.Errorf("code = %d, want %d", code, tc.code)
			}
			if !errors.Is(err, tc.err) {
				t.Errorf("error = %v, want %v", err, tc.err)
			}
			if ranThread, heldThread := <-ran, <-held; heldThread != ranThread {
				t.Errorf("held on OS thread %d after running on %d, want the locked thread the station is bound to", heldThread, ranThread)
			}
		})
	}
}

// TestRunPrivateStationThreadReturnsBeforeHold proves the caller gets the result
// while the thread is still held, so the route can return to the process boundary
// without releasing the station association first.
func TestRunPrivateStationThreadReturnsBeforeHold(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	code, err := runPrivateStationThread(func() (int, error) { return 3, nil }, func() { <-release })
	if code != 3 || err != nil {
		t.Fatalf("run = (%d, %v), want (3, nil) with the thread still held", code, err)
	}
}

// TestHoldPrivateStationThreadParks pins the production hold: it must not return,
// because a locked goroutine that returns ends its OS thread. The goroutine this
// test starts stays parked for the rest of the binary, which is the contract.
func TestHoldPrivateStationThreadParks(t *testing.T) {
	done := make(chan struct{})
	go func() {
		holdPrivateStationThread()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("holdPrivateStationThread returned, want it parked until process exit")
	case <-time.After(50 * time.Millisecond):
	}
}

// stationTestStdHandleValues returns this process's standard handle values and
// reports whether every one is open.
func stationTestStdHandleValues(t *testing.T) ([3]uintptr, bool) {
	t.Helper()
	var values [3]uintptr
	for i, which := range [3]uint32{windows.STD_INPUT_HANDLE, windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE} {
		handle, err := windows.GetStdHandle(which)
		if err != nil {
			t.Fatalf("read standard handle %d: %v", i, err)
		}
		if handle == 0 || handle == windows.InvalidHandle {
			return values, false
		}
		values[i] = uintptr(handle)
	}
	return values, true
}
