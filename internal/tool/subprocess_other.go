//go:build !unix && !windows

package tool

import (
	"os/exec"
	"time"
)

// applySubprocessGroup bounds Wait after cancellation; process groups are not
// available on this platform.
func applySubprocessGroup(cmd *exec.Cmd) *subprocessTreeHolder {
	cmd.WaitDelay = 5 * time.Second
	return &subprocessTreeHolder{}
}

// subprocessTreeHolder is inert where cancellation cannot reach descendants.
type subprocessTreeHolder struct{}

// attach is a no-op: this platform has no process-tree handle.
func (*subprocessTreeHolder) attach(*exec.Cmd) {}

// release is a no-op: this platform has no process-tree handle.
func (*subprocessTreeHolder) release() {}
