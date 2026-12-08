package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// Environment markers that select a purpose for a re-exec'd copy of this test
// binary. TestMain must recognize intentional helper children before it rejects
// an unmarked copy as a fixture re-entry.
const (
	// fixtureWrapperChildEnv marks TestFixtureWrapper's deliberately unmarked
	// re-entry child.
	fixtureWrapperChildEnv = "STEINER_MCP_FIXTURE_WRAPPER_CHILD"

	// treeHelperEnv selects the Windows process-tree re-exec helpers.
	treeHelperEnv = "STEINER_MCP_TREE_HELPER"

	// exitHelperEnv makes the selected exit helper test terminate the process
	// with the given status.
	exitHelperEnv = "STEINER_MCP_EXIT_HELPER"

	// fixtureParentEnv marks a test binary that runs the suite; a copy that
	// inherits it and starts in test mode lacks the fixture marker.
	fixtureParentEnv = "STEINER_MCP_FIXTURE_PARENT"
)

// TestExitHelperProcess is the re-exec target for tests that classify a real
// process exit status; it exits with the code in exitHelperEnv.
func TestExitHelperProcess(t *testing.T) {
	value := os.Getenv(exitHelperEnv)
	if value == "" {
		t.Skip("helper process only")
	}
	code, err := strconv.Atoi(value)
	if err != nil {
		os.Exit(2)
	}
	os.Exit(code)
}

// exitCodeErr runs a re-exec'd copy of this binary that exits with code and
// returns its exit error, so classification tests read a real process status.
func exitCodeErr(t *testing.T, code uint32) *exec.ExitError {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestExitHelperProcess$")
	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", exitHelperEnv, code))
	_, err = cmd.Output()
	if err == nil {
		t.Fatalf("helper exited 0, want exit status %d", code)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("helper wait: %v", err)
	}
	if got := exitErr.ExitCode(); got != int(code) {
		t.Fatalf("helper exit code = %d, want %d", got, code)
	}
	return exitErr
}
