//go:build linux

package sandbox

import (
	"context"
	"errors"
	"io"
	"os/exec"
)

// CheckLaunch runs one fixed harmless command through the configured sandbox so
// a caller can prove the session launch works and not only that the sandbox
// constructed. It refuses a disabled sandbox, where the wrapper returns the
// command unchanged and a success would prove nothing; it writes the launch's
// diagnostics to stderr; it releases the wrapped command's resources before it
// returns; and a cancelled context stops the process and waits for it, so the
// caller can release the sandbox as soon as this returns.
func (s *Sandbox) CheckLaunch(ctx context.Context, stderr io.Writer) error {
	if !s.cfg.Enabled {
		return errors.New("sandbox is not enabled")
	}
	wrapped, err := s.WrapCommandMode(exec.CommandContext(ctx, "true"), false)
	if err != nil {
		return err
	}
	// The wrapper keys its SSH overlay and MXC policy on this exact pointer, so
	// release it from the deferred call with the same value.
	defer s.ReleaseCommandResources(wrapped)
	wrapped.Stderr = stderr
	return runSelftestCommand(ctx, wrapped)
}
