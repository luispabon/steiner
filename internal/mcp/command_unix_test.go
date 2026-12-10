//go:build unix

package mcp

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

func TestBuildCommand_AppliesProcessGroup(t *testing.T) {
	cmd := mustBuildCommand(context.Background(), t, ServerSpec{Command: "/bin/true"}, nil, io.Discard)

	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Error("SysProcAttr.Setpgid not set on the unwrapped command")
	}
	if cmd.Cancel == nil {
		t.Error("Cancel not set")
	}
	if cmd.WaitDelay != 5*time.Second {
		t.Errorf("WaitDelay = %v, want 5s", cmd.WaitDelay)
	}
	if cmd.Stdin != nil || cmd.Stdout != nil {
		t.Error("Stdin/Stdout must stay nil")
	}
}

func TestBuildCommand_AppliesProcessGroupAfterWrap(t *testing.T) {
	// Mirror sandbox.WrapCommandMode: the wrapper returns a fresh exec.Cmd that
	// copies only Path/Args/Stdin/Stdout/Stderr/Env and drops SysProcAttr,
	// Cancel, and WaitDelay.
	wrap := func(c *exec.Cmd, _ []string) (*exec.Cmd, error) {
		if c.SysProcAttr != nil {
			t.Error("applyProcessGroup ran before wrap")
		}
		if c.WaitDelay != 0 {
			t.Errorf("WaitDelay = %v before wrap, want 0 (applyProcessGroup has not run)", c.WaitDelay)
		}
		return &exec.Cmd{
			Path:       "/wrapped/bin",
			Args:       []string{"/wrapped/bin", "arg"},
			Stdin:      c.Stdin,
			Stdout:     c.Stdout,
			Stderr:     c.Stderr,
			Env:        append([]string{"FILTERED=1"}, c.Env...),
			ExtraFiles: []*os.File{os.Stdin},
		}, nil
	}

	got := mustBuildCommand(context.Background(), t, ServerSpec{Command: "/bin/true"}, wrap, io.Discard)

	if got.Path != "/wrapped/bin" {
		t.Errorf("Path = %q, want the wrapped command's path", got.Path)
	}
	if !slices.Contains(got.Env, "FILTERED=1") {
		t.Error("Env not copied from the wrapped command")
	}
	if len(got.ExtraFiles) != 1 || got.ExtraFiles[0] != os.Stdin {
		t.Error("ExtraFiles not copied from the wrapped command")
	}
	if got.SysProcAttr == nil || !got.SysProcAttr.Setpgid {
		t.Error("SysProcAttr.Setpgid not applied to the wrapped command")
	}
	if got.Cancel == nil {
		t.Error("Cancel not applied to the wrapped command")
	}
	if got.WaitDelay != 5*time.Second {
		t.Errorf("WaitDelay = %v, want 5s", got.WaitDelay)
	}
	if got.Stdin != nil || got.Stdout != nil {
		t.Error("Stdin/Stdout must stay nil")
	}
}
