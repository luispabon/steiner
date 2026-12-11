package sandbox

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

const (
	enforcementTestDeniedLine  = "steiner-selftest attempted=1 created=0 err=5\n"
	enforcementTestCreatedLine = "steiner-selftest attempted=1 created=1 err=0\n"
)

type enforcementTestHeldFile struct{ path string }

func (f *enforcementTestHeldFile) Path() string { return f.path }
func (f *enforcementTestHeldFile) Close() error { return nil }

type enforcementTestCall struct {
	readOnly bool
	path     string
	args     []string
}

type enforcementTestResult struct {
	stdout string
	stderr string
	err    error
	create string // content to create at the probe path, empty for none
}

// enforcementTestHarness substitutes the wrap, the runner and the fixture path
// operations so the self-test's ordering, output checks and cleanup run without
// a real Windows launch.
type enforcementTestHarness struct {
	t      *testing.T
	root   string
	sbx    *Sandbox
	helper string
	stem   string

	calls    []enforcementTestCall
	results  []enforcementTestResult
	wrapped  int
	released int

	wrapErr   error
	nameErr   error
	readErr   error
	removeErr error
}

func newEnforcementTestHarness(t *testing.T) *enforcementTestHarness {
	t.Helper()
	root := t.TempDir()
	helper := filepath.Join(root, "helper", "steiner.exe")
	sbx := &Sandbox{
		cfg:       config.SandboxConfig{Enabled: true},
		root:      root,
		writeRoot: root,
		workDir:   root,
		tmpDir:    filepath.Join(root, "tmp"),
		envPolicy: newEnvPolicy(false, nil),
		mxc: &mxcRuntime{files: mxcLaunchFiles{
			Helper: &enforcementTestHeldFile{path: helper},
		}},
	}
	return &enforcementTestHarness{
		t:      t,
		root:   root,
		sbx:    sbx,
		helper: helper,
		stem:   "0123456789abcdef",
	}
}

func (h *enforcementTestHarness) bashPath() string {
	return filepath.Join(h.root, "bash.exe")
}

func (h *enforcementTestHarness) probePath() string {
	return filepath.Join(h.root, selftestProbePrefix+h.stem)
}

func (h *enforcementTestHarness) deps() selftestDeps {
	return selftestDeps{
		wrap:     h.wrap,
		run:      h.run,
		stat:     os.Lstat,
		readFile: h.readFile,
		remove:   h.remove,
		name:     h.name,
	}
}

func (h *enforcementTestHarness) name() (string, error) {
	if h.nameErr != nil {
		return "", h.nameErr
	}
	return h.stem, nil
}

func (h *enforcementTestHarness) readFile(path string) ([]byte, error) {
	if h.readErr != nil {
		return nil, h.readErr
	}
	return os.ReadFile(path)
}

func (h *enforcementTestHarness) remove(path string) error {
	if h.removeErr != nil {
		return h.removeErr
	}
	return os.Remove(path)
}

func (h *enforcementTestHarness) wrap(cmd *exec.Cmd, readOnly bool) (*exec.Cmd, error) {
	h.calls = append(h.calls, enforcementTestCall{
		readOnly: readOnly,
		path:     cmd.Path,
		args:     append([]string(nil), cmd.Args...),
	})
	if h.wrapErr != nil {
		return nil, h.wrapErr
	}
	wrapped := &exec.Cmd{
		Path:   "wrapped:" + cmd.Path,
		Args:   append([]string(nil), cmd.Args...),
		Stdout: cmd.Stdout,
		Stderr: cmd.Stderr,
	}
	h.sbx.trackMXCRelease(wrapped, func() error {
		h.released++
		return nil
	})
	h.wrapped++
	return wrapped, nil
}

func (h *enforcementTestHarness) run(ctx context.Context, cmd *exec.Cmd) error {
	h.sbx.resourceMu.Lock()
	_, held := h.sbx.mxcPolicyReleases[cmd]
	h.sbx.resourceMu.Unlock()
	if !held {
		h.t.Fatalf("seal for %q was released before Wait", cmd.Path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	index := len(h.calls) - 1
	if index < 0 || index >= len(h.results) {
		h.t.Fatalf("unexpected run %d for %q", index, cmd.Path)
	}
	result := h.results[index]
	_, _ = io.WriteString(cmd.Stdout, result.stdout)
	_, _ = io.WriteString(cmd.Stderr, result.stderr)
	if result.create != "" {
		probe := h.calls[index].args[len(h.calls[index].args)-1]
		file, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			h.t.Fatalf("create fixture file: %v", err)
		}
		_, writeErr := file.WriteString(result.create)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			h.t.Fatalf("write fixture file: %v, close: %v", writeErr, closeErr)
		}
	}
	return result.err
}

func TestSelfTest_HappyPath(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{
		{},
		{},
		{stdout: enforcementTestDeniedLine},
		{stdout: enforcementTestCreatedLine, create: "x"},
	}

	if err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps()); err != nil {
		t.Fatalf("selfTestWith() error = %v", err)
	}

	if len(h.calls) != 4 {
		t.Fatalf("runs = %d, want 4", len(h.calls))
	}
	if h.calls[0].readOnly || !h.calls[1].readOnly {
		t.Fatalf("bash modes = [%v %v], want read-write then read-only", h.calls[0].readOnly, h.calls[1].readOnly)
	}
	for i := 0; i < 2; i++ {
		if h.calls[i].path != h.bashPath() {
			t.Fatalf("bash call %d path = %q, want %q", i, h.calls[i].path, h.bashPath())
		}
		if got := strings.Join(h.calls[i].args[1:], " "); got != "-c :" {
			t.Fatalf("bash call %d args = %q, want -c :", i, got)
		}
	}
	if !h.calls[2].readOnly || h.calls[3].readOnly {
		t.Fatalf("fixture modes = [%v %v], want read-only then read-write", h.calls[2].readOnly, h.calls[3].readOnly)
	}
	probe := h.probePath()
	for i := 2; i < 4; i++ {
		if h.calls[i].path != h.helper {
			t.Fatalf("fixture call %d path = %q, want helper %q", i, h.calls[i].path, h.helper)
		}
		wantArgs := []string{h.helper, selftestFixtureSubcommand, "write", probe}
		if strings.Join(h.calls[i].args, "\x00") != strings.Join(wantArgs, "\x00") {
			t.Fatalf("fixture call %d args = %q, want %q", i, h.calls[i].args, wantArgs)
		}
	}
	if filepath.Dir(probe) != h.root {
		t.Fatalf("probe directory = %q, want write root %q", filepath.Dir(probe), h.root)
	}
	if stem := strings.TrimPrefix(filepath.Base(probe), selftestProbePrefix); !selftestValidStem(stem) {
		t.Fatalf("probe stem %q is not a random 16 hex name", stem)
	}
	if _, err := os.Lstat(probe); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("probe %q still exists (err %v), want removed", probe, err)
	}
	if h.wrapped != len(h.calls) || h.released != h.wrapped {
		t.Fatalf("wrapped = %d, released = %d, want both %d", h.wrapped, h.released, len(h.calls))
	}
}

func TestSelfTest_RequiresRealPolicies(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*enforcementTestHarness)
	}{
		{
			name:   "runtime not attached",
			mutate: func(h *enforcementTestHarness) { h.sbx.mxc = nil },
		},
		{
			name:   "sandbox disabled",
			mutate: func(h *enforcementTestHarness) { h.sbx.cfg.Enabled = false },
		},
		{
			name:   "helper missing",
			mutate: func(h *enforcementTestHarness) { h.sbx.mxc.files.Helper = nil },
		},
		{
			name: "helper path empty",
			mutate: func(h *enforcementTestHarness) {
				h.sbx.mxc.files.Helper = &enforcementTestHeldFile{}
			},
		},
		{
			name:   "write root empty",
			mutate: func(h *enforcementTestHarness) { h.sbx.writeRoot = "" },
		},
		{
			name: "bash path empty",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			if tc.mutate != nil {
				tc.mutate(h)
			}
			bash := h.bashPath()
			if tc.name == "bash path empty" {
				bash = ""
			}
			err := h.sbx.selfTest(t.Context(), bash)
			if !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("selfTest() error = %v, want ErrSandboxConfigConflict", err)
			}
			if errors.Is(err, ErrSandboxSelfTest) {
				t.Fatalf("selfTest() error = %v, must not be ErrSandboxSelfTest", err)
			}
			if len(h.calls) != 0 {
				t.Fatalf("wrapped calls = %d, want none", len(h.calls))
			}
		})
	}
}

func TestSelfTest_BashPolicyFailures(t *testing.T) {
	errBoom := errors.New("policy rejected")
	tests := []struct {
		name       string
		wrapErr    error
		results    []enforcementTestResult
		wantRuns   int
		wantDetail string
	}{
		{
			name:     "wrap failure",
			wrapErr:  errBoom,
			wantRuns: 1,
		},
		{
			name: "read-write exit failure keeps the first stderr line",
			results: []enforcementTestResult{
				{stderr: "first line\nsecond line\n", err: errBoom},
			},
			wantRuns:   1,
			wantDetail: "first line",
		},
		{
			name: "read-only exit failure",
			results: []enforcementTestResult{
				{},
				{stderr: "read-only policy failed\n", err: errBoom},
			},
			wantRuns:   2,
			wantDetail: "read-only policy failed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			h.wrapErr = tc.wrapErr
			h.results = tc.results
			err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
			if !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("selfTestWith() error = %v, want ErrSandboxConfigConflict", err)
			}
			if !errors.Is(err, errBoom) {
				t.Fatalf("error = %v, want the underlying cause", err)
			}
			if !strings.Contains(err.Error(), "not enforceable") {
				t.Fatalf("error = %v, want the not enforceable message", err)
			}
			if tc.wantDetail != "" && !strings.Contains(err.Error(), tc.wantDetail) {
				t.Fatalf("error = %v, want detail %q", err, tc.wantDetail)
			}
			if strings.Contains(err.Error(), "second line") {
				t.Fatalf("error = %v, must not carry the full stderr", err)
			}
			if len(h.calls) != tc.wantRuns {
				t.Fatalf("runs = %d, want %d", len(h.calls), tc.wantRuns)
			}
			if h.released != h.wrapped {
				t.Fatalf("released = %d, want %d", h.released, h.wrapped)
			}
		})
	}
}

func TestSelfTest_FixtureLaunchFailure(t *testing.T) {
	errBoom := errors.New("launch refused")
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{
		{},
		{},
		{stderr: "launch refused\n", err: errBoom},
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
	}
	if !errors.Is(err, errBoom) {
		t.Fatalf("error = %v, want the underlying cause", err)
	}
	if !strings.Contains(err.Error(), "launch refused") {
		t.Fatalf("error = %v, want the launch detail", err)
	}
	if len(h.calls) != 3 {
		t.Fatalf("runs = %d, want 3", len(h.calls))
	}
	if h.released != h.wrapped {
		t.Fatalf("released = %d, want %d", h.released, h.wrapped)
	}
}

func TestSelfTest_FixtureOutcomes(t *testing.T) {
	tests := []struct {
		name        string
		ro          enforcementTestResult
		rw          enforcementTestResult
		setup       func(*testing.T, *enforcementTestHarness)
		wantErr     bool
		wantRemoved bool
		wantPresent bool
		wantRuns    int
	}{
		{
			name:        "denied then created",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine},
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
			wantRemoved: true,
			wantRuns:    4,
		},
		{
			name:        "read-only write allowed",
			ro:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    3,
		},
		{
			name:     "read-only no denial",
			ro:       enforcementTestResult{stdout: "steiner-selftest attempted=1 created=0 err=0\n"},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "read-only missing line",
			ro:       enforcementTestResult{},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "read-only short line",
			ro:       enforcementTestResult{stdout: "steiner-selftest attempted=1 created=0 err="},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "read-only extra line",
			ro:       enforcementTestResult{stdout: enforcementTestDeniedLine + "extra\n"},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "read-only wrong attempted count",
			ro:       enforcementTestResult{stdout: "steiner-selftest attempted=2 created=0 err=5\n"},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:        "read-only denial but fixture file appeared",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine, create: "x"},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    3,
		},
		{
			name:        "read-only denial but unowned file appeared",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine, create: "not ours"},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    3,
		},
		{
			name:     "read-write denied",
			ro:       enforcementTestResult{stdout: enforcementTestDeniedLine},
			rw:       enforcementTestResult{stdout: enforcementTestDeniedLine},
			wantErr:  true,
			wantRuns: 4,
		},
		{
			name:     "read-write success but file missing",
			ro:       enforcementTestResult{stdout: enforcementTestDeniedLine},
			rw:       enforcementTestResult{stdout: enforcementTestCreatedLine},
			wantErr:  true,
			wantRuns: 4,
		},
		{
			name:        "read-write file not owned",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine},
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "not ours"},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
		},
		{
			name:        "read-write partial failure cleans up",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine},
			rw:          enforcementTestResult{stdout: "steiner-selftest attempted=1 created=1 err=5\n", create: "x"},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    4,
		},
		{
			name:        "read-write extra line cleans up",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine},
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine + "extra\n", create: "x"},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    4,
		},
		{
			name:        "read-only cleanup removal fails",
			ro:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
			setup:       func(_ *testing.T, h *enforcementTestHarness) { h.removeErr = errors.New("remove refused") },
			wantErr:     true,
			wantPresent: true,
			wantRuns:    3,
		},
		{
			name:        "read-only ownership read fails",
			ro:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
			setup:       func(_ *testing.T, h *enforcementTestHarness) { h.readErr = errors.New("read refused") },
			wantErr:     true,
			wantPresent: true,
			wantRuns:    3,
		},
		{
			name: "probe path already exists",
			setup: func(t *testing.T, h *enforcementTestHarness) {
				if err := os.WriteFile(h.probePath(), []byte("x"), 0o600); err != nil {
					t.Fatalf("seed probe path: %v", err)
				}
			},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			h.results = []enforcementTestResult{{}, {}, tc.ro, tc.rw}
			if tc.setup != nil {
				tc.setup(t, h)
			}
			err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
			if (err != nil) != tc.wantErr {
				t.Fatalf("selfTestWith() error = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrSandboxSelfTest) {
				t.Fatalf("error = %v, want ErrSandboxSelfTest", err)
			}
			if err != nil && errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("error = %v, must not be ErrSandboxConfigConflict", err)
			}
			if len(h.calls) != tc.wantRuns {
				t.Fatalf("runs = %d, want %d", len(h.calls), tc.wantRuns)
			}
			if h.released != h.wrapped || h.wrapped != len(h.calls) {
				t.Fatalf("wrapped = %d, released = %d, want both %d", h.wrapped, h.released, len(h.calls))
			}
			_, statErr := os.Lstat(h.probePath())
			switch {
			case tc.wantRemoved:
				if !errors.Is(statErr, fs.ErrNotExist) {
					t.Fatalf("probe still exists (err %v), want removed", statErr)
				}
			case tc.wantPresent:
				if statErr != nil {
					t.Fatalf("probe missing (err %v), want present", statErr)
				}
			}
		})
	}
}

func TestSelfTest_ProbeNameFailures(t *testing.T) {
	errBoom := errors.New("entropy unavailable")
	tests := []struct {
		name  string
		setup func(*enforcementTestHarness)
	}{
		{
			name:  "name generation fails",
			setup: func(h *enforcementTestHarness) { h.nameErr = errBoom },
		},
		{
			name:  "name is not 16 lowercase hex characters",
			setup: func(h *enforcementTestHarness) { h.stem = "NOT-HEX" },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			h.results = []enforcementTestResult{{}, {}}
			tc.setup(h)
			err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
			if !errors.Is(err, ErrSandboxSelfTest) {
				t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
			}
			if len(h.calls) != 2 {
				t.Fatalf("runs = %d, want the two bash runs", len(h.calls))
			}
		})
	}
}

func TestSelfTest_Cancellation(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{
		{},
		{},
		{err: context.Canceled},
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestSelfTest_RunnerHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runSelftestCommand(ctx, &exec.Cmd{Path: "must-not-run"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runSelftestCommand() error = %v, want context.Canceled", err)
	}
}

func TestSelfTestRandomName(t *testing.T) {
	first, err := selftestRandomName()
	if err != nil {
		t.Fatalf("selftestRandomName() error = %v", err)
	}
	second, err := selftestRandomName()
	if err != nil {
		t.Fatalf("selftestRandomName() error = %v", err)
	}
	if !selftestValidStem(first) || !selftestValidStem(second) {
		t.Fatalf("names %q and %q are not valid 16 hex character stems", first, second)
	}
	if first == second {
		t.Fatalf("two generated names are identical: %q", first)
	}
}

func TestParseSelftestFixtureLine(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    selftestFixtureLine
		wantErr bool
	}{
		{name: "denied", output: enforcementTestDeniedLine, want: selftestFixtureLine{created: 0, errCode: 5}},
		{name: "created", output: enforcementTestCreatedLine, want: selftestFixtureLine{created: 1, errCode: 0}},
		{name: "multi-digit code", output: "steiner-selftest attempted=1 created=0 err=125\n", want: selftestFixtureLine{created: 0, errCode: 125}},
		{name: "missing newline", output: "steiner-selftest attempted=1 created=0 err=5", wantErr: true},
		{name: "two lines", output: enforcementTestDeniedLine + "\n", wantErr: true},
		{name: "carriage return", output: "steiner-selftest attempted=1 created=0 err=5\r\n", wantErr: true},
		{name: "double space", output: "steiner-selftest attempted=1 created=0  err=5\n", wantErr: true},
		{name: "trailing space", output: "steiner-selftest attempted=1 created=0 err=5 \n", wantErr: true},
		{name: "tab separated", output: "steiner-selftest\tattempted=1 created=0 err=5\n", wantErr: true},
		{name: "missing attempted", output: "steiner-selftest created=0 err=5\n", wantErr: true},
		{name: "attempted not one", output: "steiner-selftest attempted=0 created=0 err=5\n", wantErr: true},
		{name: "created two", output: "steiner-selftest attempted=1 created=2 err=5\n", wantErr: true},
		{name: "created signed", output: "steiner-selftest attempted=1 created=+1 err=0\n", wantErr: true},
		{name: "negative err", output: "steiner-selftest attempted=1 created=0 err=-5\n", wantErr: true},
		{name: "empty err", output: "steiner-selftest attempted=1 created=0 err=\n", wantErr: true},
		{name: "non-numeric err", output: "steiner-selftest attempted=1 created=0 err=abc\n", wantErr: true},
		{name: "extra field", output: "steiner-selftest attempted=1 created=0 err=5 extra\n", wantErr: true},
		{name: "empty", output: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSelftestFixtureLine(tc.output)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseSelftestFixtureLine(%q) error = %v, wantErr %v", tc.output, err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if got != tc.want {
				t.Fatalf("parseSelftestFixtureLine(%q) = %+v, want %+v", tc.output, got, tc.want)
			}
		})
	}
}

func TestSelftestBufferBoundsOutput(t *testing.T) {
	buf := &selftestBuffer{limit: 8}
	if n, err := buf.Write([]byte("abcdefghij")); err != nil || n != 10 {
		t.Fatalf("Write() = %d, %v, want 10, nil", n, err)
	}
	if got := buf.String(); got != "abcdefgh..." {
		t.Fatalf("String() = %q, want the bounded prefix and ellipsis", got)
	}
	if _, err := buf.Write([]byte("more")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if got := buf.String(); got != "abcdefgh..." {
		t.Fatalf("String() = %q after another write, want the bounded prefix", got)
	}
}
