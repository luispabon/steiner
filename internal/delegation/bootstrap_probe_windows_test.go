//go:build windows

package delegation

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/tool"
)

// childProbeRunArg selects TestChildProbeProcess in the re-executed child.
const childProbeRunArg = "-test.run=^TestChildProbeProcess$"

// childProbeTool returns the child probe tool: this test binary re-executed as
// TestChildProbeProcess, because Windows has no /bin/sh to run a script probe.
func childProbeTool(t *testing.T) tool.ToolDef {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	return tool.ToolDef{Name: "probe", ExecPath: exe, Subcommand: childProbeRunArg}
}

// TestChildProbeProcess writes the probe payload when the execution pipeline
// re-executes this binary as a child probe, then exits before the test
// framework prints its own lines to stdout, which the pipeline decodes as the
// JSON envelope.
func TestChildProbeProcess(t *testing.T) {
	if !slices.Contains(os.Args[1:], childProbeRunArg) {
		t.Skip("runs as a re-executed child probe only")
	}
	fmt.Print(`{"ok":true}`)
	fmt.Fprint(os.Stderr, strings.Repeat("x", probeStderrBytes))
	os.Exit(0)
}
