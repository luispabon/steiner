//go:build !windows

package lsp

import (
	"context"
	"os/exec"
)

// bindProcessContext launches a wrapper's replacement command exactly as
// returned off Windows, where the wrapper's release runs at Start and the
// launch fields stay the wrapper's own.
func bindProcessContext(_ context.Context, wrapped *exec.Cmd) *exec.Cmd {
	return wrapped
}
