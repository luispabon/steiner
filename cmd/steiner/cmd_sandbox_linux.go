//go:build linux

package main

import (
	"context"
	"fmt"
	"io"

	"github.com/luispabon/steiner/internal/sandbox"
)

// launchSandboxCheck runs one harmless command through the built sandbox so an
// active result covers the configured launch, not only construction. The
// sandbox owns the wrapped command's cancellation and resource release, so this
// only contributes the command's error prefix and its diagnostics stream.
func launchSandboxCheck(ctx context.Context, sb *sandbox.Sandbox, stderr io.Writer) error {
	if err := sb.CheckLaunch(ctx, stderr); err != nil {
		return fmt.Errorf("start sandbox: %w", err)
	}
	return nil
}
