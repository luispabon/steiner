//go:build !windows

package sandbox

// mxcExpandLongPath returns path unchanged: 8.3 short names exist only on
// Windows volumes.
func mxcExpandLongPath(path string) (string, error) {
	return path, nil
}
