package main

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/sandbox"
)

// Hidden sandbox helper entry points. Steiner re-executes itself with one of
// these names and nothing in the CLI dispatches them on a user's behalf.
const (
	sandboxLaunchCommandName   = "sandbox-launch"
	sandboxSelfTestCommandName = "sandbox-selftest"
)

// newSandboxLaunchCommand builds the hidden helper Steiner re-executes to start
// a session on a verified Windows desktop.
func newSandboxLaunchCommand() *cobra.Command {
	return newSandboxHelperCommand(sandboxLaunchCommandName, sandbox.RunLaunchHelper, os.Exit)
}

// newSandboxSelfTestCommand builds the hidden fixture a sandboxed process runs
// to report whether its write scope allows a file create.
func newSandboxSelfTestCommand() *cobra.Command {
	return newSandboxHelperCommand(sandboxSelfTestCommandName, sandbox.RunSelfTestFixture, os.Exit)
}

// newSandboxHelperCommand builds a hidden helper entry point. Flag parsing is
// disabled so the arguments reach the helper exactly as its caller passed them,
// including empty and flag-like ones.
func newSandboxHelperCommand(name string, run func([]string) int, exit func(int)) *cobra.Command {
	return &cobra.Command{
		Use:                name,
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			// The helper owns this process, so its status is the process status.
			exit(run(args))
			return nil
		},
	}
}
