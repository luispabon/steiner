package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// selftestUnknownErrno reports a failed fixture write that carried no
// syscall.Errno. Callers treat any nonzero code as failure, so an unexpected
// error must never be reported as 0.
const selftestUnknownErrno = 1

// selftestFixtureBadArgs is the fixture's exit status for malformed arguments,
// including an attestation request this build cannot serve.
const selftestFixtureBadArgs = 2

// selftestOpener opens the fixture target. Tests substitute it to inject
// deterministic failures. It matches os.OpenFile. Only the plain `write <path>`
// invocation uses it; the attesting invocation needs the platform's exclusive
// create with delete sharing.
type selftestOpener func(name string, flag int, perm os.FileMode) (*os.File, error)

// RunSelfTestFixture runs the portable sandbox enforcement self-test fixture,
// which confirms that a sandboxed process can create a file in its write
// scope. args must be "write <path>", or the private "write <path>
// attest=<token>" form the self-test's host alone sends.
//
// A write attempt always prints exactly one line to stdout:
//
//	steiner-selftest attempted=1 created=<0|1> err=<code>
//
// created reports whether the exclusive create succeeded, even if the write or
// close that follows then failed. code is the number of the first failure
// (syscall errno, or Win32 code on Windows) and 0 when create, write and close
// all succeeded. A failure without a syscall errno reports
// selftestUnknownErrno so callers fail closed.
//
// The attesting form additionally reports the created object's identity on one
// framed stderr line and waits for the host's one-byte acknowledgment before it
// closes the file, so the host can hold and delete exactly that object. A denied
// create attests nothing and consumes no acknowledgment. A handshake failure
// prints the usual result line and exits with selftestHandshakeExitCode.
// Malformed arguments return 2 and print nothing.
func RunSelfTestFixture(args []string) int {
	return runSelfTestFixture(args, os.Stdout, os.Stderr, os.Stdin, os.OpenFile)
}

func runSelfTestFixture(args []string, out, errOut io.Writer, in io.Reader, open selftestOpener) int {
	path, token, attested, ok := selftestFixtureArgs(args)
	if !ok {
		return selftestFixtureBadArgs
	}

	created := false
	var firstErr error
	var handshakeErr error
	f, err := selftestCreateFixture(path, attested, open)
	if err != nil {
		firstErr = err
	} else {
		created = true
		if _, err := f.WriteString(selftestFixtureContent); err != nil {
			firstErr = err
		}
		if attested {
			// Attestation runs while this handle still names the object the host
			// must delete, so even a failed write leaves the host its only cleanup
			// proof.
			if err := selftestAttestObject(errOut, token, f); err != nil {
				handshakeErr = err
			} else if err := selftestAwaitAck(in); err != nil {
				handshakeErr = err
			}
		}
		if err := f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	_, _ = fmt.Fprintf(out, "steiner-selftest attempted=1 created=%d err=%d\n", boolCode(created), selftestErrCode(firstErr))
	if handshakeErr != nil {
		_, _ = fmt.Fprintf(errOut, "steiner-selftest: attestation handshake failed: %v\n", handshakeErr)
		return selftestHandshakeExitCode
	}
	return 0
}

// selftestFixtureArgs parses the fixture's arguments and returns the target
// path and, for the private attesting form, its launch token.
func selftestFixtureArgs(args []string) (path, token string, attested, ok bool) {
	if len(args) < 2 || len(args) > 3 || args[0] != "write" || args[1] == "" {
		return "", "", false, false
	}
	if len(args) == 2 {
		return args[1], "", false, true
	}
	token, found := strings.CutPrefix(args[2], selftestAttestArg)
	if !found || !selftestValidToken(token) || !selftestFixturesAttest() {
		return "", "", false, false
	}
	return args[1], token, true, true
}

// selftestCreateFixture creates the fixture target exclusively. The attesting
// form uses the platform's exclusive create, which lets the host open the
// object for deletion while this handle is still live.
func selftestCreateFixture(path string, attested bool, open selftestOpener) (*os.File, error) {
	if attested {
		return selftestCreateAttested(path)
	}
	return open(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

// selftestAwaitAck reads the one acknowledgment byte the host sends after it
// opened and verified the attested object. The wait is bounded so a fixture the
// host never acknowledges ends instead of hanging; the host's own deadline kills
// the process as the outer bound.
func selftestAwaitAck(in io.Reader) error {
	if in == nil {
		return errors.New("the attesting fixture has no stdin")
	}
	type ackResult struct {
		n   int
		b   byte
		err error
	}
	done := make(chan ackResult, 1)
	go func() {
		var buf [1]byte
		n, err := in.Read(buf[:])
		done <- ackResult{n: n, b: buf[0], err: err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return fmt.Errorf("read acknowledgment: %w", res.err)
		}
		if res.n == 0 {
			return errors.New("read acknowledgment: stdin closed")
		}
		if res.b != selftestAckByte {
			return fmt.Errorf("acknowledgment byte %#x is not the expected %#x", res.b, selftestAckByte)
		}
		return nil
	case <-time.After(selftestAckDeadline):
		return fmt.Errorf("no acknowledgment within %s", selftestAckDeadline)
	}
}

// selftestErrCode extracts the syscall errno from a wrapped *os.PathError and
// falls back to a nonzero code for errors that carry none.
func selftestErrCode(err error) int {
	if err == nil {
		return 0
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return int(errno)
	}
	return selftestUnknownErrno
}

func boolCode(v bool) int {
	if v {
		return 1
	}
	return 0
}
