//go:build !unix && !windows

package mcp

// processAlive reports whether a process with the given pid still exists.
// Platforms without a liveness probe report the process as gone so the reaping
// assertion is a no-op there.
func processAlive(pid int) bool {
	return false
}
