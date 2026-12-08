//go:build !windows

package tool

// expandShortNames returns path unchanged. 8.3 short names exist only on
// Windows volumes.
func expandShortNames(path string) string {
	return path
}
