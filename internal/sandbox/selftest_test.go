package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
)

const (
	enforcementTestDeniedLine  = "steiner-selftest attempted=1 created=0 err=5\n"
	enforcementTestCreatedLine = "steiner-selftest attempted=1 created=1 err=0\n"
	enforcementTestToken       = "0123456789abcdef0123456789abcdef"
	enforcementTestIdentity    = "0badc0de:00000000deadbeef"
)

type enforcementTestHeldFile struct{ path string }

func (f *enforcementTestHeldFile) Path() string { return f.path }
func (f *enforcementTestHeldFile) Close() error { return nil }

type enforcementTestCall struct {
	readOnly bool
	path     string
	args     []string
}

// enforcementTestResult emulates one fixture launch: what it writes to its
// streams, whether it creates the probe file, whether it attests and consumes
// the acknowledgment, and how it ends.
type enforcementTestResult struct {
	stdout string
	stderr string // non-protocol launcher diagnostics
	frame  string // protocol frame without its newline, empty for none
	frame2 string // second protocol frame, which must fail the handshake
	split  bool   // deliver the frame in two writes
	nonl   bool   // omit the frame's final newline
	create string // fixture content to create at the probe path, empty for none
	ack    bool   // emulate the fixture reading its one acknowledgment byte
	err    error
}

// enforcementTestHoldCall records one attestation verification attempt.
type enforcementTestHoldCall struct {
	path     string
	identity string
	exists   bool
}

// enforcementTestHold is the fake verified fixture object. It models handle
// disposition by removing the path, and records that removal happened.
type enforcementTestHold struct {
	h       *enforcementTestHarness
	path    string
	removed bool
}

func (f *enforcementTestHold) Remove() error {
	f.removed = true
	if f.h.removeErr != nil {
		return f.h.removeErr
	}
	return os.Remove(f.path)
}

// enforcementTestHarness substitutes the wrap, the runner, the probe path
// operations, the launch token and the attested-object verification so the
// self-test's ordering, protocol checks and cleanup run without a real Windows
// launch.
type enforcementTestHarness struct {
	t      *testing.T
	root   string
	sbx    *Sandbox
	helper string
	stem   string
	token  string

	calls    []enforcementTestCall
	results  []enforcementTestResult
	wrapped  int
	released int

	releaseCh  chan struct{} // optional: signaled after each policy release
	wrapErr    error
	wrapErrRun int // runs that wrap successfully before wrapErr applies
	nameErr    error
	tokenErr   error
	tokenBad   bool
	statErr    error
	holdErr    error
	removeErr  error

	holds []enforcementTestHoldCall
	held  []*enforcementTestHold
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
		token:  enforcementTestToken,
	}
}

func (h *enforcementTestHarness) bashPath() string {
	return filepath.Join(h.root, "bash.exe")
}

func (h *enforcementTestHarness) probePath() string {
	return filepath.Join(h.root, selftestProbePrefix+h.stem)
}

// probePathQuoted returns the probe path the way the self-test quotes it with
// %q, so assertions hold on every platform: Windows backslashes appear escaped
// in the quoted form.
func (h *enforcementTestHarness) probePathQuoted() string {
	return fmt.Sprintf("%q", h.probePath())
}

func (h *enforcementTestHarness) frame(identity string) string {
	return selftestAttestFramePrefix + h.token + selftestAttestFileField + identity
}

func (h *enforcementTestHarness) deps() selftestDeps {
	return selftestDeps{
		wrap:  h.wrap,
		run:   h.run,
		stat:  h.stat,
		name:  h.name,
		token: h.tokenFn,
		hold:  h.hold,
	}
}

func (h *enforcementTestHarness) name() (string, error) {
	if h.nameErr != nil {
		return "", h.nameErr
	}
	return h.stem, nil
}

func (h *enforcementTestHarness) tokenFn() (string, error) {
	if h.tokenErr != nil {
		return "", h.tokenErr
	}
	if h.tokenBad {
		return "NOT-A-TOKEN", nil
	}
	return h.token, nil
}

func (h *enforcementTestHarness) stat(path string) (os.FileInfo, error) {
	if h.statErr != nil {
		return nil, h.statErr
	}
	return os.Lstat(path)
}

// hold models the host's delete-capable open and identity comparison: it fails
// when the probe is missing and records whether the object was still there.
func (h *enforcementTestHarness) hold(path, identity string) (selftestFixtureHold, error) {
	_, statErr := os.Lstat(path)
	exists := statErr == nil
	h.holds = append(h.holds, enforcementTestHoldCall{path: path, identity: identity, exists: exists})
	if h.holdErr != nil {
		return nil, h.holdErr
	}
	if !exists {
		return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	hold := &enforcementTestHold{h: h, path: path}
	h.held = append(h.held, hold)
	return hold, nil
}

func (h *enforcementTestHarness) wrap(cmd *exec.Cmd, readOnly bool) (*exec.Cmd, error) {
	h.calls = append(h.calls, enforcementTestCall{
		readOnly: readOnly,
		path:     cmd.Path,
		args:     append([]string(nil), cmd.Args...),
	})
	if h.wrapErr != nil && len(h.calls) > h.wrapErrRun {
		return nil, h.wrapErr
	}
	wrapped := &exec.Cmd{
		Path:   "wrapped:" + cmd.Path,
		Args:   append([]string(nil), cmd.Args...),
		Stdin:  cmd.Stdin,
		Stdout: cmd.Stdout,
		Stderr: cmd.Stderr,
	}
	h.sbx.trackMXCRelease(wrapped, func() error {
		h.released++
		if h.releaseCh != nil {
			select {
			case h.releaseCh <- struct{}{}:
			default:
			}
		}
		return nil
	})
	h.wrapped++
	return wrapped, nil
}

func (h *enforcementTestHarness) run(ctx context.Context, cmd *exec.Cmd) error {
	h.sbx.tmpMu.Lock()
	_, held := h.sbx.mxcPolicyReleases[cmd]
	h.sbx.tmpMu.Unlock()
	if !held {
		h.t.Errorf("seal for %q was released before Wait", cmd.Path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	index := len(h.calls) - 1
	if index < 0 || index >= len(h.results) {
		h.t.Errorf("unexpected run %d for %q", index, cmd.Path)
		return errors.New("harness: unexpected self-test run")
	}
	result := h.results[index]
	if result.create != "" {
		probe := h.calls[index].args[3]
		file, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			h.t.Errorf("create fixture file: %v", err)
			return errors.New("harness: create fixture file")
		}
		_, writeErr := file.WriteString(result.create)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			h.t.Errorf("write fixture file: %v, close: %v", writeErr, closeErr)
			return errors.New("harness: write fixture file")
		}
	}
	if result.stdout != "" {
		_, _ = io.WriteString(cmd.Stdout, result.stdout)
	}
	if result.stderr != "" {
		_, _ = io.WriteString(cmd.Stderr, result.stderr)
	}
	for _, frame := range []string{result.frame, result.frame2} {
		if frame == "" {
			continue
		}
		if result.split && len(frame) > 4 {
			half := len(frame) / 2
			_, _ = io.WriteString(cmd.Stderr, frame[:half])
			_, _ = io.WriteString(cmd.Stderr, frame[half:])
		} else {
			_, _ = io.WriteString(cmd.Stderr, frame)
		}
		if !result.nonl {
			_, _ = io.WriteString(cmd.Stderr, "\n")
		}
	}
	if result.ack {
		var ack [1]byte
		if cmd.Stdin == nil {
			h.t.Errorf("fixture has no stdin to acknowledge on")
			return errors.New("harness: fixture has no stdin")
		}
		if file, ok := cmd.Stdin.(*os.File); ok {
			_ = file.SetReadDeadline(time.Now().Add(5 * time.Second))
		}
		if _, err := io.ReadFull(cmd.Stdin, ack[:]); err != nil {
			h.t.Errorf("read acknowledgment: %v", err)
			return errors.New("harness: read acknowledgment")
		}
		if ack[0] != selftestAckByte {
			h.t.Errorf("acknowledgment = %#x, want %#x", ack[0], selftestAckByte)
			return errors.New("harness: wrong acknowledgment")
		}
	}
	return result.err
}

// fixtureResults returns the two bash results followed by the given fixture
// attempts, so each test only states the mode it exercises.
func fixtureResults(ro, rw enforcementTestResult) []enforcementTestResult {
	return []enforcementTestResult{{}, {}, ro, rw}
}

func TestSelfTest_HappyPath(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = fixtureResults(
		enforcementTestResult{stdout: enforcementTestDeniedLine},
		enforcementTestResult{stdout: enforcementTestCreatedLine, frame: h.frame(enforcementTestIdentity), ack: true, create: "x"},
	)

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
	plain := []string{h.helper, selftestFixtureSubcommand, "write", probe}
	if got := strings.Join(h.calls[2].args, "\x00"); got != strings.Join(plain, "\x00") {
		t.Fatalf("read-only fixture args = %q, want the unchanged plain invocation %q", h.calls[2].args, plain)
	}
	attested := append(append([]string(nil), plain...), selftestAttestArg+enforcementTestToken)
	if got := strings.Join(h.calls[3].args, "\x00"); got != strings.Join(attested, "\x00") {
		t.Fatalf("write fixture args = %q, want %q", h.calls[3].args, attested)
	}
	for i := 2; i < 4; i++ {
		if h.calls[i].path != h.helper {
			t.Fatalf("fixture call %d path = %q, want helper %q", i, h.calls[i].path, h.helper)
		}
	}
	if filepath.Dir(probe) != h.root {
		t.Fatalf("probe directory = %q, want write root %q", filepath.Dir(probe), h.root)
	}
	if stem := strings.TrimPrefix(filepath.Base(probe), selftestProbePrefix); !selftestValidStem(stem) {
		t.Fatalf("probe stem %q is not a random 16 hex name", stem)
	}
	if len(h.holds) != 1 {
		t.Fatalf("hold attempts = %d, want exactly the attested one", len(h.holds))
	}
	if h.holds[0].path != probe || h.holds[0].identity != enforcementTestIdentity {
		t.Fatalf("hold call = %+v, want the probe path and the attested identity", h.holds[0])
	}
	if !h.holds[0].exists {
		t.Fatal("the attested object was not present when the host opened it")
	}
	if len(h.held) != 1 || !h.held[0].removed {
		t.Fatalf("held = %d, removed = %v; want the verified object removed through its handle", len(h.held), len(h.held) == 1 && h.held[0].removed)
	}
	if _, err := os.Lstat(probe); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("probe %q still exists (err %v), want removed", probe, err)
	}
	if h.wrapped != len(h.calls) || h.released != h.wrapped {
		t.Fatalf("wrapped = %d, released = %d, want both %d", h.wrapped, h.released, len(h.calls))
	}
}
