//go:build !windows

package delegation

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/luispabon/steiner/internal/tool"
)

// childProbeTool returns the child probe tool: a /bin/sh script that prints a
// minimal JSON envelope to stdout and probeStderrBytes to stderr. Output
// truncation is measured on stderr so stdout stays valid JSON regardless of
// the configured output byte cap.
func childProbeTool(t *testing.T) tool.ToolDef {
	t.Helper()
	path := filepath.Join(t.TempDir(), "probe.sh")
	script := "#!/bin/sh\nprintf '{\"ok\":true}'\nprintf '%0" + strconv.Itoa(probeStderrBytes) + "d' 0 | tr '0' 'x' 1>&2\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write probe script: %v", err)
	}
	return tool.ToolDef{Name: "probe", ExecPath: "/bin/sh", Subcommand: path}
}
