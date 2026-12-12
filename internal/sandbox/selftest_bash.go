package sandbox

import (
	"context"
	"fmt"
	"os/exec"
)

// selftestBash proves that both real session policies can launch the shell the
// session will use. It runs read-write first, then read-only.
func (s *Sandbox) selftestBash(ctx context.Context, bashPath string, d selftestDeps) error {
	modes := []struct {
		name     string
		readOnly bool
	}{
		{name: "read-write"},
		{name: "read-only", readOnly: true},
	}
	for _, mode := range modes {
		stderr, err := d.selftestBashLaunch(ctx, s, bashPath, mode.readOnly)
		if err != nil {
			return fmt.Errorf("%w: sandbox policy for this project is not enforceable (%s bash): %s: %w",
				ErrSandboxConfigConflict, mode.name, selftestDetail(stderr), err)
		}
	}
	return nil
}

// selftestBashLaunch runs one policy-mode shell launch and returns its stderr.
// It retries the launch once when it exits with STATUS_DLL_INIT_FAILED, the
// intermittent Git for Windows startup failure the startup probe also retries.
// Every other failure is final, and caller cancellation stops the retry. A
// timed-out, cancelled or drain-failed attempt arrives as that error, so a
// process that exits late with the retryable status is never retried.
func (d selftestDeps) selftestBashLaunch(ctx context.Context, s *Sandbox, bashPath string, readOnly bool) (string, error) {
	attempts := 0
	var stderr string
	var err error
	for attempts < bashProbeMaxAttempts {
		attempts++
		_, stderr, err = d.execute(ctx, s, selftestBashCommand(bashPath), readOnly)
		if err == nil || ctx.Err() != nil || !bashDLLInitFailedExit(err) {
			break
		}
	}
	if err != nil && attempts > 1 {
		err = fmt.Errorf("%w (after one retry of exit status 0x%08X)", err, uint32(bashProbeDLLInitFailed))
	}
	return stderr, err
}

func selftestBashCommand(bashPath string) *exec.Cmd {
	return &exec.Cmd{Path: bashPath, Args: []string{"bash", "-c", ":"}}
}
