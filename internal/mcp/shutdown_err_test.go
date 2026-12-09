package mcp

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"testing"
)

// cycleErr unwraps to itself, so a bounded chain walk must reject it instead of
// looping.
type cycleErr struct{}

func (cycleErr) Error() string   { return "cycle" }
func (c cycleErr) Unwrap() error { return c }

func TestChainExitErrsAll(t *testing.T) {
	exitErr := exitCodeErr(t, 1)
	reject := func(*exec.ExitError) bool { return false }
	accept := func(*exec.ExitError) bool { return true }
	for _, tc := range []struct {
		name   string
		err    error
		accept func(*exec.ExitError) bool
		want   bool
	}{
		{name: "nil", err: nil, accept: reject, want: true},
		{name: "non-process error", err: errors.New("write failed"), accept: reject, want: true},
		{name: "rejected exit error", err: exitErr, accept: reject, want: false},
		{name: "accepted exit error", err: exitErr, accept: accept, want: true},
		{name: "exit error two wrappers deep", err: fmt.Errorf("a: %w", fmt.Errorf("b: %w", exitErr)), accept: reject, want: false},
		{name: "exit error through As", err: exitAsAdapter{exit: exitErr, cause: io.EOF}, accept: reject, want: false},
		{name: "walk stops at a join", err: errors.Join(exitErr), accept: reject, want: true},
		{name: "typed-nil exit error", err: (*exec.ExitError)(nil), accept: accept, want: false},
		{name: "cyclic unwrap chain", err: cycleErr{}, accept: reject, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := chainExitErrsAll(tc.err, tc.accept); got != tc.want {
				t.Errorf("chainExitErrsAll(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
