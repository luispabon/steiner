//go:build windows

package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

const (
	netOnlyTestLauncher = `C:\Program Files\Steiner\wxc-exec.exe`
	netOnlyTestPolicy   = `C:\Users\steiner\AppData\Local\steiner\mxc\run\0123456789abcdef.json`
	netOnlyTestHelper   = `C:\Users\steiner\AppData\Local\steiner\mxc\helper\0123456789ab\steiner.exe`
	netOnlyTestRoot     = `C:\Users\steiner\AppData\Local\steiner\mxc`
)

func netOnlyTestLaunchArgs() launchArgs {
	return launchArgs{
		PrivateStation: true,
		PolicySHA256:   launchTestSHA256,
		Argv: []string{netOnlyTestLauncher, netOnlyTestPolicy, launchSeparator,
			`C:\Program Files\Git\bin\bash.exe`, "-lc", "true"},
	}
}

func netOnlyTestSelf() privateStationSelf {
	return privateStationSelf{
		executable: netOnlyTestHelper,
		workingDir: netOnlyTestRoot,
		pid:        4242,
		created:    638000000000000000,
		std:        [3]uintptr{11, 12, 13},
	}
}

func TestPrivateStationInnerArgs(t *testing.T) {
	a := netOnlyTestLaunchArgs()
	self := netOnlyTestSelf()
	inner := privateStationInnerArgs(a, self)

	if !inner.PrivateStation || !inner.Inner {
		t.Fatalf("inner flags = private %v, inner %v; want both set", inner.PrivateStation, inner.Inner)
	}
	if inner.Desktop != "" {
		t.Fatalf("inner desktop = %q, want cleared", inner.Desktop)
	}
	if inner.StdHandles != self.std {
		t.Fatalf("inner std handles = %v, want %v", inner.StdHandles, self.std)
	}
	if inner.ParentPID != self.pid || inner.ParentCreated != self.created {
		t.Fatalf("inner parent = %d:%d, want %d:%d", inner.ParentPID, inner.ParentCreated, self.pid, self.created)
	}
	if inner.PolicySHA256 != a.PolicySHA256 {
		t.Fatalf("inner policy digest = %q, want unchanged %q", inner.PolicySHA256, a.PolicySHA256)
	}
	if !slices.Equal(inner.Argv, a.Argv) {
		t.Fatalf("inner argv = %q, want unchanged %q", inner.Argv, a.Argv)
	}

	want := []string{
		launchFlagPrivateStation, launchFlagInner, launchFlagStd, "11,12,13",
		launchFlagParent, "4242:638000000000000000",
		launchFlagPolicySHA256, launchTestSHA256,
		launchSeparator, netOnlyTestLauncher, netOnlyTestPolicy, launchSeparator,
		`C:\Program Files\Git\bin\bash.exe`, "-lc", "true",
	}
	got := formatLaunchArgs(inner)
	if !slices.Equal(got, want) {
		t.Fatalf("formatted inner args = %q, want %q", got, want)
	}
	parsed, err := parseLaunchArgs(got)
	if err != nil {
		t.Fatalf("parse the inner args back: %v", err)
	}
	if !parsed.PrivateStation || !parsed.Inner || parsed.Desktop != "" {
		t.Fatalf("parsed flags = private %v, inner %v, desktop %q; want private, inner, no desktop",
			parsed.PrivateStation, parsed.Inner, parsed.Desktop)
	}
	if parsed.StdHandles != self.std {
		t.Fatalf("parsed std handles = %v, want %v", parsed.StdHandles, self.std)
	}
	if parsed.ParentPID != self.pid || parsed.ParentCreated != self.created {
		t.Fatalf("parsed parent = %d:%d, want %d:%d", parsed.ParentPID, parsed.ParentCreated, self.pid, self.created)
	}
	if parsed.PolicySHA256 != a.PolicySHA256 || !slices.Equal(parsed.Argv, a.Argv) {
		t.Fatalf("parsed policy/argv = %q/%q, want %q/%q", parsed.PolicySHA256, parsed.Argv, a.PolicySHA256, a.Argv)
	}
}

func TestPrivateStationCreateRequest(t *testing.T) {
	self := netOnlyTestSelf()
	inner := privateStationInnerArgs(netOnlyTestLaunchArgs(), self)
	req, err := privateStationCreateRequest(self, inner)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	if req.application != self.executable {
		t.Fatalf("application = %q, want the helper's own path %q", req.application, self.executable)
	}
	if req.workingDir != self.workingDir {
		t.Fatalf("working directory = %q, want %q", req.workingDir, self.workingDir)
	}
	if len(req.argv) < 2 || req.argv[0] != self.executable || req.argv[1] != privateStationHelperCommand {
		t.Fatalf("argv = %q, want %q %q ...", req.argv, self.executable, privateStationHelperCommand)
	}
	if !slices.Equal(req.argv[2:], formatLaunchArgs(inner)) {
		t.Fatalf("argv tail = %q, want %q", req.argv[2:], formatLaunchArgs(inner))
	}
	wantFlags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT)
	if req.flags != wantFlags {
		t.Fatalf("creation flags = %#x, want suspended and Unicode environment only (%#x)", req.flags, wantFlags)
	}
	wantEnv, err := mxcSystemEnv()
	if err != nil {
		t.Fatalf("read the fixed system environment: %v", err)
	}
	if got := decodeEnvBlock(t, req.env); !slices.Equal(got, wantEnv) {
		t.Fatalf("environment = %q, want the fixed system environment %q", got, wantEnv)
	}
}

func decodeEnvBlock(t *testing.T, block []uint16) []string {
	t.Helper()
	if len(block) == 0 || block[len(block)-1] != 0 {
		t.Fatalf("environment block %v is not NUL terminated", block)
	}
	var entries []string
	start := 0
	for i, value := range block {
		if value != 0 {
			continue
		}
		if i == start {
			if i != len(block)-1 {
				t.Fatalf("environment block has data after its closing NUL at %d", i)
			}
			return entries
		}
		entries = append(entries, windows.UTF16ToString(block[start:i]))
		start = i + 1
	}
	t.Fatalf("environment block %v has no closing NUL entry", block)
	return nil
}

func TestPrivateStationWorkingDir(t *testing.T) {
	tests := []struct {
		name       string
		executable string
		want       string
	}{
		{
			name:       "staged helper copy",
			executable: netOnlyTestHelper,
			want:       netOnlyTestRoot,
		},
		{
			name:       "staged helper copy with case differences",
			executable: `C:\Users\steiner\AppData\Local\STEINER\mxc\HELPER\0123456789AB\Steiner.EXE`,
			want:       `C:\Users\steiner\AppData\Local\STEINER\mxc`,
		},
		{name: "relative path", executable: `helper\0123456789ab\steiner.exe`},
		{name: "wrong executable name", executable: `C:\cache\steiner\mxc\helper\0123456789ab\wxc-exec.exe`},
		{name: "short hash directory", executable: `C:\cache\steiner\mxc\helper\01234567\steiner.exe`},
		{name: "non-hex hash directory", executable: `C:\cache\steiner\mxc\helper\0123456789az\steiner.exe`},
		{name: "missing helper directory", executable: `C:\cache\steiner\mxc\stage\0123456789ab\steiner.exe`},
		{name: "no protected directory", executable: `C:\helper\0123456789ab\steiner.exe`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := privateStationWorkingDir(tt.executable)
			if tt.want == "" {
				if err == nil {
					t.Fatalf("privateStationWorkingDir(%q) = %q, want an error", tt.executable, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("privateStationWorkingDir(%q): %v", tt.executable, err)
			}
			if got != tt.want {
				t.Fatalf("privateStationWorkingDir(%q) = %q, want %q", tt.executable, got, tt.want)
			}
		})
	}
}

func TestContainPrivateStationChild(t *testing.T) {
	child := windows.ProcessInformation{Process: 0x101, Thread: 0x102}
	job := windows.Handle(0x201)
	tests := []struct {
		name       string
		membership []bool
		assignErr  error
		wantCalls  []string
		wantErr    string
	}{
		{
			name:       "already a member",
			membership: []bool{true},
			wantCalls:  []string{"query"},
		},
		{
			name:       "assigned while suspended and rechecked",
			membership: []bool{false, true},
			wantCalls:  []string{"query", "assign", "query"},
		},
		{
			name:       "assignment failure",
			membership: []bool{false},
			assignErr:  errors.New("assignment refused"),
			wantCalls:  []string{"query", "assign"},
			wantErr:    "assignment refused",
		},
		{
			name:       "recheck still absent",
			membership: []bool{false, false},
			wantCalls:  []string{"query", "assign", "query"},
			wantErr:    "not a member of the launch job",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			index := 0
			ops := privateStationOps{
				inJob: func(process, gotJob windows.Handle) (bool, error) {
					calls = append(calls, "query")
					if process != child.Process || gotJob != job {
						t.Fatalf("queried process %#x job %#x, want %#x and %#x", process, gotJob, child.Process, job)
					}
					if index >= len(tt.membership) {
						return false, errors.New("unexpected membership query")
					}
					member := tt.membership[index]
					index++
					return member, nil
				},
				assign: func(gotJob, process windows.Handle) error {
					calls = append(calls, "assign")
					if gotJob != job || process != child.Process {
						t.Fatalf("assigned process %#x to job %#x, want %#x and %#x", process, gotJob, child.Process, job)
					}
					return tt.assignErr
				},
			}
			err := containPrivateStationChild(child, job, ops)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("containPrivateStationChild: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("containPrivateStationChild error = %v, want it to name %q", err, tt.wantErr)
			}
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("calls = %q, want %q", calls, tt.wantCalls)
			}
		})
	}
}

func TestLaunchPrivateStationOuterContainment(t *testing.T) {
	self := netOnlyTestSelf()
	child := windows.ProcessInformation{Process: 0x101, Thread: 0x102}
	job := windows.Handle(0x201)
	errResume := errors.New("fake resume failure")
	tests := []struct {
		name       string
		membership []bool
		queryErr   bool
		assignErr  error
		badParent  bool
		resumeErr  error
		wantCalls  []string
		wantErr    string
	}{
		{
			name:      "membership query failure terminates without resume",
			queryErr:  true,
			wantCalls: []string{"create", "query", "terminate"},
			wantErr:   "job membership",
		},
		{
			name:       "assignment failure terminates without resume",
			membership: []bool{false},
			assignErr:  errors.New("assignment refused"),
			wantCalls:  []string{"create", "query", "assign", "terminate"},
			wantErr:    "assignment refused",
		},
		{
			name:       "recheck failure terminates without resume",
			membership: []bool{false, false},
			wantCalls:  []string{"create", "query", "assign", "query", "terminate"},
			wantErr:    "not a member of the launch job",
		},
		{
			name:       "parent check failure terminates without resume",
			membership: []bool{true},
			badParent:  true,
			wantCalls:  []string{"create", "query", "terminate"},
			wantErr:    "check the parent process",
		},
		{
			name:       "contained child is resumed after the parent check",
			membership: []bool{true},
			resumeErr:  errResume,
			wantCalls:  []string{"create", "query", "resume"},
			wantErr:    "fake resume failure",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			var requests []privateStationRequest
			var terminated []windows.ProcessInformation
			index := 0
			parent := windows.CurrentProcess()
			if tt.badParent {
				parent = 0
			}
			ops := privateStationOps{
				self: func() (privateStationSelf, error) { return self, nil },
				create: func(req privateStationRequest) (windows.ProcessInformation, error) {
					calls = append(calls, "create")
					requests = append(requests, req)
					return child, nil
				},
				inJob: func(process, gotJob windows.Handle) (bool, error) {
					calls = append(calls, "query")
					if process != child.Process || gotJob != job {
						t.Fatalf("queried process %#x job %#x, want %#x and %#x", process, gotJob, child.Process, job)
					}
					if tt.queryErr {
						return false, errors.New("query job membership failed")
					}
					if index >= len(tt.membership) {
						return false, errors.New("unexpected membership query")
					}
					member := tt.membership[index]
					index++
					return member, nil
				},
				assign: func(gotJob, process windows.Handle) error {
					calls = append(calls, "assign")
					if gotJob != job || process != child.Process {
						t.Fatalf("assigned process %#x to job %#x, want %#x and %#x", process, gotJob, child.Process, job)
					}
					return tt.assignErr
				},
				resume: func(got windows.ProcessInformation) error {
					calls = append(calls, "resume")
					if got != child {
						t.Fatalf("resumed %v, want %v", got, child)
					}
					return tt.resumeErr
				},
				terminate: func(got windows.ProcessInformation) {
					calls = append(calls, "terminate")
					terminated = append(terminated, got)
				},
			}
			if _, err := launchPrivateStationOuterWith(netOnlyTestLaunchArgs(), job, parent, ops); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("launch error = %v, want it to name %q", err, tt.wantErr)
			}
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("calls = %q, want %q", calls, tt.wantCalls)
			}
			if len(requests) != 1 {
				t.Fatalf("created %d children, want exactly one", len(requests))
			}
			req := requests[0]
			if req.application != self.executable || req.workingDir != self.workingDir {
				t.Fatalf("request application/cwd = %q/%q, want %q/%q", req.application, req.workingDir, self.executable, self.workingDir)
			}
			if len(req.argv) < 2 || req.argv[1] != privateStationHelperCommand {
				t.Fatalf("request argv = %q, want the helper subcommand second", req.argv)
			}
			wantFlags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT)
			if req.flags != wantFlags {
				t.Fatalf("creation flags = %#x, want %#x", req.flags, wantFlags)
			}
			wantTerminated := 0
			for _, call := range tt.wantCalls {
				if call == "terminate" {
					wantTerminated++
				}
			}
			if len(terminated) != wantTerminated {
				t.Fatalf("terminated %d children, want %d", len(terminated), wantTerminated)
			}
			for _, got := range terminated {
				if got != child {
					t.Fatalf("terminated %v, want %v", got, child)
				}
			}
		})
	}
}

func TestLaunchPrivateStationOuterRequiresStagedHelper(t *testing.T) {
	// The test binary is not the staged helper copy, so the default self-state
	// resolution must refuse before any process is created.
	_, err := launchPrivateStationOuter(netOnlyTestLaunchArgs(), windows.Handle(1), windows.Handle(1))
	if err == nil || !strings.Contains(err.Error(), "running helper executable") {
		t.Fatalf("launch error = %v, want a refusal to run from an unstaged executable", err)
	}
}
