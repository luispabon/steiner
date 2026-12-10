package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// selftestUnknownErrno reports a failed fixture write that carried no
// syscall.Errno. Callers treat any nonzero code as failure, so an unexpected
// error must never be reported as 0.
const selftestUnknownErrno = 1

// selftestOpener opens the fixture target. Tests substitute it to inject
// deterministic failures. It matches os.OpenFile.
type selftestOpener func(name string, flag int, perm os.FileMode) (*os.File, error)

// RunSelfTestFixture runs the portable sandbox enforcement self-test fixture,
// which confirms that a sandboxed process can create a file in its write
// scope. args must be exactly "write <path>".
//
// A write attempt always returns 0 and prints exactly one line to stdout:
//
//	steiner-selftest attempted=1 created=<0|1> err=<code>
//
// created reports whether the exclusive create succeeded, even if the write or
// close that follows then failed. code is the number of the first failure
// (syscall errno, or Win32 code on Windows) and 0 when create, write and close
// all succeeded. A failure without a syscall errno reports
// selftestUnknownErrno so callers fail closed. Malformed arguments return 2 and
// print nothing.
func RunSelfTestFixture(args []string) int {
	return runSelfTestFixture(args, os.Stdout, os.OpenFile)
}

func runSelfTestFixture(args []string, out io.Writer, open selftestOpener) int {
	if len(args) != 2 || args[0] != "write" || args[1] == "" {
		return 2
	}

	created := false
	var firstErr error
	f, err := open(args[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		firstErr = err
	} else {
		created = true
		if _, err := f.WriteString("x"); err != nil {
			firstErr = err
		}
		if err := f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	_, _ = fmt.Fprintf(out, "steiner-selftest attempted=1 created=%d err=%d\n", boolCode(created), selftestErrCode(firstErr))
	return 0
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
