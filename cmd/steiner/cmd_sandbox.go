package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/sandbox"
)

// sandboxCheckUnavailableExit is the status `steiner sandbox check` exits with
// when the sandbox is not active for reasons the caller must tell apart from a
// broken sandbox: platform absence or a bypassed configuration. Every other
// failure keeps the default failure status.
const sandboxCheckUnavailableExit = 2

// sandboxCheckBuild, sandboxCheckLaunch and sandboxCheckCleanup are the steps
// the check drives; tests replace them.
var (
	sandboxCheckBuild   = buildRuntimeSandbox
	sandboxCheckLaunch  = launchSandboxCheck
	sandboxCheckCleanup = (*sandbox.Sandbox).Cleanup
)

func newSandboxCommand(flags *cliFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sandbox",
		Short: "Check the tool sandbox",
	}
	cmd.AddCommand(newSandboxCheckCommand(flags))
	return cmd
}

func newSandboxCheckCommand(flags *cliFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Start the sandbox once and report whether it works",
		Long: "Start the sandbox the way a session does, then tear it down.\n\n" +
			"On Windows this verifies and stages the MXC launcher, runs launcher --probe, " +
			"creates the session desktop, and runs the sandboxed Bash probe and the " +
			"enforcement self-test. On Linux it checks that bwrap is installed and usable, " +
			"that the sandbox constructs, and runs a harmless command through the " +
			"configured sandbox before releasing it.\n\n" +
			"Exit status: 0 when the sandbox started and was released, 2 when the host cannot " +
			"sandbox or the sandbox is disabled, 1 on any other failure, including a launcher " +
			"integrity failure or a release that failed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSandboxCheck(cmd, flags)
		},
	}
}

// runSandboxCheck starts one sandbox for the current project and reports the
// outcome. It reuses the runtime startup so the check covers the same steps a
// session takes, and it never leaves the started sandbox behind.
func runSandboxCheck(cmd *cobra.Command, flags *cliFlags) error {
	projectRoot, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	cfg, err := loadRuntimeConfig(cmd, flags, flags.model)
	if err != nil {
		return err
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = ""
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	sb, status, detail, err := sandboxCheckBuild(&cfg, projectRoot, projectRoot, homeDir, nil, runtimeBuildOptions{ctx: ctx})
	if err != nil {
		return fmt.Errorf("start sandbox: %w", err)
	}
	return reportSandboxCheck(ctx, cmd.OutOrStdout(), sb, status, detail)
}

// launchSandboxCheck runs one harmless command through the built sandbox so an
// active Linux result covers the configured launch, not only construction.
// Windows startup already runs its own launcher probe and enforcement self-test.
func launchSandboxCheck(ctx context.Context, sb *sandbox.Sandbox) error {
	if windowsSandboxHost() {
		return nil
	}
	// WrapCommandMode returns the command unchanged for a disabled sandbox, so
	// refuse before a launch could prove success by running unsandboxed.
	if !sb.Enabled() {
		return errors.New("start sandbox: the constructed sandbox is not enabled")
	}
	wrapped, err := sb.WrapCommandMode(exec.CommandContext(ctx, "true"), false)
	if err != nil {
		return fmt.Errorf("start sandbox: wrap launch probe: %w", err)
	}
	var stderr bytes.Buffer
	wrapped.Stderr = &stderr
	if err := wrapped.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("start sandbox: run launch probe: %w: %s", err, msg)
		}
		return fmt.Errorf("start sandbox: run launch probe: %w", err)
	}
	return nil
}

// reportSandboxCheck prints the check result and returns the error the command
// exits with: nil for an active sandbox, an unavailable status when the host or
// configuration cannot sandbox, and a plain error for a broken or unreleased
// sandbox. An active sandbox is launched and then released on every path, and
// success is only reported once both steps returned.
func reportSandboxCheck(ctx context.Context, w io.Writer, sb *sandbox.Sandbox, status, detail string) error {
	switch status {
	case "active":
		if sb == nil {
			return errors.New("check sandbox: no sandbox was constructed")
		}
		launchErr := sandboxCheckLaunch(ctx, sb)
		cleanupErr := sandboxCheckCleanup(sb)
		if cleanupErr != nil {
			cleanupErr = fmt.Errorf("release sandbox: %w", cleanupErr)
		}
		if err := errors.Join(launchErr, cleanupErr); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w, "sandbox active"); err != nil {
			return fmt.Errorf("write sandbox status: %w", err)
		}
		return nil
	case "bypassed":
		return &exitCodeError{
			code: sandboxCheckUnavailableExit,
			err:  errors.New(sandboxCheckMessage("sandbox is disabled for this run", detail)),
		}
	default:
		return &exitCodeError{
			code: sandboxCheckUnavailableExit,
			err:  errors.New(sandboxCheckMessage("sandbox unavailable on this host", detail)),
		}
	}
}

// sandboxCheckMessage appends the reported reason when there is one.
func sandboxCheckMessage(summary, detail string) string {
	if detail == "" {
		return summary
	}
	return summary + ": " + detail
}
