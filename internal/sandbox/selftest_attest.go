package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The attestation protocol binds one fixture creation to the file object the
// host opens, verifies and holds until cleanup. The fixture creates its file
// exclusively, reports the volume-qualified identity of that live object on one
// framed stderr line, and waits for one acknowledgment byte on stdin before it
// closes the file and prints its usual result line. Only the object the host
// opened and verified against that identity is ever deleted, through that same
// handle; a path or a lookalike is never removed.
const (
	// selftestAttestArg prefixes the private optional fixture argument that asks
	// for the handshake. The bare `write <path>` invocation stays unchanged.
	selftestAttestArg = "attest="
	// selftestAttestFramePrefix starts the single attestation line.
	selftestAttestFramePrefix = "steiner-selftest-attest token="
	// selftestAttestFileField separates the token from the identity.
	selftestAttestFileField = " file="
	// selftestAttestLineLimit bounds one line while stderr is scanned. The
	// framed line is shorter, so a longer line is launcher diagnostics.
	selftestAttestLineLimit = 128
	// selftestTokenLength is the hex length of the per-launch token.
	selftestTokenLength = 32
	// selftestAckByte is the one byte the host sends after it verified and holds
	// the attested object.
	selftestAckByte = '1'
	// selftestFixtureDeadline bounds one attesting fixture launch, so a missing
	// frame or acknowledgment cannot hang startup.
	selftestFixtureDeadline = 20 * time.Second
	// selftestHandshakeExitCode is the fixture's exit status when its object was
	// created but the handshake failed. The result line is still printed.
	selftestHandshakeExitCode = 3
)

// selftestAckDeadline bounds the fixture's wait for the acknowledgment. The
// host's kill deadline is the outer bound; this one lets a fixture that is never
// acknowledged end itself. Tests shorten it.
var selftestAckDeadline = 10 * time.Second

// selftestFixtureHold is the verified fixture object the host keeps open from
// attestation until cleanup. Remove marks that object for deletion and releases
// the handle; it never deletes by path.
type selftestFixtureHold interface {
	Remove() error
}

// selftestAttestedRun is how one attesting fixture launch ended: the bounded
// streams, the hold the launch's attestation produced, and the run or handshake
// failure.
type selftestAttestedRun struct {
	stdout string
	stderr string
	hold   selftestFixtureHold
	err    error
}

// selftestAttestState is what the stderr frame handler records for its caller.
type selftestAttestState struct {
	hold selftestFixtureHold
}

// executeAttested wraps the attesting fixture command for the write policy, runs
// it to Wait under the fixture deadline, and returns the hold its attestation
// produced. The stderr copy goroutine frames the one attestation line, verifies
// the probe through a delete-capable handle, and only then writes the single
// acknowledgment byte to the fixture's stdin, so the existing streams carry the
// whole handshake. The hold stays open until the caller removes it, which is
// after Wait and after the wrapped command's seal is released.
func (d selftestDeps) executeAttested(ctx context.Context, s *Sandbox, cmd *exec.Cmd, probe, token string) selftestAttestedRun {
	stdout := &selftestBuffer{limit: selftestOutputLimit}
	diag := &selftestBuffer{limit: selftestOutputLimit}
	ackR, ackW, err := os.Pipe()
	if err != nil {
		return selftestAttestedRun{err: fmt.Errorf("create fixture acknowledgment pipe: %w", err)}
	}
	defer func() { _ = ackR.Close() }()
	defer func() { _ = ackW.Close() }()

	state := &selftestAttestState{}
	writer := &selftestAttestWriter{diag: diag, accept: d.attestAccept(probe, token, state, ackW)}

	cmd.Stdin = ackR
	cmd.Stdout = stdout
	cmd.Stderr = writer
	wrapped, err := d.wrap(cmd, false)
	if err != nil {
		return selftestAttestedRun{stdout: stdout.String(), stderr: diag.String(), err: err}
	}
	defer s.ReleaseCommandResources(wrapped)

	runCtx, cancel := context.WithTimeout(ctx, selftestFixtureDeadline)
	defer cancel()
	runErr := d.run(runCtx, wrapped)
	return selftestAttestedRun{
		stdout: stdout.String(),
		stderr: diag.String(),
		hold:   state.hold,
		err:    errors.Join(runErr, writer.err),
	}
}

// attestAccept returns the frame handler for one attesting launch. It verifies
// the frame, opens a delete-capable hold on the attested object, records it
// and only then acknowledges the fixture.
func (d selftestDeps) attestAccept(probe, token string, state *selftestAttestState, ackW *os.File) func(frame string) error {
	return func(frame string) error {
		identity, err := parseSelftestAttestFrame(frame, token)
		if err != nil {
			return err
		}
		hold, err := d.hold(probe, identity)
		if err != nil {
			return fmt.Errorf("verify the attested fixture object: %w", err)
		}
		state.hold = hold
		if _, err := ackW.Write([]byte{selftestAckByte}); err != nil {
			return fmt.Errorf("acknowledge the attested fixture object: %w", err)
		}
		return nil
	}
}

// selftestAttestWriter captures bounded fixture stderr while it scans for the
// single attestation line. It accepts every byte, so the child's stream always
// drains, and it tolerates launcher diagnostics, split writes and a missing
// final newline. Only the first protocol-prefixed line is handed to accept; a
// second one fails the handshake once, with the duplicate recorded a single
// time. A line past its bound is diagnostics until its actual newline, so no
// frame-shaped suffix of a longer line can ever be acknowledged.
type selftestAttestWriter struct {
	diag   *selftestBuffer
	accept func(frame string) error

	line      []byte
	discard   bool
	framed    bool
	duplicate bool
	err       error
}

func (w *selftestAttestWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if w.discard {
			if b == '\n' {
				w.discard = false
				_, _ = w.diag.Write([]byte("\n"))
				continue
			}
			_, _ = w.diag.Write([]byte{b})
			continue
		}
		if b == '\n' {
			w.lineDone()
			continue
		}
		if len(w.line) >= selftestAttestLineLimit {
			// Past the protocol line length the rest of this line can never be
			// the frame, so it stays diagnostics until the actual newline.
			_, _ = w.diag.Write(w.line)
			w.line = w.line[:0]
			w.discard = true
			_, _ = w.diag.Write([]byte{b})
			continue
		}
		w.line = append(w.line, b)
	}
	return len(p), nil
}

func (w *selftestAttestWriter) lineDone() {
	line := string(w.line)
	w.line = w.line[:0]
	if !strings.HasPrefix(line, selftestAttestFramePrefix) {
		_, _ = w.diag.Write([]byte(line + "\n"))
		return
	}
	if w.framed {
		if !w.duplicate {
			w.duplicate = true
			w.err = errors.Join(w.err, errors.New("the fixture attested more than one object"))
		}
		return
	}
	w.framed = true
	if w.accept != nil {
		if err := w.accept(line); err != nil {
			w.err = errors.Join(w.err, err)
		}
	}
}

// parseSelftestAttestFrame validates the one attestation line and returns the
// identity it reports. The token must be this launch's, so a frame left by
// another launch or an unrelated diagnostic can never authorize a removal.
func parseSelftestAttestFrame(line, token string) (string, error) {
	rest, ok := strings.CutPrefix(line, selftestAttestFramePrefix)
	if !ok {
		return "", fmt.Errorf("attestation line %q does not start with %q", selftestDetail(line), selftestAttestFramePrefix)
	}
	gotToken, identity, ok := strings.Cut(rest, selftestAttestFileField)
	if !ok {
		return "", fmt.Errorf("attestation line %q has no file field", selftestDetail(line))
	}
	if gotToken != token {
		return "", fmt.Errorf("attestation token %q is not this launch's token", gotToken)
	}
	if identity == "" || strings.ContainsAny(identity, " \t\r") {
		return "", fmt.Errorf("attestation identity %q is malformed", selftestDetail(identity))
	}
	return identity, nil
}
