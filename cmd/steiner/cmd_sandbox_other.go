//go:build !linux

package main

import (
	"context"
	"io"

	"github.com/luispabon/steiner/internal/sandbox"
)

// launchSandboxCheck leaves the launch to startup. Windows startup already runs
// the MXC launcher probe, the sandboxed Bash probe and the enforcement
// self-test, so the check must not launch a second command there.
func launchSandboxCheck(context.Context, *sandbox.Sandbox, io.Writer) error {
	return nil
}
