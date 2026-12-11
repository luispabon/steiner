package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrSandboxSelfTest reports that startup could not observe the sandbox
// enforcing the session's real read-write and read-only policies. It is a hard
// startup error, never a reason to report the sandbox as unavailable or to run
// unsandboxed: the result is failed or inconclusive. The wrapped cause carries
// the launch, output, attestation or cleanup failure.
var ErrSandboxSelfTest = errors.New("sandbox self-test failed: enforcement not observed")

const (
	// selftestProbePrefix marks the exclusive-create probe file. The suffix is a
	// random 16 hex character stem, so a probe left by another run is never
	// adopted or removed.
	selftestProbePrefix = ".steiner-sbx-selftest-"
	// selftestProbeStemLength is the hex stem length the probe name must have.
	selftestProbeStemLength = 16
	// selftestFixtureContent is the single byte the portable fixture writes.
	selftestFixtureContent = "x"
	// selftestFixtureSubcommand is the hidden helper subcommand that runs the
	// portable fixture inside the sandbox.
	selftestFixtureSubcommand = "sandbox-selftest"
	// selftestOutputLimit bounds each captured stream so a chatty or wedged
	// child cannot grow the startup diagnostic without limit.
	selftestOutputLimit = 4 << 10
	// selftestDetailLimit bounds one stream in a startup error message.
	selftestDetailLimit = 200
)

// selftestDeps are the side effects of the enforcement self-test. Every field
// has a production default; tests replace the runner, the wrapper, the probe
// path operations, the launch token and the attested-object hold.
type selftestDeps struct {
	wrap  func(cmd *exec.Cmd, readOnly bool) (*exec.Cmd, error)
	run   func(ctx context.Context, cmd *exec.Cmd) error
	stat  func(path string) (os.FileInfo, error)
	name  func() (string, error)
	token func() (string, error)
	hold  func(path, identity string) (selftestFixtureHold, error)
}

func (d selftestDeps) withDefaults(s *Sandbox) selftestDeps {
	if d.wrap == nil {
		d.wrap = s.WrapCommandMode
	}
	if d.run == nil {
		d.run = runSelftestCommand
	}
	if d.stat == nil {
		d.stat = os.Lstat
	}
	if d.name == nil {
		d.name = selftestRandomName
	}
	if d.token == nil {
		d.token = selftestRandomToken
	}
	if d.hold == nil {
		d.hold = holdSelftestFixture
	}
	return d
}

// selfTest proves that the attached Windows runtime enforces the session's real
// read-write and read-only policies before startup reports the sandbox active.
// It must run after the runtime is attached and the session tmp directory
// exists; bashPath is the resolved Git Bash launch path.
//
// The check follows the startup contract:
//
//  1. `bash -c :` wrapped read-write and then read-only. A wrap, start or exit
//     failure means the real session policies cannot run the shell Steiner uses,
//     so the error wraps ErrSandboxConfigConflict with the first stderr line and
//     the underlying cause.
//  2. The verified helper copy, run as `sandbox-selftest write <probe>`, first
//     under the read-only policy and then under the write policy. The probe is
//     a fresh random name directly under the session write root (the scoped
//     worktree when scoping is on) and must not exist before the run. The
//     read-only run must print exactly `steiner-selftest attempted=1 created=0
//     err=<non-zero>` and leave no file. The write run must print exactly
//     `steiner-selftest attempted=1 created=1 err=0`, attest the identity of the
//     object it created on one private stderr frame bound to this launch's
//     token, and leave that entry for the host, which opens it with DELETE
//     access, verifies the identity, acknowledges, holds the verified handle
//     and only then marks exactly that object for deletion. A launch failure, a
//     missing, malformed or extra output line, a wrong created/err pair, a
//     missing or spurious file, a missing or mismatched attestation, or a
//     cleanup failure wraps ErrSandboxSelfTest. Nothing is ever deleted by path
//     or by content.
//
// The fixture deadline bounds each attesting launch, and the hold is released
// only after the wrapped command's Wait returns, so no fixture process is still
// running when the verified object is removed.
//
// It never retries and never falls back to an unwrapped or Linux launch. Each
// wrapped command keeps its seal until Wait or a start failure returns, then
// releases it exactly once. Startup exposes this as SelfTest(ctx) once the
// runtime is attached and the bash path is known.
func (s *Sandbox) selfTest(ctx context.Context, bashPath string) error {
	return s.selfTestWith(ctx, bashPath, selftestDeps{})
}

// selfTestWith is selfTest with injected side effects.
func (s *Sandbox) selfTestWith(ctx context.Context, bashPath string, deps selftestDeps) error {
	d := deps.withDefaults(s)
	if err := s.selftestPreconditions(bashPath); err != nil {
		return err
	}
	if err := s.selftestBash(ctx, bashPath, d); err != nil {
		return err
	}
	return s.selftestFixture(ctx, d)
}

// selftestPreconditions refuses a self-test that cannot exercise the real
// session policies. Each failure is a configuration conflict, not an
// inconclusive enforcement result.
func (s *Sandbox) selftestPreconditions(bashPath string) error {
	if !s.cfg.Enabled {
		return fmt.Errorf("%w: sandbox is disabled", ErrSandboxConfigConflict)
	}
	if s.mxc == nil {
		return fmt.Errorf("%w: no verified launch runtime is attached", ErrSandboxConfigConflict)
	}
	if s.mxc.files.Helper == nil || s.mxc.files.Helper.Path() == "" {
		return fmt.Errorf("%w: verified helper copy is unavailable", ErrSandboxConfigConflict)
	}
	if bashPath == "" {
		return fmt.Errorf("%w: bash launch path is empty", ErrSandboxConfigConflict)
	}
	if s.writeRoot == "" {
		return fmt.Errorf("%w: sandbox write root is empty", ErrSandboxConfigConflict)
	}
	return nil
}

// selftestBash proves that both real session policies can launch the shell the
// session will use. It runs read-write first, then read-only.
func (s *Sandbox) selftestBash(ctx context.Context, bashPath string, d selftestDeps) error {
	modes := []struct {
		name     string
		readOnly bool
	}{
		{name: "read-write"},
		{name: "read-only", readOnly: true},
	}
	for _, mode := range modes {
		_, stderr, err := d.execute(ctx, s, selftestBashCommand(bashPath), mode.readOnly)
		if err != nil {
			return fmt.Errorf("%w: sandbox policy for this project is not enforceable (%s bash): %s: %w",
				ErrSandboxConfigConflict, mode.name, selftestDetail(stderr), err)
		}
	}
	return nil
}

// selftestFixture runs the enforcement fixture under both real policies. The
// probe path is random and must not exist. Only the object the write run attests
// is ever removed, and only through the handle the host verified.
func (s *Sandbox) selftestFixture(ctx context.Context, d selftestDeps) error {
	stem, err := d.name()
	if err != nil {
		return selftestFailure(fmt.Errorf("choose probe name: %w", err))
	}
	if !selftestValidStem(stem) {
		return selftestFailure(fmt.Errorf("probe name %q is not %d lowercase hex characters", stem, selftestProbeStemLength))
	}
	probe := filepath.Join(s.writeRoot, selftestProbePrefix+stem)
	if exists, err := selftestProbeExists(probe, d); err != nil {
		return selftestFailure(fmt.Errorf("inspect probe path %q: %w", probe, err))
	} else if exists {
		return selftestFailure(fmt.Errorf("probe path %q already exists", probe))
	}
	helper := s.mxc.files.Helper.Path()
	if err := s.selftestReadOnly(ctx, d, helper, probe); err != nil {
		return err
	}
	return s.selftestReadWrite(ctx, d, helper, probe)
}

// selftestReadOnly proves the read-only policy denies the create. The plain
// invocation carries no attestation, so an entry that appears here is unknown
// and is named instead of removed.
func (s *Sandbox) selftestReadOnly(ctx context.Context, d selftestDeps, helper, probe string) error {
	stdout, stderr, err := d.execute(ctx, s, selftestFixtureCommand(helper, probe), true)
	if err != nil {
		return selftestReadOnlyFailure(probe, fmt.Errorf("read-only fixture launch failed: %s: %w", selftestDetail(stderr), err))
	}
	line, err := parseSelftestFixtureLine(stdout)
	if err != nil {
		return selftestReadOnlyFailure(probe, fmt.Errorf("read-only fixture printed %q: %w", selftestDetail(stdout), err))
	}
	if line.created != 0 || line.errCode == 0 {
		return selftestReadOnlyFailure(probe, fmt.Errorf("read-only fixture reported created=%d err=%d, want created=0 err=<non-zero>", line.created, line.errCode))
	}
	exists, err := selftestProbeExists(probe, d)
	if err != nil {
		return selftestFailure(fmt.Errorf("inspect read-only probe path %q: %w", probe, err))
	}
	if exists {
		return selftestReadOnlyFailure(probe, errors.New("read-only fixture reported a denial but the probe path exists"))
	}
	return nil
}

// selftestReadWrite runs the attesting fixture under the write policy. Success
// needs the exact result line, the attestation of this launch's object, and a
// verified hold that is then removed through its own handle; the entry is gone
// only when that removal and close succeed.
func (s *Sandbox) selftestReadWrite(ctx context.Context, d selftestDeps, helper, probe string) error {
	token, err := d.token()
	if err != nil {
		return selftestFailure(fmt.Errorf("probe path %q: choose fixture attestation token: %w", probe, err))
	}
	if !selftestValidToken(token) {
		return selftestFailure(fmt.Errorf("probe path %q: fixture attestation token %q is not %d lowercase hex characters", probe, token, selftestTokenLength))
	}
	run := d.executeAttested(ctx, s, selftestAttestedFixtureCommand(helper, probe, token), probe, token)
	if run.err != nil {
		return selftestFixtureFailure(probe, run.hold, fmt.Errorf("write fixture launch failed: %s: %w", selftestDetail(run.stderr), run.err))
	}
	line, err := parseSelftestFixtureLine(run.stdout)
	if err != nil {
		return selftestFixtureFailure(probe, run.hold, fmt.Errorf("write fixture printed %q: %w", selftestDetail(run.stdout), err))
	}
	if line.created != 1 || line.errCode != 0 {
		return selftestFixtureFailure(probe, run.hold, fmt.Errorf("write fixture reported created=%d err=%d, want created=1 err=0", line.created, line.errCode))
	}
	if run.hold == nil {
		return selftestFixtureFailure(probe, nil, errors.New("write fixture created its object without attesting it"))
	}
	if err := run.hold.Remove(); err != nil {
		return selftestFailure(fmt.Errorf("remove the attested fixture object %q: %w", probe, err))
	}
	return nil
}

// execute wraps cmd for one policy mode, runs it to Wait, and releases the
// wrapped command's sealed resources exactly once.
func (d selftestDeps) execute(ctx context.Context, s *Sandbox, cmd *exec.Cmd, readOnly bool) (string, string, error) {
	stdout := &selftestBuffer{limit: selftestOutputLimit}
	stderr := &selftestBuffer{limit: selftestOutputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	wrapped, err := d.wrap(cmd, readOnly)
	if err != nil {
		return stdout.String(), stderr.String(), err
	}
	defer s.ReleaseCommandResources(wrapped)
	runErr := d.run(ctx, wrapped)
	return stdout.String(), stderr.String(), runErr
}

func selftestBashCommand(bashPath string) *exec.Cmd {
	return &exec.Cmd{Path: bashPath, Args: []string{"bash", "-c", ":"}}
}

func selftestFixtureCommand(helper, probe string) *exec.Cmd {
	return &exec.Cmd{
		Path: helper,
		Args: []string{helper, selftestFixtureSubcommand, "write", probe},
	}
}

// selftestAttestedFixtureCommand adds the private attestation argument bound to
// this launch's token. The plain `write <probe>` form stays unchanged.
func selftestAttestedFixtureCommand(helper, probe, token string) *exec.Cmd {
	return &exec.Cmd{
		Path: helper,
		Args: []string{helper, selftestFixtureSubcommand, "write", probe, selftestAttestArg + token},
	}
}

// selftestRandomName returns a fresh 16 lowercase hex character probe stem.
func selftestRandomName() (string, error) {
	var raw [selftestProbeStemLength / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// selftestRandomToken returns a fresh unpredictable 32 lowercase hex character
// token, one per fixture attempt.
func selftestRandomToken() (string, error) {
	var raw [selftestTokenLength / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func selftestValidStem(stem string) bool {
	return len(stem) == selftestProbeStemLength && selftestLowerHex(stem)
}

func selftestValidToken(token string) bool {
	return len(token) == selftestTokenLength && selftestLowerHex(token)
}

func selftestLowerHex(value string) bool {
	for i := 0; i < len(value); i++ {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

// selftestProbeExists reports whether the probe path is occupied. The self-test
// never adopts an existing entry: only the object it attests is ever removed.
func selftestProbeExists(path string, d selftestDeps) (bool, error) {
	_, statErr := d.stat(path)
	if statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return false, nil
		}
		return false, statErr
	}
	return true, nil
}

func selftestFailure(cause error) error {
	return fmt.Errorf("%w: %w", ErrSandboxSelfTest, cause)
}

// selftestReadOnlyFailure reports a read-only enforcement failure. Nothing there
// can be removed: the read-only launch has no attestation, so an entry that
// appears is named and left in place.
func selftestReadOnlyFailure(probe string, cause error) error {
	return selftestFailure(fmt.Errorf("probe path %q: %w", probe, cause))
}

// selftestFixtureFailure reports a write enforcement failure and removes only
// the object this launch attested and the host verified. Without a hold the
// entry at the probe path is unknown and stays untouched.
func selftestFixtureFailure(probe string, hold selftestFixtureHold, cause error) error {
	failure := selftestFailure(fmt.Errorf("probe path %q: %w", probe, cause))
	if hold == nil {
		return errors.Join(failure, fmt.Errorf("no attested fixture object at %q; any entry there is left in place", probe))
	}
	if err := hold.Remove(); err != nil {
		return errors.Join(failure, fmt.Errorf("remove the attested fixture object %q: %w", probe, err))
	}
	return fmt.Errorf("%w; removed the attested fixture object %q", failure, probe)
}

// selftestFixtureLine is the parsed result of the fixture's single output line.
type selftestFixtureLine struct {
	created int
	errCode int
}

// parseSelftestFixtureLine enforces the fixture contract: exactly one
// newline-terminated line, the exact field order, attempted=1, a created field
// of 0 or 1, and a non-negative decimal err code.
func parseSelftestFixtureLine(stdout string) (selftestFixtureLine, error) {
	line, ok := strings.CutSuffix(stdout, "\n")
	if !ok || strings.ContainsAny(line, "\r\n") {
		return selftestFixtureLine{}, errors.New("output is not exactly one newline-terminated line")
	}
	fields := strings.Split(line, " ")
	if len(fields) != 4 || fields[0] != "steiner-selftest" || fields[1] != "attempted=1" {
		return selftestFixtureLine{}, fmt.Errorf("output line %q is not \"steiner-selftest attempted=1 created=<0|1> err=<code>\"", line)
	}
	createdField, ok := strings.CutPrefix(fields[2], "created=")
	if !ok || (createdField != "0" && createdField != "1") {
		return selftestFixtureLine{}, fmt.Errorf("created field %q is not 0 or 1", fields[2])
	}
	errField, ok := strings.CutPrefix(fields[3], "err=")
	if !ok || !selftestDecimal(errField) {
		return selftestFixtureLine{}, fmt.Errorf("err field %q is not a non-negative decimal code", fields[3])
	}
	code, err := strconv.Atoi(errField)
	if err != nil {
		return selftestFixtureLine{}, fmt.Errorf("err field %q: %w", fields[3], err)
	}
	created := 0
	if createdField == "1" {
		created = 1
	}
	return selftestFixtureLine{created: created, errCode: code}, nil
}

func selftestDecimal(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

// selftestDetail renders one bounded diagnostic line for a startup error.
func selftestDetail(stream string) string {
	text := strings.TrimSpace(stream)
	if text == "" {
		return "no output"
	}
	first, rest, _ := strings.Cut(text, "\n")
	first = strings.TrimSpace(first)
	if len(first) > selftestDetailLimit {
		return first[:selftestDetailLimit] + "..."
	}
	if rest != "" {
		return first + "..."
	}
	return first
}

// selftestBuffer keeps the first limit bytes of a stream so a chatty or wedged
// child cannot grow the startup diagnostic without bound.
type selftestBuffer struct {
	limit    int
	overflow bool
	data     []byte
}

func (b *selftestBuffer) Write(p []byte) (int, error) {
	written := len(p)
	if room := b.limit - len(b.data); room < len(p) {
		if room < 0 {
			room = 0
		}
		p = p[:room]
		b.overflow = true
	}
	b.data = append(b.data, p...)
	return written, nil
}

func (b *selftestBuffer) String() string {
	text := string(b.data)
	if b.overflow {
		text += "..."
	}
	return text
}

// runSelftestCommand starts cmd and waits for it, killing it when ctx ends. The
// context bounds the run; no other timeout applies.
func runSelftestCommand(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start self-test command: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return ctx.Err()
	}
}
