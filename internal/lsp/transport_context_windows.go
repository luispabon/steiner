//go:build windows

package lsp

import (
	"context"
	"os/exec"
)

// bindProcessContext ties a wrapper's replacement command to processCtx. The
// Windows sandbox wrapper returns a fresh command for its launch helper, and a
// fresh *exec.Cmd carries no context, so cancelling processCtx would otherwise
// leave the helper running. The bound command copies the wrapped command's
// launch fields verbatim, and its only Cancel is the one CommandContext derives
// from processCtx.
func bindProcessContext(processCtx context.Context, wrapped *exec.Cmd) *exec.Cmd {
	// A command may carry no Args; exec then defaults them to Path.
	var args []string
	if len(wrapped.Args) > 1 {
		args = wrapped.Args[1:]
	}
	bound := exec.CommandContext(processCtx, wrapped.Path, args...)
	bound.Args = wrapped.Args
	bound.Dir = wrapped.Dir
	bound.Env = wrapped.Env
	bound.Stdin = wrapped.Stdin
	bound.Stdout = wrapped.Stdout
	bound.Stderr = wrapped.Stderr
	bound.ExtraFiles = wrapped.ExtraFiles
	bound.SysProcAttr = wrapped.SysProcAttr
	return bound
}
